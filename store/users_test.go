package store

import (
	"context"
	"errors"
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

// A user's secret is written only while the user exists, whichever of the
// write and the removal comes first, and when they meet.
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

			// The two at once. The write holds the user's row from its check to its
			// commit, so the removal cannot finish in between: it waits, and then
			// removes what was written. This is PutUserSecret taken apart, with the
			// removal started inside it.
			name := theirs(bob.ID)[1]
			sealed, err := v.Seal(secretAAD(name), []byte("a seed"))
			if err != nil {
				t.Fatal(err)
			}
			removed := make(chan error, 1)
			if err := s.tx(ctx, func(tx dao.TxConn) error {
				if err := s.holdUser(ctx, tx, bob.ID); err != nil {
					return err
				}
				go func() { removed <- s.Users().RemoveUser(ctx, bob.ID) }()
				select {
				case err := <-removed:
					t.Errorf("the removal finished while a write held the user's row: %v", err)
				case <-time.After(300 * time.Millisecond):
				}
				return s.putSecret(ctx, tx, name, sealed)
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-removed:
				if err != nil {
					t.Fatalf("the removal, once the write had committed: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the removal never finished")
			}
			if _, err := s.Secret(ctx, v, name); !errors.Is(err, ErrNoSecret) {
				t.Errorf("%s outlived a removal that waited for its write: %v", name, err)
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
