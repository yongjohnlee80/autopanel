package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// Mail is the mail module's Store port on the store: that mail exists, how far
// it got, and its domains. Every key and setting of mail is a secret, not
// here. Each write also writes its audit entry, in one transaction.
func (s *Store) Mail() mail.Store { return mailStore{s} }

type mailStore struct{ s *Store }

func (ms mailStore) audit(ctx context.Context, tx dao.TxConn, action, subject string) error {
	_, err := tx.ExecContext(ctx, ms.s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, ?, ?, '')"),
		ms.s.now().Unix(), audit.Actor(ctx), action, subject)
	return err
}

func (ms mailStore) State(ctx context.Context) (mail.State, bool, error) {
	rows, err := ms.s.conn.QueryContext(ctx, "SELECT host, bootstrapped, created_at FROM mail WHERE id = 1")
	if err != nil {
		return mail.State{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return mail.State{}, false, rows.Err()
	}
	var st mail.State
	if err := rows.Scan(&st.Host, &st.Bootstrapped, &st.CreatedAt); err != nil {
		return mail.State{}, false, err
	}
	return st, true, nil
}

func (ms mailStore) Create(ctx context.Context, host, firstDomain string) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		now := ms.s.now().Unix()
		if _, err := tx.ExecContext(ctx, ms.s.q("INSERT INTO mail(id, host, bootstrapped, created_at) VALUES (1, ?, 0, ?)"), host, now); err != nil {
			if errors.Is(ms.s.translate(err), dao.ErrDuplicate) {
				return mail.ErrSetUp
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, ms.s.q("INSERT INTO mail_domain(name, created_at) VALUES (?, ?)"), firstDomain, now); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.setup", "host "+host+" domain "+firstDomain)
	})
}

// updatingSetting holds the record of the last move of the mail server.
const updatingSetting = "mail.update"

// Lasting is an error for a store whose commits a cut of power can take back
// whatever is asked of it: a PostgreSQL that never waits for its disk.
func (ms mailStore) Lasting(ctx context.Context) error {
	if ms.s.Engine() != dao.DialectPostgres {
		return nil
	}
	rows, err := ms.s.conn.QueryContext(ctx, "SHOW fsync")
	if err != nil {
		return err
	}
	defer rows.Close()
	var v string
	if !rows.Next() {
		return errors.Join(errors.New("store: PostgreSQL did not say whether it waits for its disk"), rows.Err())
	}
	if err := rows.Scan(&v); err != nil {
		return err
	}
	if v != "on" {
		return errors.New("store: PostgreSQL runs with fsync off")
	}
	return nil
}

func (ms mailStore) Updating(ctx context.Context) (string, error) {
	v, _, err := ms.s.Setting(ctx, updatingSetting)
	return v, err
}

// stillSetting is which accounts forward on while they are disabled: a JSON list
// of the mail server's ids.
const stillSetting = "mail.still_forwarding"

func (ms mailStore) StillForwarding(ctx context.Context) (ids []string, known bool, err error) {
	v, known, err := ms.s.Setting(ctx, stillSetting)
	if err != nil || !known {
		return nil, false, err
	}
	if err := json.Unmarshal([]byte(v), &ids); err != nil {
		return nil, false, fmt.Errorf("store: %s: %w", stillSetting, err)
	}
	return ids, true, nil
}

func (ms mailStore) SetStillForwarding(ctx context.Context, ids []string) error {
	v, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return ms.s.PutSetting(ctx, stillSetting, string(v))
}

func (ms mailStore) SetUpdating(ctx context.Context, record string) error {
	return ms.s.PutSetting(ctx, updatingSetting, record)
}

// Drop drops mail's rows, whatever its state: mail.remove's last step.
func (ms mailStore) Drop(ctx context.Context) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		for _, table := range []string{"mail_dkim", "mail_record", "mail_domain", "mail"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return err
			}
		}
		// The record of its server's move is that mail's: another one set up
		// later is not to be taken for moved, or moved on.
		// So is which of its accounts forward on: another server gives its ids
		// to other accounts.
		if _, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM setting WHERE key IN (?, ?)"), updatingSetting, stillSetting); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.remove", "mail")
	})
}

func (ms mailStore) Forget(ctx context.Context) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		var host string
		rows, err := tx.QueryContext(ctx, "SELECT host FROM mail WHERE id = 1 AND bootstrapped = 0")
		if err != nil {
			return err
		}
		found := rows.Next()
		if found {
			err = rows.Scan(&host)
		}
		rows.Close()
		if err != nil {
			return err
		}
		if !found {
			return mail.ErrSetUp
		}
		for _, table := range []string{"mail_dkim", "mail_record", "mail_domain", "mail"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return err
			}
		}
		return ms.audit(ctx, tx, "mail.setup.forget", "host "+host+": a setup left before its stack was added")
	})
}

