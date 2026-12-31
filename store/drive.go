package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/drive"
)

// Drives is the drive's Store on the store.
//
// Decision: docs/decisions/drive.md#one-writer-a-drive
func (s *Store) Drives() drive.Store { return drives{s} }

type drives struct{ s *Store }

// driveTx is one transaction of the drive: drive.Tx for a change, drive.Reads
// for a view. Its first failure stays: nothing runs after it, every call
// answers zero values, and the transaction is rolled back with that failure.
type driveTx struct {
	ctx   context.Context
	s     *Store
	tx    dao.TxConn
	err   error
	quota drive.Quota
}

// query runs stmt and gives each row to row.
func (t *driveTx) query(stmt string, args []any, row func(rows dao.Rows) error) {
	if t.err != nil {
		return
	}
	rows, err := t.tx.QueryContext(t.ctx, t.s.q(stmt), args...)
	if err != nil {
		t.err = err
		return
	}
	for err == nil && rows.Next() {
		err = row(rows)
	}
	t.err = errors.Join(err, rows.Err(), rows.Close())
}

// exec runs stmt and answers how many rows it changed.
func (t *driveTx) exec(stmt string, args ...any) (n int64) {
	if t.err != nil {
		return 0
	}
	res, err := t.tx.ExecContext(t.ctx, t.s.q(stmt), args...)
	if err == nil {
		n, err = res.RowsAffected()
	}
	t.err = err
	return n
}

// number is the first column of stmt's first row, 0 when it answers none.
func (t *driveTx) number(stmt string, args ...any) (n int64) {
	t.query(stmt, args, func(rows dao.Rows) error { return rows.Scan(&n) })
	return n
}

// end is how a transaction that ran fn ends: by the store's failure when it
// had one, whatever fn answered.
func (t *driveTx) end(err error) error {
	if t.err != nil {
		return t.err
	}
	return err
}

// Change holds owner's drive for fn. The transaction's first statement
// writes the drive's quota row, making it when the member has none: a write
// takes the row's lock on PostgreSQL, where it waits for whoever holds it
// and then sees what that one committed; on SQLite every transaction is the
// only writer from its begin (the store opens them immediate). Nothing is
// read before it on either.
func (d drives) Change(ctx context.Context, owner, allowed int64, fn func(tx drive.Tx) error) error {
	return d.s.tx(ctx, func(tx dao.TxConn) error {
		t := &driveTx{ctx: ctx, s: d.s, tx: tx}
		held := false
		t.query(`INSERT INTO drive_quota(owner_id, allowed) VALUES (?, ?)
ON CONFLICT (owner_id) DO UPDATE SET allowed = drive_quota.allowed
RETURNING owner_id, allowed, used, reserved, nodes`, []any{owner, allowed}, func(rows dao.Rows) error {
			held = true
			return rows.Scan(&t.quota.Owner, &t.quota.Allowed, &t.quota.Used, &t.quota.Reserved, &t.quota.Nodes)
		})
		if t.err == nil && !held {
			t.err = errors.New("store: the drive's row could not be held")
		}
		if t.err != nil {
			return t.err
		}
		return t.end(fn(t))
	})
}

// View runs fn over one moment of the store. On PostgreSQL the transaction
// is repeatable read, so every statement of it sees the same moment; on
// SQLite a transaction always does. It is the one transaction that asks for
// another level than the store's own (Store.tx), as its first statement.
func (d drives) View(ctx context.Context, fn func(r drive.Reads) error) error {
	return d.s.tx(ctx, func(tx dao.TxConn) error {
		t := &driveTx{ctx: ctx, s: d.s, tx: tx}
		if d.s.Engine() == dao.DialectPostgres {
			t.exec("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY")
		}
		if t.err != nil {
			return t.err
		}
		return t.end(fn(t))
	})
}

// first is the first column of stmt's first row on the connection, 0 when
// it answers none.
func (d drives) first(ctx context.Context, stmt string, args ...any) (n int64, err error) {
	rows, err := d.s.conn.QueryContext(ctx, d.s.q(stmt), args...)
	if err != nil {
		return 0, err
	}
	if rows.Next() {
		err = rows.Scan(&n)
	}
	return n, errors.Join(err, rows.Err(), rows.Close())
}

