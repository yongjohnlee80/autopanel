package store

import (
	"context"
	"errors"
	"testing"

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
				return bs[0]
			}

			if id, ok, err := ms.UserID(ctx, "ana"); err != nil || !ok || id != ana.ID {
				t.Fatalf("ana's id = %d, %v, %v", id, ok, err)
			}
			if _, ok, err := ms.UserID(ctx, "nobody"); err != nil || ok {
				t.Fatalf("a user that is not there: %v, %v", ok, err)
			}

			join := func(user int64, account string) error {
				return ms.BoxJoin(ctx, mail.Box{UserID: user, Account: account, Address: account + "@example.com", State: mail.BoxJoining, JoinedAt: 10, JoinedBy: "root"})
			}
			if err := join(ana.ID, "b"); err != nil {
				t.Fatal(err)
			}
			first := only()
			if first.UserID != ana.ID || first.Account != "b" || first.Address != "b@example.com" || first.State != mail.BoxJoining ||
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
			if err := s.Users().RemoveUser(ctx, ana.ID); err != nil {
				t.Fatalf("removing the user once the join is ended: %v", err)
			}
		})
	}
}