func (ms mailStore) SetBootstrapped(ctx context.Context, at int64) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, ms.s.q("UPDATE mail SET bootstrapped = ? WHERE id = 1"), at)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return mail.ErrNotSetUp
		}
		return ms.audit(ctx, tx, "mail.bootstrapped", "stack mail")
	})
}

func (ms mailStore) Domains(ctx context.Context) ([]string, error) {
	rows, err := ms.s.conn.QueryContext(ctx, "SELECT name FROM mail_domain ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (ms mailStore) AddDomain(ctx context.Context, name string) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, ms.s.q("INSERT INTO mail_domain(name, created_at) VALUES (?, ?)"), name, ms.s.now().Unix()); err != nil {
			if errors.Is(ms.s.translate(err), dao.ErrDuplicate) {
				return mail.ErrDomainExists
			}
			return err
		}
		return ms.audit(ctx, tx, "mail.domain.add", "domain "+name)
	})
}

// RemoveDomain removes a domain and its DKIM rows together: a row left
// behind would be taken for a key when the domain is added again. Its
// mail_record rows stay: each names a record still published, and goes when
// that record is withdrawn.
func (ms mailStore) RemoveDomain(ctx context.Context, name string) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM mail_domain WHERE name = ?"), name)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return mail.ErrNoDomain
		}
		if _, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM mail_dkim WHERE domain = ?"), name); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.domain.remove", "domain "+name)
	})
}

// Owners are the owners that have a record AutoPanel published.
func (ms mailStore) Owners(ctx context.Context) ([]string, error) {
	rows, err := ms.s.conn.QueryContext(ctx, "SELECT DISTINCT domain FROM mail_record ORDER BY domain")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Owned are the DNS records AutoPanel published for owner (a domain, or the
// mail host).
func (ms mailStore) Owned(ctx context.Context, owner string) ([]mail.Owned, error) {
	rows, err := ms.s.conn.QueryContext(ctx, ms.s.q("SELECT name, type, value, remote_id, merged FROM mail_record WHERE domain = ? ORDER BY name, type"), owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mail.Owned{}
	for rows.Next() {
		var o mail.Owned
		var merged int64
		if err := rows.Scan(&o.Name, &o.Type, &o.Value, &o.RemoteID, &merged); err != nil {
			return nil, err
		}
		o.Merged = merged != 0
		out = append(out, o)
	}
	return out, rows.Err()
}

func (ms mailStore) PutOwned(ctx context.Context, owner string, o mail.Owned) error {
	merged := 0
	if o.Merged {
		merged = 1
	}
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, ms.s.q(`INSERT INTO mail_record(domain, name, type, value, remote_id, merged, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (domain, name, type) DO UPDATE SET value = excluded.value, remote_id = excluded.remote_id, merged = excluded.merged, updated_at = excluded.updated_at`),
			owner, o.Name, o.Type, o.Value, o.RemoteID, merged, ms.s.now().Unix()); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.record.set", o.Type+" "+o.Name)
	})
}

// DeleteOwned forgets a record AutoPanel published, only while its row still
// names remoteID: a row that names another record by now is left, and
// nothing is written to the audit log.
func (ms mailStore) DeleteOwned(ctx context.Context, owner, name, typ, remoteID string) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM mail_record WHERE domain = ? AND name = ? AND type = ? AND remote_id = ?"), owner, name, typ, remoteID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return ms.audit(ctx, tx, "mail.record.delete", typ+" "+name)
	})
}

// DKIM is each of a domain's DKIM keys and its place in its rotation.
func (ms mailStore) DKIM(ctx context.Context, domain string) ([]mail.DKIMRow, error) {
	rows, err := ms.s.conn.QueryContext(ctx, ms.s.q("SELECT selector, step, since FROM mail_dkim WHERE domain = ? ORDER BY selector"), domain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mail.DKIMRow{}
	for rows.Next() {
		var r mail.DKIMRow
		if err := rows.Scan(&r.Selector, &r.Step, &r.Since); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (ms mailStore) PutDKIM(ctx context.Context, domain string, r mail.DKIMRow) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, ms.s.q(`INSERT INTO mail_dkim(domain, selector, step, since) VALUES (?, ?, ?, ?)
ON CONFLICT (domain, selector) DO UPDATE SET step = excluded.step, since = excluded.since`), domain, r.Selector, r.Step, r.Since); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.dkim."+r.Step, "domain "+domain+" selector "+r.Selector)
	})
}

func (ms mailStore) DeleteDKIM(ctx context.Context, domain, selector string) error {
	return ms.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM mail_dkim WHERE domain = ? AND selector = ?"), domain, selector); err != nil {
			return err
		}
		return ms.audit(ctx, tx, "mail.dkim.deleted", "domain "+domain+" selector "+selector)
	})
}

