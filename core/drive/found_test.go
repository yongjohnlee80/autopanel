package drive_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// TestWhatTheSweepsFound: each part is of the last sweep that had it, a whole
// clean-up and a whole listing outlive a later failure, and nothing is said
// of a bucket that was not looked at: another one, one given up on, or one
// the word came too late for.
func TestWhatTheSweepsFound(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw := &lever{}
		p := &prober{}
		b := r.buckets(sw, p)
		m := drive.NewModule(r.d, nil, sw)
		get := func() (s drive.SweepState) {
			t.Helper()
			s, err := call[drive.SweepState](t, m, "adm", "drive.sweep.get", nil)
			r.must(err)
			if s.Names == nil {
				t.Error("the names are null, and not a list")
			}
			return s
		}
		_, err := call[drive.SweepState](t, m, "adm", "drive.sweep.get", nil)
		r.is(err, drive.ErrNoBucket)
		m.SetBuckets(b)
		_, err = call[drive.SweepState](t, m, "adm", "drive.sweep.get", nil)
		r.is(err, drive.ErrNoBucket)
		r.is(b.Swept(r.ctx, 1, drive.Report{}), drive.ErrNoBucket)
		r.must2(b.Set(r.ctx, aBucket(), "s"))
		gen := func() int64 { s, err := b.Settings(r.ctx); r.must(err); return s.Generation }
		none := func(what string) {
			t.Helper()
			if s := get(); s.Tried != 0 || s.Whole != 0 || s.Listed != 0 || s.Why != "" || s.Unknown != 0 || len(s.Names) != 0 {
				t.Errorf("%s: %+v, want nothing known", what, s)
			}
		}
		none("before a sweep")

		names := []string{strings.Repeat("x", 129)}
		for i := range 12 {
			names = append(names, fmt.Sprint(i))
		}
		r.must(b.Swept(r.ctx, gen(), drive.Report{Whole: true, Strays: &drive.Strays{Unknown: 13, Names: names, Others: 2}}))
		if s := get(); s.Tried == 0 || s.Whole == 0 || s.Listed == 0 || s.Why != "" || s.Unknown != 13 || s.Others != 2 || !slices.Equal(s.Names, names[1:10]) {
			t.Errorf("a whole one: %+v", s)
		}
		r.must(b.Swept(r.ctx, gen(), drive.Report{Why: drive.WhyCore, Failed: 3}))
		if s := get(); s.Whole == 0 || s.Listed == 0 || s.Unknown != 13 || s.Why != drive.WhyCore || s.Failed != 3 {
			t.Errorf("a failed one after it: %+v", s)
		}
		r.must(b.Swept(r.ctx, gen(), drive.Report{Why: "<b>the bucket's own words</b>", Failed: -1}))
		if s := get(); s.Why != drive.WhyBucket || s.Failed != 0 {
			t.Errorf("a word that is none: %+v", s)
		}

		old, key := gen(), aBucket()
		key.KeyID = "another"
		r.must2(b.Set(r.ctx, key, "s2"))
		if s := get(); s.Unknown != 13 {
			t.Errorf("a new key for the same bucket: %+v, want what was found", s)
		}
		other := aBucket()
		other.Name = "other"
		p.err = errors.New("no such bucket")
		if _, err := b.Set(r.ctx, other, "s"); err == nil {
			t.Fatal("a bucket that failed its try was set")
		}
		p.err = nil
		if s := get(); s.Unknown != 13 {
			t.Errorf("another bucket that was not set: %+v, want what was found", s)
		}
		of1 := gen()
		r.must2(b.Set(r.ctx, other, "s"))
		none("another bucket")
		r.must2(b.Set(r.ctx, key, "s2"))
		none("the first bucket again, the other never looked at")
		for _, late := range []int64{old, of1} {
			r.is(b.Swept(r.ctx, late, drive.Report{Why: drive.WhyKeepsOld, Failed: 1, Strays: &drive.Strays{Unknown: 1}}), drive.ErrOldReport)
		}
		none("a word from before that comes late")
		r.must2(b.Set(r.ctx, other, "s"))

		c := r.sent("ann", drive.Upload{Name: "a", Size: 1})
		r.must(r.d.Abort(r.ctx, c.Content, c.Attempt))
		r.must(b.Swept(r.ctx, gen(), drive.Report{Why: drive.WhyKeepsOld, Failed: 1}))
		if s := get(); s.Owed != 1 || s.Late != 0 || s.Why != drive.WhyKeepsOld || s.Whole != 0 {
			t.Errorf("a bucket that keeps old versions: %+v", s)
		}
		_, err = call[any](t, m, "adm", "drive.bucket.leave", drive.Leaving{Endpoint: other.Endpoint, Region: other.Region, Name: other.Name, PathStyle: other.PathStyle, Owed: 1})
		r.must(err)
		none("given up on")
	})
}

// TestTheFiguresThatAreAstrayAreNamedToAnAdministrator, and a list that is
// empty is no null.
func TestTheFiguresThatAreAstrayAreNamedToAnAdministrator(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw := &lever{}
		m := drive.NewModule(r.d, nil, sw)
		b := r.buckets(sw, &prober{})
		m.SetBuckets(b)
		r.must2(b.Set(r.ctx, aBucket(), "s"))
		r.sent("bob", drive.Upload{Name: "g", Size: 5})
		for _, want := range [][]string{{}, {"bob"}} {
			s, err := call[drive.SweepState](t, m, "adm", "drive.sweep.get", nil)
			if r.must(err); s.Astray == nil || !slices.Equal(s.Astray, want) {
				t.Errorf("astray %#v, want %v", s.Astray, want)
			}
			r.must(r.drives().Change(r.ctx, r.who("bob"), 0, func(tx drive.Tx) error {
				q := tx.Quota()
				q.Reserved++
				tx.SetQuota(q)
				return nil
			}))
		}
	})
}

// TestWhatIsLate: a content dead for a day, counted from its death and from
// its lease's end, whichever is later; one that is alive never.
func TestWhatIsLate(t *testing.T) {
	limits := drive.DefaultLimits()
	each(t, limits, func(t *testing.T, r *rig) {
		r.sent("bob", drive.Upload{Name: "alive", Size: 1})
		c := r.sent("ann", drive.Upload{Name: "a", Size: 1})
		r.must(r.d.Abort(r.ctx, c.Content, c.Attempt))
		for _, step := range []struct {
			pass time.Duration
			want int64
		}{{24 * time.Hour, 0}, {limits.Lease - time.Second, 0}, {time.Second, 1}} {
			r.pass(step.pass)
			if n, err := r.d.Late(r.ctx); err != nil || n != step.want {
				t.Errorf("after %v more: %d late, %v; want %d", step.pass, n, err, step.want)
			}
		}
	})
}
