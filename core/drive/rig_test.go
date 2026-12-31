package drive_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/dao/postgres"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// rig is a drive over a real store, with a clock the test moves and members
// made by name. Each test runs on SQLite, and on PostgreSQL when CI names one.
type rig struct {
	t      *testing.T
	ctx    context.Context
	st     *store.Store
	d      *drive.Drive
	engine string
	clock  atomic.Int64
	ids    map[string]int64
	raw    dao.DataConn // PostgreSQL only: a connection of the test's own
}

// start is when every rig's clock starts.
const start = int64(1_800_000_000)

// live is the browser login's own rule, as the app wires it.
func live(s drive.Session, at time.Time) bool {
	return s.Host == auth.HostApp && !auth.SessionOver(s.Host, s.Created, s.Seen, at)
}

// small are limits small enough to reach in a test.
func small() drive.Limits {
	l := drive.DefaultLimits()
	l.File, l.Quota = 1000, 3000
	l.FolderNodes, l.Depth, l.DriveNodes = 5, 4, 12
	l.Page, l.Shares = 3, 2
	return l
}

var driveTables = []string{"drive_content", "drive_device", "drive_share", "drive_node", "drive_quota", "web_session", "audit", "keyslot", "mail_box", "app_user"}

// rigs are the engines a test runs on.
func rigs(t *testing.T, limits drive.Limits) map[string]*rig {
	t.Helper()
	ctx := context.Background()
	out := map[string]*rig{}
	add := func(engine string, st *store.Store) *rig {
		r := &rig{t: t, ctx: ctx, st: st, engine: engine, ids: map[string]int64{}}
		r.clock.Store(start)
		r.d = drive.New(st.Drives(), limits, live)
		r.d.SetNow(func() time.Time { return time.Unix(r.clock.Load(), 0) })
		// The store's first user is the one a host was set up with, and is
		// never disabled: no test's member is that one.
		if _, err := st.Users().AddUser(ctx, "first", auth.RoleMember, nil, "a verifier", false); err != nil {
			t.Fatal(err)
		}
		out[engine] = r
		return r
	}
	s, err := store.Open(ctx, store.Config{Engine: dao.DialectSQLite, Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	add(dao.DialectSQLite, s)
	if dsn := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN"); dsn != "" {
		p, err := store.Open(ctx, store.Config{Engine: dao.DialectPostgres, DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := postgres.OpenNamed(ctx, "drive-test", dsn)
		if err != nil {
			t.Fatal(err)
		}
		clear := func() {
			for _, table := range driveTables {
				_, _ = raw.ExecContext(ctx, "DELETE FROM "+table)
			}
		}
		clear() // the schema is shared with other packages' tests: start empty
		t.Cleanup(func() { clear(); _ = raw.Close(); _ = p.Close() })
		add(dao.DialectPostgres, p).raw = raw
	}
	return out
}

// snapshotByDefault opens the rig's PostgreSQL store again on connections
// whose transactions are Repeatable Read unless they ask otherwise, as a
// role or a database can be set to.
func (r *rig) snapshotByDefault() {
	r.t.Helper()
	u, err := url.Parse(os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		r.t.Skip("this case adds a setting to the DSN, and needs it in its URL form")
	}
	q := u.Query()
	q.Set("default_transaction_isolation", "repeatable read")
	u.RawQuery = q.Encode()
	st, err := store.Open(r.ctx, store.Config{Engine: dao.DialectPostgres, DSN: u.String()})
	r.must(err)
	r.t.Cleanup(func() { _ = st.Close() })
	r.st, r.d = st, drive.New(st.Drives(), r.d.Limits(), live)
	r.d.SetNow(func() time.Time { return time.Unix(r.clock.Load(), 0) })
}

// each runs a test on every engine.
func each(t *testing.T, limits drive.Limits, fn func(t *testing.T, r *rig)) {
	t.Helper()
	for engine, r := range rigs(t, limits) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			fn(t, r)
		})
	}
}

