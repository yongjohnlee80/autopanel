package drive_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// save uploads a new content for a file and answers the content's ID.
func (r *rig) save(as string, file, size int64) int64 {
	r.t.Helper()
	c := r.sent(as, drive.Upload{File: file, Size: size})
	r.must2(r.commit(c))
	return c.Content
}

func (r *rig) versions(as string, file int64) []drive.Previous {
	r.t.Helper()
	p, err := r.d.Previous(r.ctx, r.who(as), file, "")
	r.must(err)
	if p.Next != "" {
		r.t.Errorf("there is more: %q", p.Next)
	}
	return p.Versions
}

// one checks that the file has one whole content, of the ID given, and that its
// row and what its folder shows are of that content's size.
func (r *rig) one(file, content, size int64) {
	r.t.Helper()
	n, _ := r.node(file)
	if n.Content != content || n.Size != size || r.state(content) != drive.Whole {
		r.t.Errorf("the file has the content %d of %d bytes, %q; want %d of %d, whole", n.Content, n.Size, r.state(content), content, size)
	}
}

// TestAContentIsBroughtBack: the file has it, the one it had is kept from now
// on, what is used is the same, and once more ends where it began. Who uploaded
// each, and when, is as it was.
func TestAContentIsBroughtBack(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		dir := r.mkdir("ann", 0, "ours")
		r.share("ann", dir, "bob", drive.AccessWrite)
		f := r.put("ann", dir, "f", 10)
		n, _ := r.node(f.ID)
		first := n.Content
		r.pass(time.Hour)
		replaced := r.now()
		second := r.save("bob", f.ID, 25)
		if v := r.versions("ann", f.ID); len(v) != 1 || v[0] != (drive.Previous{Content: first, Size: 10, Kept: replaced, By: "ann"}) {
			t.Fatalf("what it held: %+v", v)
		}
		before, _ := r.content(first)
		r.pass(time.Hour)
		for i, want := range []struct{ now, was, size, other int64 }{{first, second, 10, 25}, {second, first, 25, 10}} {
			r.pass(time.Minute)
			e, err := r.d.RestorePrevious(r.ctx, r.who("ann"), f.ID, want.now)
			r.must(err)
			if e.ID != f.ID || e.Size != want.size || e.Changed != r.now() || !e.Mine {
				t.Errorf("restore %d answered %+v", i, e)
			}
			r.one(f.ID, want.now, want.size)
			if v := r.versions("ann", f.ID); len(v) != 1 || v[0].Content != want.was || v[0].Kept != r.now() || v[0].Size != want.other {
				t.Errorf("restore %d: what it held: %+v", i, v)
			}
			if q := r.figures("ann"); q.Used != 35 {
				t.Errorf("restore %d: used %d, want 35", i, q.Used)
			}
		}
		after, _ := r.content(first)
		if after.By != before.By || after.Whole != before.Whole || after.Begun != before.Begun || string(after.Key) != string(before.Key) || after.Name != before.Name {
			t.Errorf("the content is %+v, and was %+v", after, before)
		}
		// 30 days are counted from the restore, not from when it was first replaced.
		r.pass(r.limits().Held - time.Second)
		r.must2(r.d.Tidy(r.ctx))
		if r.state(first) != drive.Kept {
			t.Errorf("a second before its days are over: %q", r.state(first))
		}
	})
}

// TestWhatCanNotBeBroughtBack: another file's, the one the file has, one that
// was purged, one whose days are over though the pass has not come, and any of a
// folder or of a file in the trash. Nothing changes.
func TestWhatCanNotBeBroughtBack(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		f, g := r.put("ann", 0, "f", 1), r.put("ann", 0, "g", 2)
		dir := r.mkdir("ann", 0, "dir")
		n, _ := r.node(f.ID)
		old := n.Content
		now := r.save("ann", f.ID, 3)
		try := func(what string, id, content int64, want error) {
			t.Helper()
			if _, err := r.d.RestorePrevious(r.ctx, ann, id, content); !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", what, err, want)
			}
			r.one(f.ID, now, 3)
		}
		try("another file's", g.ID, old, drive.ErrNotFound)
		try("the one it has", f.ID, now, drive.ErrNotFound)
		try("none", f.ID, 0, drive.ErrNotFound)
		try("a folder's", dir, old, drive.ErrNotFound)
		try("no such file", 1<<40, old, drive.ErrNotFound)
		r.must(r.d.Trash(r.ctx, ann, f.ID))
		try("in the trash", f.ID, old, drive.ErrTrashed)
		if _, err := r.d.Previous(r.ctx, ann, f.ID, ""); !errors.Is(err, drive.ErrTrashed) {
			t.Errorf("the list, in the trash: %v", err)
		}
		r.must2(r.d.Restore(r.ctx, ann, f.ID))
		r.pass(r.limits().Held - time.Second)
		if v := r.versions("ann", f.ID); len(v) != 1 {
			t.Errorf("a second before its days are over: %+v", v)
		}
		r.pass(time.Second)
		try("its days over", f.ID, old, drive.ErrNotFound)
		if v := r.versions("ann", f.ID); len(v) != 0 || r.state(old) != drive.Kept {
			t.Errorf("its days over, before the pass: %+v, %q", v, r.state(old))
		}
		r.must(r.d.Purge(r.ctx, ann, f.ID, true))
		try("purged", f.ID, old, drive.ErrNotFound)
		for _, bad := range []string{"x", "1", "1.x", ".", "-1.2", "0.1", "1.0"} {
			if _, err := r.d.Previous(r.ctx, ann, f.ID, bad); !errors.Is(err, drive.ErrNotFound) {
				t.Errorf("after %q: %v", bad, err)
			}
		}
	})
}

