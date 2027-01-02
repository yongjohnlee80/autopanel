package store

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// TestAJoinIsOneUsersAndOneMailboxs: a join's row is written for a user that
// is there, once a user and once a mailbox. Each later write names the
// generation it read, and one that names an older changes nothing. A user who
// has a join is not removed until it is ended.
func TestAJoinIsOneUsersAndOneMailboxs(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			us := people(t, s, "ana", "bob")
			ana, bob := us[0], us[1]
			ms := s.Mail()
			only := func() mail.Box {
				t.Helper()
				bs, err := ms.Boxes(ctx)
				if err != nil || len(bs) != 1 {
					t.Fatalf("the joins: %+v, %v; want one", bs, err)
				}
				if b, ok, err := ms.BoxOf(ctx, bs[0].UserID); err != nil || !ok || b != bs[0] {
					t.Fatalf("the user's own join: %+v, %v, %v; want %+v", b, ok, err, bs[0])
				}
				if b, ok, err := ms.BoxOf(ctx, bs[0].UserID+1000); err != nil || ok {
					t.Fatalf("the join of a user who has none: %+v, %v, %v", b, ok, err)
				}
				return bs[0]
			}

			if id, ok, err := ms.UserID(ctx, "ana"); err != nil || !ok || id != ana.ID {
				t.Fatalf("ana's id = %d, %v, %v", id, ok, err)
			}
			if _, ok, err := ms.UserID(ctx, "nobody"); err != nil || ok {
				t.Fatalf("a user that is not there: %v, %v", ok, err)
			}

			join := func(user int64, account string) error {
				_, err := ms.BoxJoin(ctx, mail.Box{UserID: user, Account: account, Address: account + "@example.com", State: mail.BoxJoining, JoinedAt: 10, JoinedBy: "root"})
				return err
			}
			if err := join(ana.ID, "b"); err != nil {
				t.Fatal(err)
			}
			first := only()
			if len(first.ID) != 32 || first.UserID != ana.ID || first.UserName != "ana" || first.Account != "b" || first.Address != "b@example.com" || first.State != mail.BoxJoining ||
				first.Gen != 1 || first.WayID != "" || first.WayMade != 0 || first.JoinedAt != 10 || first.JoinedBy != "root" {
				t.Fatalf("the row as written: %+v", first)
			}
			for what, c := range map[string]struct {
				err  error
				want error
			}{
				"a second mailbox for one user": {join(ana.ID, "c"), mail.ErrBoxTaken},
				"a second user for one mailbox": {join(bob.ID, "b"), mail.ErrBoxTaken},
				"a user that is not there":      {join(999999, "d"), mail.ErrNoSuchUser},
			} {
				if !errors.Is(c.err, c.want) {
					t.Errorf("%s: %v; want %v", what, c.err, c.want)
				}
			}
			if got := only(); got != first {
				t.Fatalf("a refused join changed the row: %+v", got)
			}

			// A step names the generation it read.
			if ok, err := ms.BoxStep(ctx, first, mail.BoxJoined, "w1", 100); err != nil || !ok {
				t.Fatalf("the first step: %v, %v", ok, err)
			}
			second := only()
			if second.State != mail.BoxJoined || second.WayID != "w1" || second.WayMade != 100 || second.Gen != 2 {
				t.Fatalf("after the step: %+v", second)
			}
			if ok, err := ms.BoxStep(ctx, first, mail.BoxBroken, "", 0); err != nil || ok {
				t.Fatalf("a step that names the generation before: %v, %v; want it to change nothing", ok, err)
			}
			other := second
			other.Account = "c"
			if ok, err := ms.BoxStep(ctx, other, mail.BoxBroken, "", 0); err != nil || ok {
				t.Fatalf("a step that names another account: %v, %v", ok, err)
			}
			if ok, err := ms.BoxEnd(ctx, first); err != nil || ok {
				t.Fatalf("an end that names the generation before: %v, %v", ok, err)
			}
			if got := only(); got != second {
				t.Fatalf("a write that named another row changed this one: %+v", got)
			}

			// A user who has a join is not removed; one who has none is.
			if err := s.Users().RemoveUser(ctx, ana.ID); !errors.Is(err, auth.ErrHasMailbox) {
				t.Fatalf("removing a joined user: %v; want auth.ErrHasMailbox", err)
			}
			if err := s.Users().RemoveUser(ctx, bob.ID); err != nil {
				t.Fatalf("removing a user with no join: %v", err)
			}
			if ok, err := ms.BoxEnd(ctx, second); err != nil || !ok {
				t.Fatalf("the end: %v, %v", ok, err)
			}
			if bs, err := ms.Boxes(ctx); err != nil || len(bs) != 0 {
				t.Fatalf("after the end: %+v, %v", bs, err)
			}

			// The same user joined to the same account again is another join.
			// It begins at the first generation again and reaches the second
			// as the one before did, so only its id tells them apart: what
			// was read of the join before changes nothing of this one.
			if err := join(ana.ID, "b"); err != nil {
				t.Fatal(err)
			}
			again := only()
			if again.ID == first.ID || again.Gen != 1 {
				t.Fatalf("the join made again: id %q (the one before: %q), generation %d", again.ID, first.ID, again.Gen)
			}
			if ok, err := ms.BoxStep(ctx, first, mail.BoxBroken, "", 0); err != nil || ok {
				t.Fatalf("a step that names the join before, at this one's generation: %v, %v; want it to change nothing", ok, err)
			}
			if ok, err := ms.BoxStep(ctx, again, mail.BoxJoined, "w2", 200); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if ok, err := ms.BoxStep(ctx, second, mail.BoxBroken, "", 0); err != nil || ok {
				t.Fatalf("a step that names the join before, at this one's second generation: %v, %v; want it to change nothing", ok, err)
			}
			if ok, err := ms.BoxEnd(ctx, second); err != nil || ok {
				t.Fatalf("an end that names the join before, at this one's second generation: %v, %v; want it to change nothing", ok, err)
			}
			now := only()
			if now.ID != again.ID || now.State != mail.BoxJoined || now.WayID != "w2" || now.Gen != 2 {
				t.Fatalf("the join made again, after writes that named the one before: %+v", now)
			}
			if ok, err := ms.BoxEnd(ctx, now); err != nil || !ok {
				t.Fatalf("the end of the join made again: %v, %v", ok, err)
			}
			if err := s.Users().RemoveUser(ctx, ana.ID); err != nil {
				t.Fatalf("removing the user once the join is ended: %v", err)
			}
		})
	}
}

