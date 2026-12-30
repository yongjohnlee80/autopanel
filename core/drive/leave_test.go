package drive_test

import (
	"context"
	"errors"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// TestABucketIsGivenUpOn: the rows of the dead go, all or none, only as the
// administrator was told them, with the drive off and nothing alive; the
// process is stopped before, and the core looks at it after, refused or not.
// Then another bucket can be set, which it could not be before.
func TestABucketIsGivenUpOn(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw, p := &lever{}, &prober{}
		b := r.buckets(sw, p)
		m := drive.NewModule(r.d, nil, sw)
		halts, looks := 0, 0
		var halted error
		during := func() {}
		m.SetHalt(func(context.Context) error { halts++; during(); return halted })
		m.SetTurned(func(context.Context) { looks++ })
		leave := func(ask drive.Leaving) error {
			_, err := call[any](t, m, "adm", "drive.bucket.leave", ask)
			return err
		}
		right := drive.Leaving{Endpoint: aBucket().Endpoint, Name: aBucket().Name, Owed: 2}
		r.is(leave(right), drive.ErrNoBucket)
		m.SetBuckets(b)
		r.is(leave(right), drive.ErrNoBucket)
		r.must2(b.Set(r.ctx, aBucket(), "s"))
		r.is(leave(drive.Leaving{Endpoint: right.Endpoint, Name: right.Name}), drive.ErrNotAsKept) // nothing is owed

		dead := func(name string) int64 {
			c := r.sent("ann", drive.Upload{Name: name, Size: 1})
			r.must(r.d.Abort(r.ctx, c.Content, c.Attempt))
			return c.Content
		}
		ids := []int64{dead("a"), dead("b")}
		if got, err := call[map[string]any](t, m, "adm", "drive.bucket.get", nil); err != nil || got["owed"] != 2.0 {
			t.Errorf("what is owed: %v, %v", got, err)
		}
		stay := func(what string, n int64) {
			t.Helper()
			if left, err := r.drives().DeadCount(r.ctx); err != nil || left != n {
				t.Fatalf("%s: %d rows are left, %v; want %d", what, left, err, n)
			}
		}
		// The store's own look, for what comes after the last one of the rule's.
		for _, count := range []int64{1, 3} {
			if n, others, err := r.drives().ForgetDead(r.ctx, count, "drive.bucket.leave", "bucket files", ""); err != nil || n != 2 || others {
				t.Errorf("the rows forgotten as %d: %d, others %v, %v", count, n, others, err)
			}
			stay("another count", 2)
		}
		halts, looks = 0, 0
		for name, change := range map[string]func(*drive.Leaving){
			"another endpoint": func(l *drive.Leaving) { l.Endpoint = "https://s3.example.net" },
			"another bucket":   func(l *drive.Leaving) { l.Name = "others" },
			"too few":          func(l *drive.Leaving) { l.Owed = 1 },
			"too many":         func(l *drive.Leaving) { l.Owed = 3 },
		} {
			ask := right
			change(&ask)
			if err := leave(ask); !errors.Is(err, drive.ErrNotAsKept) {
				t.Errorf("%s: %v", name, err)
			}
		}
		sw.on = true
		r.is(leave(right), drive.ErrBucketOn)
		sw.on = false
		if halts != 0 || looks != 5 {
			t.Errorf("refused at the first look: the process was stopped %d times; %d looks after, want 5", halts, looks)
		}
		stay("refused", 2)

		halted = errors.New("the unit does not stop")
		r.is(leave(right), halted)
		halted = nil
		stay("a process that does not stop", 2)

		// What changes while the process stops.
		during = func() { sw.on = true }
		r.is(leave(right), drive.ErrBucketOn)
		sw.on = false
		during = func() { ids = append(ids, dead("c")) }
		r.is(leave(right), drive.ErrNotAsKept)
		during = func() {}
		right.Owed = 3
		stay("one more by then", 3)
		waits, err := r.begin("ann", drive.Upload{Name: "waits", Size: 1})
		r.must(err)
		r.is(leave(right), drive.ErrBucketInUse)
		stay("an upload that waits", 3)
		c, err := r.d.Claim(r.ctx, waits, r.who("ann"), r.session("ann"))
		r.must(err)
		f, err := r.commit(c)
		r.must(err)
		r.is(leave(right), drive.ErrBucketInUse)
		stay("a file that lives", 3)
		if r.state(c.Content) != drive.Whole {
			t.Errorf("the file's content is %q", r.state(c.Content))
		}
		r.must(r.d.Trash(r.ctx, r.who("ann"), f.ID))
		r.must(r.d.Purge(r.ctx, r.who("ann"), f.ID, false))
		right.Owed = 4

		next := aBucket()
		next.Name = "others"
		_, err = b.Set(r.ctx, next, "s")
		r.is(err, drive.ErrBucketInUse) // the control
		halts, looks = 0, 0
		r.must(leave(right))
		if halts != 1 || looks != 1 {
			t.Errorf("done: %d stops, %d looks", halts, looks)
		}
		stay("given up", 0)
		for _, id := range ids {
			r.must(r.d.Gone(r.ctx, id)) // a sweep that is late with its word is answered
		}
		r.must2(b.Set(r.ctx, next, "s"))

		said := 0
		log, err := r.st.AuditLog(r.ctx, "drive.bucket.leave", 100)
		r.must(err)
		for _, e := range log {
			if e.Action == "drive.bucket.leave" && e.Subject == "bucket files" {
				said++
				if e.Detail != "endpoint https://s3.example.com, 4 deletes given up" {
					t.Errorf("the log says %q", e.Detail)
				}
			}
		}
		if said != 1 {
			t.Errorf("the log has %d entries of it, want 1", said)
		}
	})
}

// TestGivingUpIsNoBrowsersAct: it is typed on the host, as the bucket is.
func TestGivingUpIsNoBrowsersAct(t *testing.T) {
	for _, v := range drive.NewModule(nil, nil, nil).Verbs() {
		if v.Verb == "drive.bucket.leave" && (v.Session || !v.Privileged || !v.Mutates || v.Discloses == module.Plain) {
			t.Errorf("%+v", v.Contract)
		}
	}
}