// TestWhatAFileHeldIsItsOwnersAlone: a member it is shared with, to read or to
// change, from before the replacement or after it, is refused both, and a member
// who may not know of the file is told of none.
func TestWhatAFileHeldIsItsOwnersAlone(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 1)
		n, _ := r.node(f.ID)
		r.share("ann", f.ID, "bob", drive.AccessRead)
		r.share("ann", f.ID, "cat", drive.AccessWrite)
		now := r.save("cat", f.ID, 2)
		r.share("ann", f.ID, "dan", drive.AccessRead)
		r.share("ann", f.ID, "eve", drive.AccessWrite)
		r.who("fay")
		for as, want := range map[string]error{"bob": drive.ErrNotYours, "cat": drive.ErrNotYours, "dan": drive.ErrNotYours, "eve": drive.ErrNotYours, "fay": drive.ErrNotFound} {
			p, err := r.d.Previous(r.ctx, r.who(as), f.ID, "")
			if !errors.Is(err, want) || len(p.Versions) != 0 {
				t.Errorf("%s, the list: %+v, %v; want %v", as, p, err, want)
			}
			if _, err := r.d.RestorePrevious(r.ctx, r.who(as), f.ID, n.Content); !errors.Is(err, want) {
				t.Errorf("%s, the restore: %v; want %v", as, err, want)
			}
		}
		r.one(f.ID, now, 2)
	})
}

// TestTheOldestGoesBeyondTheHundred: at the save that is one too many the oldest
// is dead and its bytes are given back; an empty one counts as any. The list has
// them by pages, the latest first, those of one second by their ID.
func TestTheOldestGoesBeyondTheHundred(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 7)
		n, _ := r.node(f.ID)
		all := []int64{n.Content}
		for i := range 100 {
			if i%3 == 0 {
				r.pass(time.Second)
			}
			all = append(all, r.save("ann", f.ID, int64(i%2)))
		}
		if q := r.figures("ann"); r.state(all[0]) != drive.Kept || q.Used != 7+50 {
			t.Fatalf("a hundred: the oldest is %q, used %d", r.state(all[0]), q.Used)
		}
		entries := func() int {
			log, err := r.st.AuditLog(r.ctx, "drive.", 1000)
			r.must(err)
			return len(log)
		}
		before := entries()
		all = append(all, r.save("ann", f.ID, 0))
		if n := entries(); n != before {
			t.Errorf("%d entries of the audit log more: no member did this", n-before)
		}
		if q := r.figures("ann"); r.state(all[0]) != drive.Dead || r.state(all[1]) != drive.Kept || q.Used != 50 {
			t.Errorf("one more: the oldest is %q, the next %q, used %d", r.state(all[0]), r.state(all[1]), q.Used)
		}
		v := r.versions("ann", f.ID)
		if len(v) != 100 {
			t.Fatalf("%d are listed", len(v))
		}
		for i := range v {
			if want := all[len(all)-2-i]; v[i].Content != want {
				t.Fatalf("the %dth is %d, want %d", i, v[i].Content, want)
			}
		}
		// A restore neither makes nor ends one.
		r.must2(r.d.RestorePrevious(r.ctx, r.who("ann"), f.ID, all[1]))
		if v := r.versions("ann", f.ID); len(v) != 100 || v[0].Content != all[len(all)-1] {
			t.Errorf("after a restore: %d, the latest %d", len(v), v[0].Content)
		}
	})
	more := drive.DefaultLimits()
	more.Previous = 205 // as after an upgrade: a file has more than a page
	each(t, more, func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 1)
		n, _ := r.node(f.ID)
		all := []int64{n.Content}
		for range 204 {
			all = append(all, r.save("ann", f.ID, 1))
		}
		var got []int64
		after, pages := "", 0
		for {
			p, err := r.d.Previous(r.ctx, r.who("ann"), f.ID, after)
			r.must(err)
			for _, v := range p.Versions {
				got = append(got, v.Content)
			}
			if pages++; p.Next == "" {
				break
			}
			after = p.Next
		}
		if pages != 3 || len(got) != 204 {
			t.Fatalf("%d on %d pages", len(got), pages)
		}
		for i := range got {
			if got[i] != all[len(all)-2-i] {
				t.Fatalf("the %dth is %d, want %d", i, got[i], all[len(all)-2-i])
			}
		}
	})
}

