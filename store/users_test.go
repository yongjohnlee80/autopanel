package store

import (
	"context"
	"errors"
	"testing"

	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// Removing a user takes everything of theirs in the vault: the second
// factor's seed, and the seed of an enrolment begun and never confirmed. The
// second was once left behind, where it would have waited for the next user
// given that id.
func TestRemovingAUserRemovesEverySecretOfTheirs(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			v := unlocked(t)
			us := s.Users()
			// The first user of a store is root, who is never removed: ana and bob come after.
			if _, err := us.AddUser(ctx, "first", auth.RoleViewer, nil, "a verifier", false); err != nil {
				t.Fatal(err)
			}
			ana, err := us.AddUser(ctx, "ana", auth.RoleViewer, nil, "a verifier", false)
			if err != nil {
				t.Fatal(err)
			}
			bob, err := us.AddUser(ctx, "bob", auth.RoleViewer, nil, "a verifier", false)
			if err != nil {
				t.Fatal(err)
			}
			names := auth.UserSecrets(ana.ID)
			if len(names) < 2 {
				t.Fatalf("a user's secrets are the seed and the pending seed at least: %q", names)
			}
			for _, u := range []auth.User{ana, bob} {
				for _, name := range auth.UserSecrets(u.ID) {
					if err := s.PutSecret(ctx, v, name, []byte("a seed")); err != nil {
						t.Fatal(err)
					}
				}
			}

			if err := us.RemoveUser(ctx, ana.ID); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if _, err := s.Secret(ctx, v, name); !errors.Is(err, ErrNoSecret) {
					t.Errorf("%s outlived its user: %v", name, err)
				}
			}
			// Another user's are theirs still.
			for _, name := range auth.UserSecrets(bob.ID) {
				if got, err := s.Secret(ctx, v, name); err != nil || string(got) != "a seed" {
					t.Errorf("%s of a user who was not removed: %q, %v", name, got, err)
				}
			}
		})
	}
}