func (d drives) NodeOwner(ctx context.Context, id int64) (int64, error) {
	return d.first(ctx, "SELECT owner_id FROM drive_node WHERE id = ?", id)
}

func (d drives) ContentOwner(ctx context.Context, id int64) (int64, error) {
	return d.first(ctx, "SELECT COALESCE(owner_id, 0) FROM drive_content WHERE id = ?", id)
}

func (d drives) TicketOwner(ctx context.Context, ticket []byte) (int64, error) {
	return d.first(ctx, "SELECT COALESCE(owner_id, 0) FROM drive_content WHERE ticket = ?", ticket)
}

func (d drives) Due(ctx context.Context, begun, lease, oldest, after int64, limit int) ([]int64, error) {
	return d.ids(ctx, `SELECT id FROM drive_content
WHERE ((state = 'pending' AND begun_at < ?) OR (state = 'sending' AND (lease_until < ? OR begun_at < ?))) AND id > ?
ORDER BY id LIMIT ?`, begun, lease, oldest, after, limit)
}

func (d drives) Trashed(ctx context.Context, before, after int64, limit int) ([]int64, error) {
	return d.ids(ctx, "SELECT id FROM drive_node WHERE trashed_at <> 0 AND trashed_at <= ? AND id > ? ORDER BY id LIMIT ?", before, after, limit)
}

func (d drives) Replaced(ctx context.Context, before, after int64, limit int) ([]int64, error) {
	return d.ids(ctx, "SELECT id FROM drive_content WHERE state = 'kept' AND kept_at <= ? AND id > ? ORDER BY id LIMIT ?", before, after, limit)
}

// ids are the first column of stmt's rows on the connection.
func (d drives) ids(ctx context.Context, stmt string, args ...any) (ids []int64, err error) {
	rows, err := d.s.conn.QueryContext(ctx, d.s.q(stmt), args...)
	if err != nil {
		return nil, err
	}
	for err == nil && rows.Next() {
		var id int64
		err = rows.Scan(&id)
		ids = append(ids, id)
	}
	return ids, errors.Join(err, rows.Err(), rows.Close())
}

