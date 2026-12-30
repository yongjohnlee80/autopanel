package drive_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// TestWhatBecameOfAnUpload: at each step of its life, by its ticket, from
// another session of the member's as well; and what is told of a file is as it
// is now, whatever name it was asked for under.
func TestWhatBecameOfAnUpload(t *testing.T) {
	type upload struct {
		ticket string
		drive.Claimed
	}
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		dir := r.mkdir("ann", 0, "dir")
		is := func(what, as, ticket string, want drive.Outcome) {
			t.Helper()
			if got, err := r.d.Outcome(r.ctx, r.who(as), ticket); err != nil || got != want {
				t.Errorf("%s: %+v, %v; want %+v", what, got, err, want)
			}
		}
		none := func(what, as, ticket string) {
			t.Helper()
			if got, err := r.d.Outcome(r.ctx, r.who(as), ticket); !errors.Is(err, drive.ErrNotFound) || got != (drive.Outcome{}) {
				t.Errorf("%s: %+v, %v; want ErrNotFound", what, got, err)
			}
		}
		begin := func(as string, ask drive.Upload) (u upload) {
			t.Helper()
			var err error
			u.ticket, err = r.begin(as, ask)
			r.must(err)
			return u
		}
		claim := func(as string, u *upload) {
			t.Helper()
			var err error
			u.Claimed, err = r.d.Claim(r.ctx, u.ticket, r.who(as), r.session(as))
			r.must(err)
		}

		// Kept, under another name than was asked for.
		r.put("ann", dir, "f", 1)
		u := begin("ann", drive.Upload{Folder: dir, Name: "f", Size: 2, Number: true})
		is("begun", "ann", u.ticket, drive.Outcome{State: drive.OutcomeWaiting})
		none("another member's", "bob", u.ticket)
		none("no such ticket", "ann", u.ticket+"x")
		none("no ticket", "ann", "")
		claim("ann", &u)
		is("claimed", "ann", u.ticket, drive.Outcome{State: drive.OutcomeSending})
		f, err := r.commit(u.Claimed)
		r.must(err)
		is("committed", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "f (2)"})
		r.sessionOn("ann", "another cookie", "app")
		r.signOut("ann")
		is("the session gone that sent it", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "f (2)"})
		r.must2(r.d.Rename(r.ctx, ann, f.ID, "g"))
		is("renamed", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "g"})
		r.save("ann", f.ID, 3)
		is("replaced", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowReplaced, ID: f.ID, Name: "g"})
		r.must2(r.d.RestorePrevious(r.ctx, ann, f.ID, u.Content))
		is("brought back", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "g"})
		r.must(r.d.Trash(r.ctx, ann, f.ID))
		is("in the trash", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowTrash, ID: f.ID, Name: "g"})
		r.must(r.d.Purge(r.ctx, ann, f.ID, false))
		is("purged", "ann", u.ticket, drive.Outcome{State: drive.OutcomeKept, Now: drive.NowRemoved})
		r.pass(r.limits().Lease + r.limits().Grace + time.Minute)
		r.must(r.d.Gone(r.ctx, u.Content))
		none("its row gone", "ann", u.ticket)

		// Never kept: given up; its ticket's time over; its session over.
		u = begin("ann", drive.Upload{Name: "h", Size: 1})
		claim("ann", &u)
		r.must(r.d.Abort(r.ctx, u.Content, u.Attempt))
		is("given up", "ann", u.ticket, drive.Outcome{State: drive.OutcomeNot})
		u = begin("ann", drive.Upload{Name: "h", Size: 1})
		r.pass(r.limits().Ticket)
		is("to the last second of its ticket", "ann", u.ticket, drive.Outcome{State: drive.OutcomeWaiting})
		r.pass(time.Second)
		is("its ticket's time over", "ann", u.ticket, drive.Outcome{State: drive.OutcomeNot})
		if _, err := r.d.Claim(r.ctx, u.ticket, ann, r.session("ann")); !errors.Is(err, drive.ErrNoUpload) {
			t.Errorf("and it can be claimed: %v", err)
		}
		r.must2(r.d.Expire(r.ctx))
		is("and after the pass", "ann", u.ticket, drive.Outcome{State: drive.OutcomeNot})
		u = begin("ann", drive.Upload{Name: "h", Size: 1})
		r.signOut("ann")
		is("its session over", "ann", u.ticket, drive.Outcome{State: drive.OutcomeNot})

		// A sender that is gone: the question ends it, and it can't be kept after.
		u = begin("ann", drive.Upload{Name: "h", Size: 1})
		claim("ann", &u)
		r.pass(r.limits().Lease)
		is("to the last second of its lease", "ann", u.ticket, drive.Outcome{State: drive.OutcomeSending})
		r.pass(time.Second)
		is("its lease over", "ann", u.ticket, drive.Outcome{State: drive.OutcomeNot})
		if _, err := r.commit(u.Claimed); !errors.Is(err, drive.ErrStopped) {
			t.Errorf("a commit after that: %v", err)
		}
	})
}