// stopping is a store whose transaction is stopped after a number of writes.
type stopping struct {
	drive.Store
	after int
}

type stoppingTx struct {
	drive.Tx
	left *int
}

type stoppedHere struct{}

var errStoppedHere = errors.New("the core was stopped")

func (s *stopping) Change(ctx context.Context, owner, quota int64, fn func(tx drive.Tx) error) error {
	left := s.after
	return s.Store.Change(ctx, owner, quota, func(tx drive.Tx) (err error) {
		defer func() {
			if p := recover(); p != nil {
				if _, ours := p.(stoppedHere); !ours {
					panic(p)
				}
				err = errStoppedHere
			}
		}()
		return fn(stoppingTx{tx, &left})
	})
}

func (t stoppingTx) wrote() {
	if *t.left--; *t.left == 0 {
		panic(stoppedHere{})
	}
}

func (t stoppingTx) SetContent(c drive.Content) { t.Tx.SetContent(c); t.wrote() }
func (t stoppingTx) SetNode(n drive.Node) bool  { taken := t.Tx.SetNode(n); t.wrote(); return taken }

// TestARestoreThatIsStoppedChangesNothing: after each of its writes; and the
// control, which is let write them all.
func TestARestoreThatIsStoppedChangesNothing(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 1)
		n, _ := r.node(f.ID)
		old := n.Content
		now := r.save("ann", f.ID, 2)
		was, _ := r.node(f.ID)
		r.pass(time.Hour)
		for after := 1; after <= 4; after++ {
			d := drive.New(&stopping{r.drives(), after}, r.limits(), live)
			d.SetNow(func() time.Time { return time.Unix(r.now(), 0) })
			_, err := d.RestorePrevious(r.ctx, r.who("ann"), f.ID, old)
			if after == 4 {
				r.must(err)
				r.one(f.ID, old, 1)
				return
			}
			if !errors.Is(err, errStoppedHere) {
				t.Fatalf("stopped after write %d: %v", after, err)
			}
			r.one(f.ID, now, 2)
			if n, _ := r.node(f.ID); n != was || r.state(old) != drive.Kept {
				t.Errorf("stopped after write %d: %+v, the old one %q", after, n, r.state(old))
			}
		}
	})
}

// TestARestoreMeetsWhatElseEnds: the pass, a purge and a save, each just before
// the restore and just after it. The file has one whole content in the end, and
// none is lost that was not due.
func TestARestoreMeetsWhatElseEnds(t *testing.T) {
	const old, new, saved = 1, 2, 4 // sizes, which tell the contents apart
	type end struct {
		restored bool
		whole    int64
		used     int64
	}
	for name, c := range map[string]struct {
		act          func(r *rig, file int64)
		before, then end // the act first; the restore first
	}{
		"the pass": {func(r *rig, _ int64) { r.pass(r.limits().Held); r.must2(r.d.Tidy(r.ctx)) },
			end{false, new, new}, end{true, old, old}}, // the one replaced by the restore is due by then
		"a purge": {func(r *rig, f int64) { r.must(r.d.Purge(r.ctx, r.who("ann"), f, true)) },
			end{false, new, new}, end{true, old, old}},
		"a save": {func(r *rig, f int64) { r.save("ann", f, saved) },
			end{true, old, old + new + saved}, end{true, saved, old + new + saved}},
	} {
		for order, want := range map[string]end{"before": c.before, "after": c.then} {
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				f := r.put("ann", 0, "f", old)
				n, _ := r.node(f.ID)
				first := n.Content
				r.save("ann", f.ID, new)
				r.pass(time.Hour)
				if order == "before" {
					c.act(r, f.ID)
				}
				_, err := r.d.RestorePrevious(r.ctx, r.who("ann"), f.ID, first)
				if order == "after" {
					c.act(r, f.ID)
				}
				what := fmt.Sprintf("%s %s the restore", name, order)
				if want.restored != (err == nil) || !want.restored && !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("%s: %v", what, err)
				}
				at, _ := r.node(f.ID)
				if at.Size != want.whole || r.state(at.Content) != drive.Whole {
					t.Errorf("%s: the file has %d bytes, %q; want %d", what, at.Size, r.state(at.Content), want.whole)
				}
				if q := r.figures("ann"); q.Used != want.used {
					t.Errorf("%s: used %d, want %d", what, q.Used, want.used)
				}
			})
		}
	}
}