func (d drives) Dead(ctx context.Context, before, after int64, limit int) (out []drive.DeadContent, err error) {
	rows, err := d.s.conn.QueryContext(ctx, d.s.q("SELECT id, object, died_at, lease_until FROM drive_content WHERE state = 'dead' AND id > ? ORDER BY id LIMIT ?"), after, limit)
	if err != nil {
		return nil, err
	}
	for err == nil && rows.Next() {
		var c drive.DeadContent
		var lease int64
		err = rows.Scan(&c.ID, &c.Object, &c.Died, &lease)
		c.Over = c.Died <= before && lease <= before // as Gone decides it
		out = append(out, c)
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}

// statesAtOnce is how many names one statement asks for: under what either
// engine takes as parameters.
const statesAtOnce = 200

func (d drives) StatesOf(ctx context.Context, objects []string) (map[string]string, error) {
	out := make(map[string]string, len(objects))
	for some := range slices.Chunk(objects, statesAtOnce) {
		args := make([]any, len(some))
		for i, o := range some {
			args[i] = o
		}
		rows, err := d.s.conn.QueryContext(ctx, d.s.q("SELECT object, state FROM drive_content WHERE object IN (?"+strings.Repeat(", ?", len(some)-1)+")"), args...)
		if err != nil {
			return nil, err
		}
		for err == nil && rows.Next() {
			var object, state string
			err = rows.Scan(&object, &state)
			out[object] = state
		}
		if err := errors.Join(err, rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Gone deletes a dead content's row when it died, and its lease ended, at or
// before before. Dead is a content's last state, so the one statement decides.
func (d drives) Gone(ctx context.Context, id, before int64) (state string, gone bool, err error) {
	err = d.s.tx(ctx, func(tx dao.TxConn) error {
		t := &driveTx{ctx: ctx, s: d.s, tx: tx}
		gone = t.exec("DELETE FROM drive_content WHERE id = ? AND state = 'dead' AND died_at <= ? AND lease_until <= ?", id, before, before) == 1
		t.query("SELECT state FROM drive_content WHERE id = ?", []any{id}, func(rows dao.Rows) error { return rows.Scan(&state) })
		return t.err
	})
	return state, gone, err
}

func (d drives) AnyContent(ctx context.Context) (held bool, err error) {
	rows, err := d.s.conn.QueryContext(ctx, "SELECT 1 FROM drive_content LIMIT 1")
	if err != nil {
		return false, err
	}
	held = rows.Next()
	return held, errors.Join(rows.Err(), rows.Close())
}

func (d drives) Living(ctx context.Context) (bool, error) {
	n, err := d.first(ctx, "SELECT count(*) FROM drive_content WHERE state <> 'dead'")
	return n > 0, err
}

func (d drives) DeadCount(ctx context.Context) (int64, error) {
	return d.first(ctx, "SELECT count(*) FROM drive_content WHERE state = 'dead'")
}

// errKept takes a transaction back whose answer was found and is no failure.
var errKept = errors.New("store: nothing was changed")

func (d drives) DeadSince(ctx context.Context, before int64) (int64, error) {
	return d.first(ctx, "SELECT count(*) FROM drive_content WHERE state = 'dead' AND died_at <= ? AND lease_until <= ?", before, before)
}

// ForgetDead deletes first and looks after: dead is a content's last state, so
// what the delete left is alive, or died since and was alive then. Either is
// another content that has a row, and the delete is taken back.
func (d drives) ForgetDead(ctx context.Context, count int64, action, subject, detail string) (dead int64, others bool, err error) {
	err = d.s.tx(ctx, func(tx dao.TxConn) error {
		t := &driveTx{ctx: ctx, s: d.s, tx: tx}
		dead = t.exec("DELETE FROM drive_content WHERE state = 'dead'")
		others = t.number("SELECT count(*) FROM drive_content") > 0
		if t.err == nil && (dead != count || others) {
			return errKept
		}
		t.Audit(action, subject, detail)
		return t.err
	})
	if errors.Is(err, errKept) {
		err = nil
	}
	return dead, others, err
}

func (d drives) Quotas(ctx context.Context) (out []drive.Quota, err error) {
	rows, err := d.s.conn.QueryContext(ctx, `SELECT q.owner_id, q.allowed, q.used, q.reserved, q.nodes
FROM drive_quota q JOIN app_user u ON u.id = q.owner_id ORDER BY u.name`)
	if err != nil {
		return nil, err
	}
	for err == nil && rows.Next() {
		var q drive.Quota
		err = rows.Scan(&q.Owner, &q.Allowed, &q.Used, &q.Reserved, &q.Nodes)
		out = append(out, q)
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}

// --- nodes ------------------------------------------------------------------

// A node is read with its whole content: a file's size is its content's.
const (
	driveNodeCols = "n.id, n.owner_id, COALESCE(n.parent_id, 0), n.kind, n.name, COALESCE(n.added_by, 0), n.trashed_at, n.created_at, n.changed_at, COALESCE(c.id, 0), COALESCE(c.size, 0)"
	driveNodeFrom = " FROM drive_node n LEFT JOIN drive_content c ON c.node_id = n.id AND c.state = 'whole' "
	// down is a node and everything under it. The depth ends a walk that the
	// rules never allow: a folder under itself.
	driveDown = `WITH RECURSIVE down(id, kind, depth) AS (
  SELECT id, kind, 1 FROM drive_node WHERE id = ?
  UNION ALL
  SELECT n.id, n.kind, d.depth + 1 FROM drive_node n JOIN down d ON n.parent_id = d.id WHERE d.depth < 64
) `
)

func scanDriveNode(rows dao.Rows) (n drive.Node, err error) {
	err = rows.Scan(&n.ID, &n.Owner, &n.Parent, &n.Kind, &n.Name, &n.AddedBy, &n.Trashed, &n.Created, &n.Changed, &n.Content, &n.Size)
	return n, err
}

func (t *driveTx) nodes(stmt string, args ...any) (out []drive.Node) {
	t.query(stmt, args, func(rows dao.Rows) error {
		n, err := scanDriveNode(rows)
		out = append(out, n)
		return err
	})
	return out
}

func one[T any](list []T) (v T, ok bool) {
	if len(list) == 0 {
		return v, false
	}
	return list[0], true
}

func (t *driveTx) Node(id int64) (drive.Node, bool) {
	return one(t.nodes("SELECT "+driveNodeCols+driveNodeFrom+"WHERE n.id = ?", id))
}

func (t *driveTx) Chain(id int64) []drive.Node {
	return t.nodes(`WITH RECURSIVE up(id, parent_id, depth) AS (
  SELECT id, parent_id, 0 FROM drive_node WHERE id = ?
  UNION ALL
  SELECT p.id, p.parent_id, up.depth + 1 FROM drive_node p JOIN up ON p.id = up.parent_id WHERE up.depth < 64
) SELECT `+driveNodeCols+` FROM up JOIN drive_node n ON n.id = up.id
LEFT JOIN drive_content c ON c.node_id = n.id AND c.state = 'whole' ORDER BY up.depth DESC`, id)
}

func (t *driveTx) Child(owner, parent int64, fold string) (drive.Node, bool) {
	return one(t.nodes("SELECT "+driveNodeCols+driveNodeFrom+"WHERE n.owner_id = ? AND COALESCE(n.parent_id, 0) = ? AND n.name_fold = ? AND n.trashed_at = 0",
		owner, parent, fold))
}

func (t *driveTx) Children(owner, parent int64, after string, limit int) []drive.Node {
	return t.nodes("SELECT "+driveNodeCols+driveNodeFrom+"WHERE n.owner_id = ? AND COALESCE(n.parent_id, 0) = ? AND n.trashed_at = 0 AND n.name_fold > ? ORDER BY n.name_fold LIMIT ?",
		owner, parent, after, limit)
}

func (t *driveTx) Count(owner, parent int64) int {
	return int(t.number("SELECT COUNT(*) FROM drive_node WHERE owner_id = ? AND COALESCE(parent_id, 0) = ? AND trashed_at = 0", owner, parent))
}

func (t *driveTx) Trash(owner, after int64, limit int) []drive.Node {
	return t.nodes("SELECT "+driveNodeCols+driveNodeFrom+"WHERE n.owner_id = ? AND n.trashed_at <> 0 AND n.id > ? ORDER BY n.id LIMIT ?", owner, after, limit)
}

func (t *driveTx) SharedWith(member, after int64, limit int) []drive.Node {
	return t.nodes("SELECT "+driveNodeCols+" FROM drive_share s JOIN drive_node n ON n.id = s.node_id LEFT JOIN drive_content c ON c.node_id = n.id AND c.state = 'whole' WHERE s.member_id = ? AND s.node_id > ? ORDER BY s.node_id LIMIT ?",
		member, after, limit)
}

func (t *driveTx) Shares(node int64) (out []drive.Share) {
	t.query("SELECT node_id, member_id, can_write FROM drive_share WHERE node_id = ? ORDER BY member_id", []any{node}, func(rows dao.Rows) error {
		var s drive.Share
		var write int64
		err := rows.Scan(&s.Node, &s.Member, &write)
		s.Write = write != 0
		out = append(out, s)
		return err
	})
	return out
}

func (t *driveTx) SharesOf(member int64, nodes []drive.Node) map[int64]bool {
	out := map[int64]bool{}
	if len(nodes) == 0 {
		return out
	}
	args := []any{member}
	for _, n := range nodes {
		args = append(args, n.ID)
	}
	t.query("SELECT node_id, can_write FROM drive_share WHERE member_id = ? AND node_id IN (?"+strings.Repeat(", ?", len(nodes)-1)+")", args, func(rows dao.Rows) error {
		var node, write int64
		err := rows.Scan(&node, &write)
		out[node] = write != 0
		return err
	})
	return out
}

func (t *driveTx) Height(id int64) int {
	return int(t.number(`WITH RECURSIVE deep(id, depth) AS (
  SELECT id, 1 FROM drive_node WHERE id = ? AND kind = 'folder'
  UNION ALL
  SELECT n.id, d.depth + 1 FROM drive_node n JOIN deep d ON n.parent_id = d.id WHERE n.kind = 'folder' AND d.depth < 64
) SELECT COALESCE(MAX(depth), 0) FROM deep`, id))
}

func (t *driveTx) Under(id int64) int64 {
	return t.number(driveDown+"SELECT COUNT(*) FROM down", id)
}

func (t *driveTx) QuotaOf(owner int64) (q drive.Quota, ok bool) {
	t.query("SELECT owner_id, allowed, used, reserved, nodes FROM drive_quota WHERE owner_id = ?", []any{owner}, func(rows dao.Rows) error {
		ok = true
		return rows.Scan(&q.Owner, &q.Allowed, &q.Used, &q.Reserved, &q.Nodes)
	})
	return q, ok
}

func (t *driveTx) Sums(owner int64) drive.Quota {
	q := drive.Quota{Owner: owner}
	t.query(`SELECT COALESCE(SUM(CASE WHEN state IN ('whole', 'kept') THEN size ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN state IN ('pending', 'sending') THEN size ELSE 0 END), 0)
FROM drive_content WHERE owner_id = ?`, []any{owner}, func(rows dao.Rows) error { return rows.Scan(&q.Used, &q.Reserved) })
	q.Nodes = t.number("SELECT COUNT(*) FROM drive_node WHERE owner_id = ?", owner)
	return q
}

func (t *driveTx) Held(owner int64) (trash, kept int64) {
	trash = t.number(`WITH RECURSIVE gone(id, depth) AS (
  SELECT id, 1 FROM drive_node WHERE owner_id = ? AND trashed_at <> 0
  UNION
  SELECT n.id, g.depth + 1 FROM drive_node n JOIN gone g ON n.parent_id = g.id WHERE g.depth < 64
) SELECT COALESCE(SUM(c.size), 0) FROM drive_content c WHERE c.state = 'whole' AND c.node_id IN (SELECT id FROM gone)`, owner)
	kept = t.number("SELECT COALESCE(SUM(size), 0) FROM drive_content WHERE owner_id = ? AND state = 'kept'", owner)
	return trash, kept
}

func (t *driveTx) Quota() drive.Quota { return t.quota }

func (t *driveTx) SetQuota(q drive.Quota) {
	t.quota = q
	t.exec("UPDATE drive_quota SET allowed = ?, used = ?, reserved = ?, nodes = ? WHERE owner_id = ?", q.Allowed, q.Used, q.Reserved, q.Nodes, q.Owner)
}

// ref is a row's ID as a column that may hold none.
func ref(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// AddNode makes a node. The name is looked for first, under the drive's
// lock: a name that is taken is an answer, never a statement that failed,
// since one failed statement ends a PostgreSQL transaction.
func (t *driveTx) AddNode(n drive.Node) (drive.Node, bool) {
	if _, taken := t.Child(n.Owner, n.Parent, drive.Fold(n.Name)); taken {
		return drive.Node{}, true
	}
	n.ID = t.number("INSERT INTO drive_node(owner_id, parent_id, kind, name, name_fold, added_by, created_at, changed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
		n.Owner, ref(n.Parent), n.Kind, n.Name, drive.Fold(n.Name), ref(n.AddedBy), n.Created, n.Changed)
	return n, false
}

func (t *driveTx) SetNode(n drive.Node) bool {
	if there, taken := t.Child(n.Owner, n.Parent, drive.Fold(n.Name)); n.Trashed == 0 && taken && there.ID != n.ID {
		return true
	}
	t.exec("UPDATE drive_node SET parent_id = ?, name = ?, name_fold = ?, trashed_at = ?, changed_at = ? WHERE id = ?",
		ref(n.Parent), n.Name, drive.Fold(n.Name), n.Trashed, n.Changed, n.ID)
	return false
}

func (t *driveTx) RemoveNode(id int64) { t.exec("DELETE FROM drive_node WHERE id = ?", id) }

func (t *driveTx) RemoveNodes() { t.exec("DELETE FROM drive_node WHERE owner_id = ?", t.quota.Owner) }

// --- contents ---------------------------------------------------------------

// noBytes is an empty value of a binary column, as each engine writes one.
func (t *driveTx) noBytes() string {
	if t.s.Engine() == dao.DialectPostgres {
		return "''::bytea"
	}
	return "x''"
}

// deaden is what makes contents dead: no owner, no file, no key.
func (t *driveTx) deaden() string {
	return "UPDATE drive_content SET state = 'dead', owner_id = NULL, node_id = NULL, committed_as = '', wrapped_key = " + t.noBytes() + ", died_at = ? "
}

func (t *driveTx) freed(stmt string, args ...any) (bytes int64) {
	t.query(stmt, args, func(rows dao.Rows) error {
		var size int64
		err := rows.Scan(&size)
		bytes += size
		return err
	})
	return bytes
}

func (t *driveTx) Deaden(node int64, keptOnly bool, at int64) int64 {
	states := "('whole', 'kept')"
	if keptOnly {
		states = "('kept')"
	}
	if node == 0 {
		return t.freed(t.deaden()+"WHERE owner_id = ? AND state IN "+states+" RETURNING size", at, t.quota.Owner)
	}
	return t.freed(driveDown+t.deaden()+"WHERE state IN "+states+" AND node_id IN (SELECT id FROM down) RETURNING size", node, at)
}

func (t *driveTx) DeadenDrive(at int64) {
	t.exec(t.deaden()+"WHERE owner_id = ?", at, t.quota.Owner)
}

func (t *driveTx) SetShare(s drive.Share) {
	t.exec("INSERT INTO drive_share(node_id, member_id, can_write) VALUES (?, ?, ?) ON CONFLICT (node_id, member_id) DO UPDATE SET can_write = excluded.can_write",
		s.Node, s.Member, flag(s.Write))
}

func (t *driveTx) RemoveShare(node, member int64) {
	t.exec("DELETE FROM drive_share WHERE node_id = ? AND member_id = ?", node, member)
}

const driveContentCols = "id, COALESCE(owner_id, 0), COALESCE(by_id, 0), COALESCE(node_id, 0), object, wrapped_key, key_gen, format, size, chunk, state, for_parent, for_name, for_file, committed_as, ticket, session, device_id, attempt, lease_until, begun_at, committed_at, kept_at, died_at"

func (t *driveTx) contents(where string, args ...any) (out []drive.Content) {
	t.query("SELECT "+driveContentCols+" FROM drive_content WHERE "+where, args, func(rows dao.Rows) error {
		var c drive.Content
		err := rows.Scan(&c.ID, &c.Owner, &c.By, &c.Node, &c.Object, &c.Key, &c.KeyGen, &c.Format, &c.Size, &c.Chunk, &c.State,
			&c.For.Parent, &c.For.Name, &c.For.File, &c.Name, &c.Ticket, &c.Session, &c.Device, &c.Attempt, &c.Lease, &c.Begun, &c.Whole, &c.Kept, &c.Died)
		out = append(out, c)
		return err
	})
	return out
}

func (t *driveTx) Content(id int64) (drive.Content, bool) { return one(t.contents("id = ?", id)) }

func (t *driveTx) Previous(node, since, kept, id int64, limit int) []drive.Content {
	where, args := "node_id = ? AND state = 'kept' AND kept_at > ?", []any{node, since}
	if kept != 0 {
		where, args = where+" AND (kept_at < ? OR kept_at = ? AND id < ?)", append(args, kept, kept, id)
	}
	return t.contents(where+" ORDER BY kept_at DESC, id DESC LIMIT ?", append(args, limit)...)
}

func (t *driveTx) PreviousOver(node int64, keep int) []drive.Content {
	return t.contents("node_id = ? AND state = 'kept' AND id NOT IN (SELECT id FROM drive_content WHERE node_id = ? AND state = 'kept' ORDER BY kept_at DESC, id DESC LIMIT ?) ORDER BY kept_at, id",
		node, node, keep)
}

func (t *driveTx) ContentByTicket(ticket []byte) (drive.Content, bool) {
	return one(t.contents("ticket = ?", ticket))
}

func (t *driveTx) Uploads(member int64) (mine, all int) {
	t.query("SELECT COALESCE(SUM(CASE WHEN by_id = ? THEN 1 ELSE 0 END), 0), COUNT(*) FROM drive_content WHERE state IN ('pending', 'sending')", []any{member},
		func(rows dao.Rows) error { return rows.Scan(&mine, &all) })
	return mine, all
}

func (t *driveTx) AddContent(c drive.Content) drive.Content {
	args, session := []any{ref(c.Owner), ref(c.By), c.Object, c.Format, c.Size, c.Chunk, c.State, c.For.Parent, c.For.Name, c.For.File, c.Ticket, c.Device, c.Begun}, "?"
	if len(c.Session) == 0 {
		session = t.noBytes()
	} else {
		args = append(args, c.Session)
	}
	c.ID = t.number("INSERT INTO drive_content(owner_id, by_id, object, format, size, chunk, state, for_parent, for_name, for_file, ticket, device_id, begun_at, session) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, "+session+") RETURNING id", args...)
	return c
}

// SetContent writes what changes in a content's life. An empty key or
// attempt is written as the engine's own empty value, never as a parameter.
func (t *driveTx) SetContent(c drive.Content) {
	args := []any{ref(c.Owner), ref(c.Node)}
	bytes := func(b []byte) string {
		if len(b) == 0 {
			return t.noBytes()
		}
		args = append(args, b)
		return "?"
	}
	stmt := "UPDATE drive_content SET owner_id = ?, node_id = ?, wrapped_key = " + bytes(c.Key) + ", attempt = " + bytes(c.Attempt) +
		", size = ?, key_gen = ?, committed_as = ?, state = ?, lease_until = ?, committed_at = ?, kept_at = ?, died_at = ? WHERE id = ?"
	t.exec(stmt, append(args, c.Size, c.KeyGen, c.Name, c.State, c.Lease, c.Whole, c.Kept, c.Died, c.ID)...)
}

// driveUploadsLock is the advisory lock that makes the count of uploads at
// once exact on PostgreSQL. SQLite has one writer at a time and needs none.
const driveUploadsLock = 4711013

func (t *driveTx) LockUploads() {
	if t.s.Engine() == dao.DialectPostgres {
		t.query("SELECT pg_advisory_xact_lock(?)", []any{int64(driveUploadsLock)}, func(dao.Rows) error { return nil })
	}
}

// --- members and sessions, as the drive reads them --------------------------

func (t *driveTx) members(where string, arg any) (out []drive.Member) {
	t.query("SELECT id, name, disabled_at, must_change FROM app_user WHERE "+where, []any{arg}, func(rows dao.Rows) error {
		var m drive.Member
		var disabled, change int64
		err := rows.Scan(&m.ID, &m.Name, &disabled, &change)
		m.Disabled, m.MustChange = disabled != 0, change != 0
		out = append(out, m)
		return err
	})
	return out
}

func (t *driveTx) Member(id int64) (drive.Member, bool) { return one(t.members("id = ?", id)) }

func (t *driveTx) MemberNamed(name string) (drive.Member, bool) {
	return one(t.members("name = ?", name))
}

func (t *driveTx) Session(hash []byte) (s drive.Session, ok bool) {
	t.query("SELECT user_id, host, created_at, seen_at FROM web_session WHERE id_hash = ?", []any{hash}, func(rows dao.Rows) error {
		ok = true
		return rows.Scan(&s.User, &s.Host, &s.Created, &s.Seen)
	})
	return s, ok
}

func (t *driveTx) TouchSession(hash []byte, at int64) {
	t.exec("UPDATE web_session SET seen_at = ? WHERE id_hash = ?", at, hash)
}

func (t *driveTx) devices(where string, arg any) (out []drive.Device) {
	t.query("SELECT id, member_id, name, secret_hash, COALESCE(folder_id, 0), can_write, made_at, seen_at, ends_at FROM drive_device WHERE "+where, []any{arg}, func(rows dao.Rows) error {
		var v drive.Device
		var write int64
		err := rows.Scan(&v.ID, &v.Member, &v.Name, &v.Hash, &v.Folder, &write, &v.Made, &v.Seen, &v.Ends)
		v.Write = write != 0
		out = append(out, v)
		return err
	})
	return out
}

func (t *driveTx) Device(id int64) (drive.Device, bool) { return one(t.devices("id = ?", id)) }

func (t *driveTx) DeviceByHash(hash []byte) (drive.Device, bool) {
	return one(t.devices("secret_hash = ?", hash))
}

func (t *driveTx) Devices(member int64) []drive.Device {
	return t.devices("member_id = ? ORDER BY id", member)
}

func (t *driveTx) AddDevice(v drive.Device) drive.Device {
	v.ID = t.number("INSERT INTO drive_device(member_id, name, secret_hash, folder_id, can_write, made_at, ends_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id",
		v.Member, v.Name, v.Hash, ref(v.Folder), flag(v.Write), v.Made, v.Ends)
	return v
}

func (t *driveTx) RemoveDevice(id int64) { t.exec("DELETE FROM drive_device WHERE id = ?", id) }

func (t *driveTx) TouchDevice(id, at int64) {
	t.exec("UPDATE drive_device SET seen_at = ? WHERE id = ?", at, id)
}

func (t *driveTx) Audit(action, subject, detail string) {
	t.exec("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, ?, ?, ?)", t.s.now().Unix(), audit.Actor(t.ctx), action, subject, detail)
}