// meeting is a store that lets the test act when a content's drive is looked up.
type meeting struct {
	drive.Store
	then func()
}

func (m *meeting) ContentOwner(ctx context.Context, id int64) (int64, error) {
	then := m.then
	m.then = nil
	if then != nil {
		then()
	}
	return m.Store.ContentOwner(ctx, id)
}

// TestAQuestionEndsNoSenderThatIsAlive: its lease was over when the row was read,
// and it renewed before it was to be ended.
func TestAQuestionEndsNoSenderThatIsAlive(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ticket, err := r.begin("ann", drive.Upload{Name: "f", Size: 1})
		r.must(err)
		c, err := r.d.Claim(r.ctx, ticket, r.who("ann"), r.session("ann"))
		r.must(err)
		r.pass(r.limits().Lease + time.Second)
		met := false
		d := r.over(&meeting{r.drives(), func() { met = true; r.must(r.d.Renew(r.ctx, c.Content, c.Attempt)) }})
		if o, err := d.Outcome(r.ctx, r.who("ann"), ticket); err != nil || o.State != drive.OutcomeSending || !met {
			t.Errorf("%+v, %v; the two met: %v", o, err, met)
		}
		if f, err := r.commit(c); err != nil || f.Name != "f" {
			t.Errorf("its commit: %+v, %v", f, err)
		}
	})
}

// TestAnOutcomeTellsNothingOfAFileThatMayNotBeRead: the sender knows that it was
// kept; of the file it is told only while the share is there.
func TestAnOutcomeTellsNothingOfAFileThatMayNotBeRead(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		dir := r.mkdir("ann", 0, "dir")
		r.share("ann", dir, "bob", drive.AccessWrite)
		ticket, err := r.begin("bob", drive.Upload{Folder: dir, Name: "f", Size: 1})
		r.must(err)
		c, err := r.d.Claim(r.ctx, ticket, r.who("bob"), r.session("bob"))
		r.must(err)
		f, err := r.commit(c)
		r.must(err)
		is := func(what string, want drive.Outcome) {
			t.Helper()
			if got, err := r.d.Outcome(r.ctx, r.who("bob"), ticket); err != nil || got != want {
				t.Errorf("%s: %+v, %v; want %+v", what, got, err, want)
			}
		}
		is("shared", drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "f"})
		r.must(r.d.Trash(r.ctx, r.who("ann"), f.ID))
		is("in its owner's trash", drive.Outcome{State: drive.OutcomeKept})
		r.must2(r.d.Restore(r.ctx, r.who("ann"), f.ID))
		r.share("ann", dir, "bob", drive.AccessNone)
		r.must2(r.d.Rename(r.ctx, r.who("ann"), f.ID, "a secret name"))
		is("the share gone", drive.Outcome{State: drive.OutcomeKept})
	})
}

