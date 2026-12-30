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
		looked := func() {}
		b := r.buckets(watched{sw, func() { looked() }}, p)
		m := drive.NewModule(r.d, nil, sw)
		halts, looks := 0, 0
		var halted error
		during := func() {}
		held := 0
		m.SetHalt(func(context.Context) (func(), error) {
			halts++
			during()
			if halted != nil {
				return nil, halted
			}
			held++
			looked = func() {
				if held != 1 {
					t.Error("the last look is not made while the process is held")
				}
			}
			return func() { held-- }, nil
		})
		m.SetTurned(func(context.Context) {
			if looks++; held != 0 {
				t.Error("the process is looked at while it is still held")
			}
		})
		leave := func(ask drive.Leaving) error {
			_, err := call[any](t, m, "adm", "drive.bucket.leave", ask)
			looked = func() {}
			return err
		}
		right := drive.Leaving{Endpoint: aBucket().Endpoint, Region: aBucket().Region, Name: aBucket().Name, PathStyle: aBucket().PathStyle, Owed: 2}
		r.is(leave(right), drive.ErrNoBucket)
		m.SetBuckets(b)
		r.is(leave(right), drive.ErrNoBucket)
		r.must2(b.Set(r.ctx, aBucket(), "s"))
		r.is(leave(drive.Leaving{Endpoint: right.Endpoint, Region: right.Region, Name: right.Name, PathStyle: right.PathStyle}), drive.ErrNotAsKept) // nothing is owed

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
			"another region":   func(l *drive.Leaving) { l.Region += "x" },
			"another way":      func(l *drive.Leaving) { l.PathStyle = !l.PathStyle },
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
		if halts != 0 || looks != 7 {
			t.Errorf("refused at the first look: the process was stopped %d times; %d looks after, want 7", halts, looks)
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
		var waits string
		var err error
		during = func() { waits, err = r.begin("ann", drive.Upload{Name: "waits", Size: 1}) }
		r.is(leave(right), drive.ErrBucketInUse) // begun while the process stopped
		r.must(err)
		during = func() {}
		if _, others, err := r.drives().ForgetDead(r.ctx, 3, "drive.bucket.leave", "bucket files", ""); err != nil || !others {
			t.Errorf("the rows forgotten beside one that lives: others %v, %v", others, err)
		}
		stay("beside one that lives", 3)
		halts = 0
		r.is(leave(right), drive.ErrBucketInUse)
		stay("an upload that waits", 3)
		c, err := r.d.Claim(r.ctx, waits, r.who("ann"), r.session("ann"))
		r.must(err)
		f, err := r.commit(c)
		r.must(err)
		r.is(leave(right), drive.ErrBucketInUse)
		stay("a file that lives", 3)
		blind := drive.NewBuckets(&box{m: map[string][]byte{}}, unseen{r.drives()}, p, sw)
		r.must2(blind.Set(r.ctx, aBucket(), "s"))
		r.is(blind.Leave(r.ctx, right, nil), drive.ErrBucketInUse) // the store's own word, when both looks missed it
		stay("a file no look saw", 3)
		if r.state(c.Content) != drive.Whole {
			t.Errorf("the file's content is %q", r.state(c.Content))
		}
		if halts != 0 {
			t.Errorf("the process was stopped %d times for a bucket that can't be given up on", halts)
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
		if held != 0 {
			t.Error("the process is still held")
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
				if e.Detail != "endpoint https://s3.example.com, region "+aBucket().Region+", a name under the host, 4 deletes given up" {
					t.Errorf("the log says %q", e.Detail)
				}
			}
		}
		if said != 1 {
			t.Errorf("the log has %d entries of it, want 1", said)
		}
	})
}

// unseen is a store whose looks see no content that lives.
type unseen struct{ drive.Store }

func (unseen) Living(context.Context) (bool, error) { return false, nil }

// watched is a switch that says when it is looked at.
type watched struct {
	drive.Switch
	looked func()
}

func (w watched) On(ctx context.Context) (bool, error) { w.looked(); return w.Switch.On(ctx) }

// TestGivingUpIsNoBrowsersAct: it is typed on the host, as the bucket is.
func TestGivingUpIsNoBrowsersAct(t *testing.T) {
	for _, v := range drive.NewModule(nil, nil, nil).Verbs() {
		if v.Verb == "drive.bucket.leave" && (v.Session || !v.Privileged || !v.Mutates || v.Discloses == module.Plain) {
			t.Errorf("%+v", v.Contract)
		}
	}
}

// failing is a store of which one question fails, or whose dead have changed
// by the time their rows are to go.
type failing struct {
	drive.Store
	living, count, forget error
	fewer                 int64
}

func (f *failing) Living(ctx context.Context) (bool, error) {
	if f.living != nil {
		return false, f.living
	}
	return f.Store.Living(ctx)
}

func (f *failing) DeadCount(ctx context.Context) (int64, error) {
	if f.count != nil {
		return 0, f.count
	}
	n, err := f.Store.DeadCount(ctx)
	return n + f.fewer, err
}

func (f *failing) ForgetDead(ctx context.Context, count int64, action, subject, detail string) (int64, bool, error) {
	if f.forget != nil {
		return 0, false, f.forget
	}
	return f.Store.ForgetDead(ctx, count, action, subject, detail)
}

// TestGivingUpOnWhatCanNotBeReadIsRefused: a question that fails is never
// taken for the answer that lets the rows go, and says what it was; and the
// transaction's own count holds when both looks were told another.
func TestGivingUpOnWhatCanNotBeReadIsRefused(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		c := r.sent("ann", drive.Upload{Name: "a", Size: 1})
		r.must(r.d.Abort(r.ctx, c.Content, c.Attempt))
		down := errors.New("the store is down")
		sw, st, secrets := &lever{}, &failing{Store: r.drives()}, &box{m: map[string][]byte{}}
		b := drive.NewBuckets(secrets, st, &prober{}, sw)
		if _, _, err := b.Kept(r.ctx); !errors.Is(err, drive.ErrNoBucket) {
			t.Errorf("kept, with none set: %v", err)
		}
		r.must2(b.Set(r.ctx, aBucket(), "s"))
		ask := drive.Leaving{Endpoint: aBucket().Endpoint, Region: aBucket().Region, Name: aBucket().Name, Owed: 1}
		for name, at := range map[string]*error{"the switch": &sw.err, "what lives": &st.living, "the count": &st.count, "the transaction": &st.forget} {
			*at = down
			if err := b.Leave(r.ctx, ask, nil); !errors.Is(err, down) {
				t.Errorf("%s: %v, want what failed", name, err)
			}
			*at = nil
		}
		st.fewer, ask.Owed = 1, 2
		r.is(b.Leave(r.ctx, ask, nil), drive.ErrNotAsKept)
		st.fewer, ask.Owed = 0, 1
		if n, err := r.drives().DeadCount(r.ctx); err != nil || n != 1 {
			t.Fatalf("refused each time: %d rows are left, %v; want 1", n, err)
		}
		r.must(b.Leave(r.ctx, ask, nil)) // the control
	})
}