// A join and a removal of its user at the same moment end one of two ways,
// and each is said in words an administrator can act on: the removal waits
// for the join and is refused as a joined user's removal is, or the join
// waits for the removal and finds no user. Neither ends on the table's own
// refusal. PostgreSQL only: SQLite's transactions never overlap, and
// TestAJoinIsOneUsersAndOneMailboxs has both orders one after the other.
//
// Each side is the store's own call. The test holds the first one between its
// writes and its commit by a row of its own, and takes each next step when
// the database says the one before is waiting. It runs on a connection whose
// transactions read what has committed at each statement, and on one whose
// default is a snapshot taken at the transaction's start.
func TestAJoinAndARemovalOfItsUserAtOnce(t *testing.T) {
	dsn := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PostgreSQL only: set AUTOPANEL_TEST_POSTGRES_DSN")
	}
	base := engines(t)[dao.DialectPostgres]
	snapshot := snapshotStore(t, dsn)
	other := people(t, base, "someone")[0] // whose row the test's own transaction joins, to hold a join at its insert

	for name, s := range map[string]*Store{"read committed by default": base, "repeatable read by default": snapshot} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			member := func(who string) auth.User {
				t.Helper()
				u, err := base.Users().AddUser(ctx, who+"-"+name[:6], auth.RoleMember, nil, "a verifier", false)
				if err != nil || u.Root {
					t.Fatalf("the user for this case: %+v, %v", u, err)
				}
				return u
			}
			ms := s.Mail()

			// The join first. Another join to the same account, not committed,
			// holds it at its insert: it has its user's row by then.
			u, account := member("ana"), "acct-"+name[:6]
			held, err := s.conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Rollback() }()
			if _, err := held.ExecContext(ctx, "INSERT INTO mail_box(id, user_id, account, address, state, joined_at, joined_by) VALUES ($3, $1, $2, 'x@example.com', 'joined', 0, 'the test')", other.ID, account, "held-"+account); err != nil {
				t.Fatal(err)
			}
			joined, removed := make(chan error, 1), make(chan error, 1)
			go func() {
				_, err := ms.BoxJoin(ctx, mail.Box{UserID: u.ID, Account: account, Address: "ana@example.com", State: mail.BoxJoining, JoinedAt: 1, JoinedBy: "root"})
				joined <- err
			}()
			waitsForALock(t, s, "INSERT INTO mail_box")
			go func() { removed <- s.Users().RemoveUser(ctx, u.ID) }()
			waitsForALock(t, s, "SELECT 1 FROM app_user WHERE id = $1 FOR UPDATE")
			select {
			case err := <-removed:
				t.Fatalf("the removal finished while a join held the user's row: %v", err)
			default:
			}
			if err := held.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-joined; err != nil {
				t.Fatalf("the join: %v", err)
			}
			if err := <-removed; !errors.Is(err, auth.ErrHasMailbox) {
				t.Fatalf("the removal, once the join had committed: %v; want auth.ErrHasMailbox", err)
			}
			if _, found, err := ms.UserID(ctx, u.Name); err != nil || !found {
				t.Fatalf("the joined user after the refused removal: %v, %v", found, err)
			}

			// The removal first. A secret of the user's, held by the test, keeps
			// it at its last delete: the user's row is deleted by then, not committed.
			u = member("ben")
			secret := theirs(u.ID)[1]
			if _, err := base.conn.ExecContext(ctx, "INSERT INTO secret(name, value, updated_at) VALUES ($1, $2, 0)", secret, []byte("a seed")); err != nil {
				t.Fatal(err)
			}
			held2, err := s.conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held2.Rollback() }()
			if _, err := held2.ExecContext(ctx, "SELECT 1 FROM secret WHERE name = $1 FOR UPDATE", secret); err != nil {
				t.Fatal(err)
			}
			go func() { removed <- s.Users().RemoveUser(ctx, u.ID) }()
			waitsForALock(t, s, "DELETE FROM secret")
			go func() {
				_, err := ms.BoxJoin(ctx, mail.Box{UserID: u.ID, Account: account + "-2", Address: "ben@example.com", State: mail.BoxJoining, JoinedAt: 1, JoinedBy: "root"})
				joined <- err
			}()
			waitsForALock(t, s, "SELECT 1 FROM app_user WHERE id = $1 FOR SHARE")
			if err := held2.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-removed; err != nil {
				t.Fatalf("the removal: %v", err)
			}
			if err := <-joined; !errors.Is(err, mail.ErrNoSuchUser) {
				t.Fatalf("the join, once the removal had committed: %v; want mail.ErrNoSuchUser", err)
			}
			if bs, err := ms.Boxes(ctx); err != nil || len(bs) != 1 {
				t.Fatalf("the joins after both: %+v, %v; want the first case's one", bs, err)
			}
			// The first case's join is ended, so the next case starts with none.
			bs, _ := ms.Boxes(ctx)
			if ok, err := ms.BoxEnd(ctx, bs[0]); err != nil || !ok {
				t.Fatalf("ending the first case's join: %v, %v", ok, err)
			}
		})
	}
}