// UserID is the id of the user of that name, for a join.
func (ms mailStore) UserID(ctx context.Context, name string) (int64, bool, error) {
	rows, err := ms.s.conn.QueryContext(ctx, ms.s.q("SELECT id FROM app_user WHERE name = ?"), name)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, false, rows.Err()
	}
	var id int64
	return id, true, errors.Join(rows.Scan(&id), rows.Err())
}

const boxColumns = "b.id, b.user_id, u.name, b.account, b.address, b.state, b.gen, b.way_id, b.way_made, b.joined_at, b.joined_by"

// Boxes are the joins of users to mailboxes, by address.
func (ms mailStore) Boxes(ctx context.Context) ([]mail.Box, error) {
	rows, err := ms.s.conn.QueryContext(ctx, ms.s.q("SELECT "+boxColumns+" FROM mail_box b JOIN app_user u ON u.id = b.user_id ORDER BY b.address, b.account"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mail.Box{}
	for rows.Next() {
		b, err := scanBox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BoxOf is the join of a user, if there is one.
func (ms mailStore) BoxOf(ctx context.Context, userID int64) (mail.Box, bool, error) {
	rows, err := ms.s.conn.QueryContext(ctx, ms.s.q("SELECT "+boxColumns+" FROM mail_box b JOIN app_user u ON u.id = b.user_id WHERE b.user_id = ?"), userID)
	if err != nil {
		return mail.Box{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return mail.Box{}, false, rows.Err()
	}
	b, err := scanBox(rows)
	return b, err == nil, errors.Join(err, rows.Err())
}

// scanBox reads a row of boxColumns.
func scanBox(rows interface{ Scan(...any) error }) (mail.Box, error) {
	var b mail.Box
	err := rows.Scan(&b.ID, &b.UserID, &b.UserName, &b.Account, &b.Address, &b.State, &b.Gen, &b.WayID, &b.WayMade, &b.JoinedAt, &b.JoinedBy)
	return b, err
}

// boxID makes a join's id: 128 random bits. It is the store that names a
// join, so that no caller can give one a name another had.
func boxID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// BoxJoin writes a join's row at its first generation, under an id made
// here, and answers the row as written. The user's row is held until the row
// is written (holdUser): a removal of the user then either sees the join and
// is refused, or has committed and the join finds no user. Without the hold
// the removal could pass its own look, meet the new row at its delete, and
// fail on the table's own refusal.
func (ms mailStore) BoxJoin(ctx context.Context, b mail.Box) (mail.Box, error) {
	id, err := boxID()
	if err != nil {
		return mail.Box{}, err
	}
	b.ID, b.Gen, b.WayID, b.WayMade = id, 1, "", 0
	err = ms.s.tx(ctx, func(tx dao.TxConn) error {
		if err := ms.s.holdUser(ctx, tx, b.UserID); err != nil {
			if errors.Is(err, auth.ErrNoUser) {
				return mail.ErrNoSuchUser
			}
			return err
		}
		res, err := tx.ExecContext(ctx, ms.s.q(`INSERT INTO mail_box(id, user_id, account, address, state, joined_at, joined_by)
VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`), b.ID, b.UserID, b.Account, b.Address, b.State, b.JoinedAt, b.JoinedBy)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return mail.ErrBoxTaken // the user has a row, or the account has
		}
		return ms.audit(ctx, tx, "mail.box."+b.State, "user "+strconv.FormatInt(b.UserID, 10)+" mailbox "+b.Address)
	})
	if err != nil {
		return mail.Box{}, err
	}
	return b, nil
}

// BoxStep moves the row was names to state, with that app password, and adds
// one to its generation. It changes the row only when it is still the one
// that was read: the same join, by its id, with its user and account, at the
// same generation. The generation alone would not tell a join from the next
// one of the same user and account, which begins at 1 again.
func (ms mailStore) BoxStep(ctx context.Context, was mail.Box, state, wayID string, wayMade int64) (bool, error) {
	moved := false
	err := ms.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, ms.s.q(`UPDATE mail_box SET state = ?, way_id = ?, way_made = ?, gen = gen + 1
WHERE id = ? AND user_id = ? AND account = ? AND gen = ?`), state, wayID, wayMade, was.ID, was.UserID, was.Account, was.Gen)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		moved = true
		return ms.audit(ctx, tx, "mail.box."+state, "user "+strconv.FormatInt(was.UserID, 10)+" mailbox "+was.Address)
	})
	return moved && err == nil, err
}

// BoxEnd deletes the row was names, when it is still the one that was read.
func (ms mailStore) BoxEnd(ctx context.Context, was mail.Box) (bool, error) {
	ended := false
	err := ms.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, ms.s.q("DELETE FROM mail_box WHERE id = ? AND user_id = ? AND account = ? AND gen = ?"), was.ID, was.UserID, was.Account, was.Gen)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		ended = true
		return ms.audit(ctx, tx, "mail.box.ended", "user "+strconv.FormatInt(was.UserID, 10)+" mailbox "+was.Address)
	})
	return ended && err == nil, err
}
