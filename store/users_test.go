package store

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// people makes a store's first user, who is root and never removed, and then
// one user a name.
func people(t *testing.T, s *Store, names ...string) []auth.User {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Users().AddUser(ctx, "first", auth.RoleViewer, nil, "a verifier", false); err != nil {
		t.Fatal(err)
	}
	var out []auth.User
	for _, name := range names {
		u, err := s.Users().AddUser(ctx, name, auth.RoleViewer, nil, "a verifier", false)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, u)
	}
	return out
}

// theirs is what the vault holds for one user, written out here and not taken
// from auth.UserSecrets: the test says what the names are.
func theirs(id int64) []string {
	n := strconv.FormatInt(id, 10)
	return []string{"auth/totp/" + n, "auth/totp-pending/" + n}
}

// Removing a user takes everything of theirs in the vault: the second
// factor's seed, and the seed of an enrolment begun and never confirmed. The
// second was once left behind.
func TestRemovingAUserRemovesEverySecretOfTheirs(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			v := unlocked(t)
			us := people(t, s, "ana", "bob")
			ana, bob := us[0], us[1]
			if got, want := auth.UserSecrets(ana.ID), theirs(ana.ID); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("a user's secrets are %q; want %q", got, want)
			}
			for _, u := range us {
				for _, name := range theirs(u.ID) {
					if err := s.PutUserSecret(ctx, v, u.ID, name, []byte("a seed")); err != nil {
						t.Fatal(err)
					}
				}
			}

			if err := s.Users().RemoveUser(ctx, ana.ID); err != nil {
				t.Fatal(err)
			}
			for _, name := range theirs(ana.ID) {
				if _, err := s.Secret(ctx, v, name); !errors.Is(err, ErrNoSecret) {
					t.Errorf("%s outlived its user: %v", name, err)
				}
			}
			// Another user's are theirs still.
			for _, name := range theirs(bob.ID) {
				if got, err := s.Secret(ctx, v, name); err != nil || string(got) != "a seed" {
					t.Errorf("%s of a user who was not removed: %q, %v", name, got, err)
				}
			}
		})
	}
}

// A user's secret is written only while the user exists: not after the
// removal, not under a name that is not theirs.
func TestAUsersSecretIsWrittenOnlyWhileTheUserExists(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			v := unlocked(t)
			us := people(t, s, "ana", "bob", "cyd")
			ana, bob, cyd := us[0], us[1], us[2]

			// The removal first: nothing is written afterwards.
			if err := s.Users().RemoveUser(ctx, ana.ID); err != nil {
				t.Fatal(err)
			}
			for _, name := range theirs(ana.ID) {
				if err := s.PutUserSecret(ctx, v, ana.ID, name, []byte("a seed")); !errors.Is(err, auth.ErrNoUser) {
					t.Errorf("writing %s after its user was removed: %v; want auth.ErrNoUser", name, err)
				}
				if _, err := s.Secret(ctx, v, name); !errors.Is(err, ErrNoSecret) {
					t.Errorf("%s was written for a user who is gone: %v", name, err)
				}
			}

			// Only a user's own names: not another user's, not any other secret's.
			for _, name := range []string{theirs(cyd.ID)[1], "cloudflare_api_token", ""} {
				if err := s.PutUserSecret(ctx, v, bob.ID, name, []byte("a seed")); !errors.Is(err, errNotTheirs) {
					t.Errorf("writing %q as bob's: %v; want errNotTheirs", name, err)
				}
			}

			// And a user who is there is written for.
			if err := s.PutUserSecret(ctx, v, cyd.ID, theirs(cyd.ID)[0], []byte("a seed")); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Secret(ctx, v, theirs(cyd.ID)[0]); err != nil || string(got) != "a seed" {
				t.Errorf("a secret of a user who is there: %q, %v", got, err)
			}
		})
	}
}

// waitsForALock returns once a statement of this database that begins with
// stmt is waiting for a lock: the moment a test may take its next step.
func waitsForALock(t *testing.T, s *Store, stmt string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		rows, err := s.conn.QueryContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE $1", stmt+"%")
		if err != nil {
			t.Fatal(err)
		}
		var n int
		rows.Next()
		err = errors.Join(rows.Scan(&n), rows.Close())
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no statement beginning %q came to wait for a lock", stmt)
}

// A removal that meets a write of one of the user's secrets waits for it, and
// then removes what it wrote. PostgreSQL only: SQLite's transactions never
// overlap. The write is PutUserSecret itself and the removal RemoveUser
// itself; the test holds the write between its check of the user and its
// commit by holding the secret's own row, and takes each next step when the
// database says the one before is waiting.
//
// It runs twice: on a connection whose transactions read what has committed
// at each statement, PostgreSQL's default, and on one whose default is a
// snapshot taken at the transaction's start, where a removal that waited would
// not see the write unless it asked to.
func TestARemovalThatMeetsAWriteRemovesWhatItWrote(t *testing.T) {
	dsn := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PostgreSQL only: set AUTOPANEL_TEST_POSTGRES_DSN")
	}
	base := engines(t)[dao.DialectPostgres] // opened, emptied now and emptied again at the end
	snapshot, err := Open(context.Background(), Config{Engine: dao.DialectPostgres, DSN: dsn + "&default_transaction_isolation=repeatable%20read"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Close() })
	people(t, base) // the store's first user, who is root: the cases' users come after

	for name, s := range map[string]*Store{"read committed by default": base, "repeatable read by default": snapshot} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rows, err := s.conn.QueryContext(ctx, "SHOW default_transaction_isolation")
			if err != nil {
				t.Fatal(err)
			}
			var level string
			rows.Next()
			if err := errors.Join(rows.Scan(&level), rows.Close()); err != nil {
				t.Fatal(err)
			}
			if want := name[:len(name)-len(" by default")]; level != want {
				t.Fatalf("this connection's default is %q; the case is %q", level, want)
			}

			v := unlocked(t)
			who := "bob-" + level[:4]
			u, err := base.Users().AddUser(ctx, who, auth.RoleViewer, nil, "a verifier", false)
			if err != nil || u.Root {
				t.Fatalf("the user for this case: %+v, %v", u, err)
			}
			secret := theirs(u.ID)[1]

			// The secret's row is held by a transaction of the test's own, so the
			// write, having checked the user and taken its row, waits at its insert.
			held, err := s.conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Rollback() }()
			if _, err := held.ExecContext(ctx, "INSERT INTO secret(name, value, updated_at) VALUES ($1, $2, 0)", secret, []byte("held")); err != nil {
				t.Fatal(err)
			}
			wrote, removed := make(chan error, 1), make(chan error, 1)
			go func() { wrote <- s.PutUserSecret(ctx, v, u.ID, secret, []byte("a seed")) }()
			waitsForALock(t, s, "INSERT INTO secret")

			// The removal now meets the write: it waits for the user's row.
			go func() { removed <- s.Users().RemoveUser(ctx, u.ID) }()
			waitsForALock(t, s, "DELETE FROM app_user")
			select {
			case err := <-removed:
				t.Fatalf("the removal finished while a write held the user's row: %v", err)
			default:
			}

			// The write goes on and commits; the removal goes on after it.
			if err := held.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-wrote; err != nil {
				t.Fatalf("the write: %v", err)
			}
			if err := <-removed; err != nil {
				t.Fatalf("the removal, once the write had committed: %v", err)
			}
			if _, err := s.Secret(ctx, v, secret); !errors.Is(err, ErrNoSecret) {
				t.Errorf("%s outlived a removal that waited for its write: %v", secret, err)
			}
		})
	}
}