// TestANameThatIsTakenIsNumbered: when it is asked for; with every number taken
// it is refused at the begin, and nothing is reserved.
func TestANameThatIsTakenIsNumbered(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		for i, want := range []string{"r.pdf", "r (2).pdf", "r (3).pdf", "r (4).pdf", "r (5).pdf", "r (6).pdf", "r (7).pdf", "r (8).pdf", "r (9).pdf"} {
			f, err := r.commit(r.sent("ann", drive.Upload{Name: "r.pdf", Size: 1, Number: true}))
			if err != nil || f.Name != want {
				t.Fatalf("upload %d: %+v, %v; want %q", i, f, err, want)
			}
		}
		for _, ask := range []drive.Upload{{Name: "r.pdf", Size: 1, Number: true}, {Name: "r.pdf", Size: 1}} {
			if _, err := r.begin("ann", ask); !errors.Is(err, drive.ErrNameTaken) {
				t.Errorf("%+v: %v, want ErrNameTaken", ask, err)
			}
		}
		if q := r.figures("ann"); q.Reserved != 0 || q.Used != 9 {
			t.Errorf("used %d, reserved %d", q.Used, q.Reserved)
		}
		r.mkdir("ann", 0, "photos")
		if f, err := r.commit(r.sent("ann", drive.Upload{Name: "photos", Size: 1, Number: true})); err != nil || f.Name != "photos (2)" {
			t.Errorf("beside a folder of the name: %+v, %v", f, err)
		}
	})
}

// TestAnUploadThatIsCancelled: before its claim it is over for good, and its place
// and its room are free; a claim that comes after it is refused. One that is
// being sent goes on, one that was kept stays, and another member's is untouched.
func TestAnUploadThatIsCancelled(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann, bob := r.who("ann"), r.who("bob")
		first, err := r.begin("ann", drive.Upload{Name: "a", Size: 5})
		r.must(err)
		sent := r.sent("ann", drive.Upload{Name: "b", Size: 7})
		if _, err := r.begin("ann", drive.Upload{Name: "c", Size: 1}); !errors.Is(err, drive.ErrBusy) {
			t.Fatalf("a third: %v", err) // the control
		}
		if o, err := r.d.Cancel(r.ctx, bob, first); !errors.Is(err, drive.ErrNotFound) || o.State != "" {
			t.Errorf("by another member: %+v, %v", o, err)
		}
		if q := r.figures("ann"); q.Reserved != 12 {
			t.Errorf("reserved %d after another member's word, want 12", q.Reserved)
		}
		for range 2 {
			if o, err := r.d.Cancel(r.ctx, ann, first); err != nil || o != (drive.Outcome{State: drive.OutcomeNot}) {
				t.Errorf("cancelled: %+v, %v", o, err)
			}
			if q := r.figures("ann"); q.Reserved != 7 {
				t.Errorf("reserved %d, want 7", q.Reserved)
			}
		}
		if _, err := r.d.Claim(r.ctx, first, ann, r.session("ann")); !errors.Is(err, drive.ErrNoUpload) {
			t.Errorf("a claim after it: %v", err)
		}
		again, err := r.begin("ann", drive.Upload{Name: "c", Size: 1})
		r.must(err)
		c, err := r.d.Claim(r.ctx, again, ann, r.session("ann"))
		r.must(err)
		if o, err := r.d.Cancel(r.ctx, ann, again); err != nil || o.State != drive.OutcomeSending {
			t.Errorf("one that is being sent: %+v, %v", o, err)
		}
		f, err := r.commit(c)
		r.must(err)
		if o, err := r.d.Cancel(r.ctx, ann, again); err != nil || o != (drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "c"}) {
			t.Errorf("one that was kept: %+v, %v", o, err)
		}
		r.must2(r.commit(sent))
		if o, err := r.d.Cancel(r.ctx, ann, "no such ticket"); !errors.Is(err, drive.ErrNotFound) {
			t.Errorf("no such ticket: %+v, %v", o, err)
		}
	})
}