func (r *rig) now() int64             { return r.clock.Load() }
func (r *rig) pass(d time.Duration)   { r.clock.Add(int64(d / time.Second)) }
func (r *rig) at(d time.Duration)     { r.clock.Store(start + int64(d/time.Second)) }
func (r *rig) limits() drive.Limits   { return r.d.Limits() }
func (r *rig) drives() drive.Store    { return r.st.Drives() }
func (r *rig) must(err error)         { r.t.Helper(); r.is(err, nil) }
func (r *rig) cookie(n string) string { return "cookie of " + n }

// must2 is must for a call that answers something too.
func (r *rig) must2(_ any, err error) { r.t.Helper(); r.is(err, nil) }

// is fails the test unless err is want (nil: no error).
func (r *rig) is(err, want error) {
	r.t.Helper()
	if want == nil && err != nil || want != nil && !errors.Is(err, want) {
		r.t.Fatalf("got %v, want %v", err, want)
	}
}

// who is the member of that name, made at first use.
func (r *rig) who(name string) int64 {
	r.t.Helper()
	if id, ok := r.ids[name]; ok {
		return id
	}
	u, err := r.st.Users().AddUser(r.ctx, name, auth.RoleMember, nil, "a verifier", false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ids[name] = u.ID
	return u.ID
}

// admin makes an administrator of that name: the drive gives one nothing.
func (r *rig) admin(name string) int64 {
	r.t.Helper()
	u, err := r.st.Users().AddUser(r.ctx, name, auth.RoleAdmin, &keyslot.PassphraseSlot{}, "", false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ids[name] = u.ID
	return u.ID
}

// session signs a member in on the application host now, and answers what
// the store keeps of the session's cookie.
func (r *rig) session(name string) []byte {
	r.t.Helper()
	return r.sessionOn(name, r.cookie(name), auth.HostApp)
}

func (r *rig) sessionOn(name, cookie, host string) []byte {
	r.t.Helper()
	hash := sha256.Sum256([]byte(cookie))
	if _, err := r.st.Sessions().Session(r.ctx, hash); err == nil {
		// The member is at the page: the session is seen now, as a call of
		// theirs would make it.
		r.must(r.st.Sessions().TouchSession(r.ctx, hash, r.now()))
		return hash[:]
	}
	err := r.st.Sessions().PutSession(r.ctx, auth.Session{IDHash: hash, CSRFKey: hash, UserID: r.who(name), Host: host,
		CreatedAt: r.now(), SeenAt: r.now()}, auth.MaxSessions, func(auth.Session) bool { return false })
	if err != nil {
		r.t.Fatal(err)
	}
	return hash[:]
}

func (r *rig) signOut(name string) {
	r.t.Helper()
	r.must(r.st.Sessions().EndSession(r.ctx, sha256.Sum256([]byte(r.cookie(name)))))
}

func (r *rig) disable(name string, disabled bool) {
	r.t.Helper()
	r.must(r.st.Users().SetDisabled(r.ctx, r.who(name), disabled))
}

// mkdir makes a folder as a member and answers its ID.
func (r *rig) mkdir(as string, in int64, name string) int64 {
	r.t.Helper()
	n, err := r.d.AddFolder(r.ctx, r.who(as), in, name)
	if err != nil {
		r.t.Fatalf("a folder %q: %v", name, err)
	}
	return n.ID
}

func (r *rig) share(as string, node int64, with, access string) {
	r.t.Helper()
	r.who(with)
	if err := r.d.SetShare(r.ctx, r.who(as), node, with, access); err != nil {
		r.t.Fatalf("sharing %d with %s: %v", node, with, err)
	}
}

// hashOf is what the store keeps of a session's cookie.
func hashOf(cookie string) []byte {
	sum := sha256.Sum256([]byte(cookie))
	return sum[:]
}

// key is a wrapped key of the length a content's key has.
func key(fill byte) []byte { return bytes.Repeat([]byte{fill}, drive.WrappedKey) }

// begin asks for an upload as a member, in that member's session.
func (r *rig) begin(as string, ask drive.Upload) (string, error) {
	return r.d.Begin(r.ctx, r.who(as), r.session(as), ask)
}

// sent is an upload that was begun and claimed: its one sender has it.
func (r *rig) sent(as string, ask drive.Upload) drive.Claimed {
	r.t.Helper()
	ticket, err := r.begin(as, ask)
	if err != nil {
		r.t.Fatalf("begin %+v: %v", ask, err)
	}
	c, err := r.d.Claim(r.ctx, ticket, r.who(as), r.session(as))
	if err != nil {
		r.t.Fatalf("claim %+v: %v", ask, err)
	}
	return c
}

func (r *rig) commit(c drive.Claimed) (drive.File, error) {
	return r.d.Commit(r.ctx, c.Content, c.Attempt, key(7), 1)
}

// put uploads a file whole and answers it.
func (r *rig) put(as string, in int64, name string, size int64) drive.File {
	r.t.Helper()
	f, err := r.commit(r.sent(as, drive.Upload{Folder: in, Name: name, Size: size}))
	if err != nil {
		r.t.Fatalf("commit %q: %v", name, err)
	}
	return f
}

// content reads a content's row.
func (r *rig) content(id int64) (c drive.Content, ok bool) {
	r.t.Helper()
	r.must(r.drives().View(r.ctx, func(rd drive.Reads) error {
		c, ok = rd.Content(id)
		return nil
	}))
	return c, ok
}

// node reads a node's row.
func (r *rig) node(id int64) (n drive.Node, ok bool) {
	r.t.Helper()
	r.must(r.drives().View(r.ctx, func(rd drive.Reads) error {
		n, ok = rd.Node(id)
		return nil
	}))
	return n, ok
}

// state is a content's state, "" when it has no row.
func (r *rig) state(id int64) string {
	c, _ := r.content(id)
	return c.State
}

// figures checks a drive's row against its rows: used and reserved are the
// sums of its contents' sizes by state, nodes the count of its nodes, and
// used plus reserved is within what is allowed. It answers the row.
func (r *rig) figures(name string) drive.Quota {
	r.t.Helper()
	kept, counted, err := r.d.Figures(r.ctx, r.who(name))
	if err != nil {
		r.t.Fatal(err)
	}
	if kept.Used != counted.Used || kept.Reserved != counted.Reserved || kept.Nodes != counted.Nodes {
		r.t.Fatalf("%s's drive says used %d, reserved %d, nodes %d; its rows add up to %d, %d, %d",
			name, kept.Used, kept.Reserved, kept.Nodes, counted.Used, counted.Reserved, counted.Nodes)
	}
	if kept.Used+kept.Reserved > kept.Allowed {
		r.t.Fatalf("%s's drive holds %d used and %d reserved, above the %d allowed", name, kept.Used, kept.Reserved, kept.Allowed)
	}
	return kept
}

// holds checks a drive's used and reserved bytes.
func (r *rig) holds(name string, used, reserved int64) {
	r.t.Helper()
	if q := r.figures(name); q.Used != used || q.Reserved != reserved {
		r.t.Fatalf("%s's drive: used %d, reserved %d; want %d, %d", name, q.Used, q.Reserved, used, reserved)
	}
}

// names lists a folder as a member and answers its nodes' names, in order.
func (r *rig) names(as string, in int64) []string {
	r.t.Helper()
	var out []string
	after := ""
	for {
		l, err := r.d.List(r.ctx, r.who(as), drive.ListFolder, in, after)
		if err != nil {
			r.t.Fatalf("listing %d as %s: %v", in, as, err)
		}
		for _, e := range l.Nodes {
			out = append(out, e.Name)
		}
		if after = l.Next; after == "" {
			return out
		}
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