// TestAMailDomainGoesWithItsDKIMRows: removing a mail domain removes its DKIM
// rows with it, in the one transaction, and leaves its neighbour's. The
// records it published stay named, each until it is withdrawn: Owners lists
// the removed domain while one is left.
func TestAMailDomainGoesWithItsDKIMRows(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			ms := s.Mail()
			if err := ms.Create(ctx, "mail.example.net", "example.net"); err != nil {
				t.Fatal(err)
			}
			if err := ms.AddDomain(ctx, "example.org"); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"example.net", "example.org"} {
				for _, sel := range []string{"ap202612e", "ap202612r"} {
					if err := ms.PutDKIM(ctx, d, mail.DKIMRow{Selector: sel, Step: "signing", Since: 1}); err != nil {
						t.Fatal(err)
					}
				}
				if err := ms.PutOwned(ctx, d, mail.Owned{Record: mail.Record{Name: d, Type: "MX", Value: "10 mail.example.net"}, RemoteID: "id-" + d}); err != nil {
					t.Fatal(err)
				}
			}

			if err := ms.RemoveDomain(ctx, "example.org"); err != nil {
				t.Fatal(err)
			}
			if rows, err := ms.DKIM(ctx, "example.org"); err != nil || len(rows) != 0 {
				t.Fatalf("a removed domain's DKIM rows: %+v, %v", rows, err)
			}
			if rows, err := ms.DKIM(ctx, "example.net"); err != nil || len(rows) != 2 {
				t.Fatalf("the DKIM rows of the domain that stays: %+v, %v", rows, err)
			}
			if ds, err := ms.Domains(ctx); err != nil || !slices.Equal(ds, []string{"example.net"}) {
				t.Fatalf("the domains: %v, %v", ds, err)
			}
			if owners, err := ms.Owners(ctx); err != nil || !slices.Equal(owners, []string{"example.net", "example.org"}) {
				t.Fatalf("the owners while the removed domain's record is published: %v, %v", owners, err)
			}
			if err := ms.RemoveDomain(ctx, "example.org"); !errors.Is(err, mail.ErrNoDomain) {
				t.Fatalf("removing it again: %v", err)
			}

			// A row is forgotten only while it names the record that was
			// withdrawn: one that names another by now is left.
			if err := ms.DeleteOwned(ctx, "example.org", "example.org", "MX", "another-id"); err != nil {
				t.Fatal(err)
			}
			if owners, err := ms.Owners(ctx); err != nil || !slices.Equal(owners, []string{"example.net", "example.org"}) {
				t.Fatalf("the owners after forgetting a record the row does not name: %v, %v", owners, err)
			}
			if err := ms.DeleteOwned(ctx, "example.org", "example.org", "MX", "id-example.org"); err != nil {
				t.Fatal(err)
			}
			if owners, err := ms.Owners(ctx); err != nil || !slices.Equal(owners, []string{"example.net"}) {
				t.Fatalf("the owners once it is withdrawn: %v, %v", owners, err)
			}
		})
	}
}

// TestTheRecordOfAMoveGoesWithItsMail: a mail set up after the first was
// removed has a server of its own, which was not moved.
func TestTheRecordOfAMoveGoesWithItsMail(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			ms := s.Mail()
			if err := ms.SetUpdating(ctx, `{"step":"moving"}`); err != nil {
				t.Fatal(err)
			}
			if got, err := ms.Updating(ctx); err != nil || got != `{"step":"moving"}` {
				t.Fatalf("the record = %q, %v", got, err)
			}
			if err := ms.Drop(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := ms.Updating(ctx); err != nil || got != "" {
				t.Errorf("the record after mail was removed = %q, %v", got, err)
			}
		})
	}
}

// TestWhichAccountsForwardOnIsKept, on both engines: none is another answer
// than never written down, and mail's removal takes it.
func TestWhichAccountsForwardOnIsKept(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, ms := context.Background(), s.Mail()
			want := func(ids []string, known bool) {
				t.Helper()
				if got, ok, err := ms.StillForwarding(ctx); err != nil || ok != known || !slices.Equal(got, ids) {
					t.Fatalf("%q, %v, %v; want %q, %v", got, ok, err, ids, known)
				}
			}
			want(nil, false)
			for _, ids := range [][]string{{"c", "b"}, {}} {
				if err := ms.SetStillForwarding(ctx, ids); err != nil {
					t.Fatal(err)
				}
				want(ids, true)
			}
			if err := ms.Drop(ctx); err != nil {
				t.Fatal(err)
			}
			want(nil, false)
			if err := s.PutSetting(ctx, stillSetting, "no list"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ms.StillForwarding(ctx); err == nil {
				t.Error("what is no list is read")
			}
		})
	}
}
