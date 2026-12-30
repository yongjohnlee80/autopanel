package drive_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

const month = 30 * 24 * time.Hour

func (r *rig) tidies(want drive.Tidied) {
	r.t.Helper()
	if got, err := r.d.Tidy(r.ctx); err != nil || got != want {
		r.t.Fatalf("the pass ended %+v, %v; want %+v", got, err, want)
	}
}

// over is the rig's drive over another store, by the same clock.
func (r *rig) over(s drive.Store) *drive.Drive {
	d := drive.New(s, r.limits(), live)
	d.SetNow(func() time.Time { return time.Unix(r.now(), 0) })
	return d
}

// contentOf is the content a file has now.
func (r *rig) contentOf(file int64) int64 {
	r.t.Helper()
	n, ok := r.node(file)
	if !ok || n.Content == 0 {
		r.t.Fatalf("file %d has no content", file)
	}
	return n.Content
}

// TestTheTrashIsEmptiedAfterItsDays: a node goes 30 days after it was put
// there and not a second sooner, with what is under it, whatever its files
// were replaced by; its bytes are given back once, its contents are dead and
// keyless, and what was not in the trash stays.
func TestTheTrashIsEmptiedAfterItsDays(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		folder := r.mkdir("ann", 0, "old")
		in := r.put("ann", folder, "in", 100)
		deep := r.put("ann", r.mkdir("ann", folder, "deeper"), "deep", 20)
		stays := r.put("ann", 0, "stays", 7)
		later := r.put("ann", 0, "later", 3)
		inContent, deepContent := r.contentOf(in.ID), r.contentOf(deep.ID)
		r.must(r.d.Trash(r.ctx, ann, folder))
		r.pass(time.Hour)
		r.must(r.d.Trash(r.ctx, ann, later.ID))

		r.pass(month - time.Hour - time.Second)
		r.tidies(drive.Tidied{})
		r.holds("ann", 130, 0) // the control: it is all there, and counted
		r.pass(time.Second)
		r.tidies(drive.Tidied{Trashed: 1})
		r.holds("ann", 10, 0)
		for _, id := range []int64{inContent, deepContent} {
			if c, ok := r.content(id); !ok || c.State != drive.Dead || len(c.Key) != 0 || c.Owner != 0 || c.Died != r.now() {
				t.Errorf("a content of the trash: %+v, %v", c, ok)
			}
		}
		if _, ok := r.node(folder); ok {
			t.Error("the folder is still there")
		}
		if _, ok := r.node(stays.ID); !ok {
			t.Error("a file that was not in the trash went")
		}
		r.tidies(drive.Tidied{})
		r.pass(time.Hour)
		r.tidies(drive.Tidied{Trashed: 1})
		r.holds("ann", 7, 0)
	})
}

// TestAnOldContentIsKeptItsDays: a replaced file's old contents go one by
// one, each 30 days after it was replaced; the file and its content stay.
func TestAnOldContentIsKeptItsDays(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		f := r.put("ann", 0, "f", 100)
		first := r.contentOf(f.ID)
		replace := func(size int64) int64 {
			c := r.sent("ann", drive.Upload{File: f.ID, Size: size})
			r.must2(r.commit(c))
			return c.Content
		}
		second := replace(20)
		r.pass(time.Hour)
		third := replace(3)
		r.pass(month - time.Hour - time.Second)
		r.tidies(drive.Tidied{})
		r.holds("ann", 123, 0)
		r.pass(time.Second)
		r.tidies(drive.Tidied{Replaced: 1})
		r.holds("ann", 23, 0)
		if a, b, c := r.state(first), r.state(second), r.state(third); a != drive.Dead || b != drive.Kept || c != drive.Whole {
			t.Errorf("the three contents are %s, %s and %s", a, b, c)
		}
		r.pass(time.Hour)
		r.tidies(drive.Tidied{Replaced: 1})
		r.holds("ann", 3, 0)
		if n, ok := r.node(f.ID); !ok || n.Content != third {
			t.Errorf("the file: %+v, %v", n, ok)
		}
	})
}

// TestAPassTakesEveryPage: more than a page of each kind, and an upload whose
// time is over beside them.
func TestAPassTakesEveryPage(t *testing.T) {
	limits := drive.DefaultLimits()
	each(t, limits, func(t *testing.T, r *rig) {
		ann := r.who("ann")
		const n = 230
		for range n {
			id := r.mkdir("ann", 0, "d")
			r.must(r.d.Trash(r.ctx, ann, id))
		}
		r.pass(month)
		r.must2(r.begin("ann", drive.Upload{Name: "up", Size: 5}))
		r.pass(16 * time.Minute)
		r.tidies(drive.Tidied{Uploads: 1, Trashed: n})
		r.holds("ann", 0, 0)
	})
}

// tidyThen is a store where something happens between a list of what is past
// its days and the first change, and where one drive can't be held.
type tidyThen struct {
	drive.Store
	then  func()
	owned func() // the same, once the drive an old content is in was found
	fails int64
	// undone is a drive whose changes are made and not kept.
	undone int64
}

func (s *tidyThen) ContentOwner(ctx context.Context, id int64) (int64, error) {
	owner, err := s.Store.ContentOwner(ctx, id)
	if s.owned != nil {
		s.owned()
		s.owned = nil
	}
	return owner, err
}

func (s *tidyThen) after(ids []int64, err error) ([]int64, error) {
	if s.then != nil && len(ids) > 0 {
		s.then()
		s.then = nil
	}
	return ids, err
}

func (s *tidyThen) Trashed(ctx context.Context, before, after int64, limit int) ([]int64, error) {
	return s.after(s.Store.Trashed(ctx, before, after, limit))
}

func (s *tidyThen) Replaced(ctx context.Context, before, after int64, limit int) ([]int64, error) {
	return s.after(s.Store.Replaced(ctx, before, after, limit))
}

var errHeld = errors.New("the drive can't be held")

func (s *tidyThen) Change(ctx context.Context, owner, allowed int64, fn func(tx drive.Tx) error) error {
	if owner == s.fails {
		return errHeld
	}
	err := s.Store.Change(ctx, owner, allowed, func(tx drive.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		if owner == s.undone {
			return errHeld // decided, and then not kept
		}
		return nil
	})
	return err
}

// TestAPassReadsAgainWhatItEnds: what was restored, put in the trash anew, or
// purged after the list was made is left as it is.
func TestAPassReadsAgainWhatItEnds(t *testing.T) {
	for how, c := range map[string]struct {
		then func(r *rig, ann, id int64)
		want drive.Tidied
		used int64
	}{
		"nothing":  {func(*rig, int64, int64) {}, drive.Tidied{Trashed: 1}, 0}, // the control: its days were over
		"restored": {func(r *rig, ann, id int64) { r.must2(r.d.Restore(r.ctx, ann, id)) }, drive.Tidied{}, 10},
		"trashed anew": {func(r *rig, ann, id int64) {
			r.must2(r.d.Restore(r.ctx, ann, id))
			r.must(r.d.Trash(r.ctx, ann, id))
		}, drive.Tidied{}, 10},
		"purged": {func(r *rig, ann, id int64) { r.must(r.d.Purge(r.ctx, ann, id, false)) }, drive.Tidied{}, 0},
	} {
		t.Run(how, func(t *testing.T) {
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				ann, f := r.who("ann"), r.put("ann", 0, "f", 10)
				r.must(r.d.Trash(r.ctx, ann, f.ID))
				r.pass(month)
				d := r.over(&tidyThen{Store: r.drives(), then: func() { c.then(r, ann, f.ID) }})
				if got, err := d.Tidy(r.ctx); err != nil || got != c.want {
					t.Errorf("it ended %+v, %v; want %+v", got, err, c.want)
				}
				r.holds("ann", c.used, 0)
			})
		})
	}
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint("an old content purged, its drive found first: ", late), func(t *testing.T) {
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				ann, f := r.who("ann"), r.put("ann", 0, "f", 10)
				r.must2(r.commit(r.sent("ann", drive.Upload{File: f.ID, Size: 4})))
				r.pass(month)
				purge := func() { r.must(r.d.Purge(r.ctx, ann, 0, true)) }
				s := &tidyThen{Store: r.drives(), then: purge}
				if late {
					s.then, s.owned = nil, purge
				}
				if got, err := r.over(s).Tidy(r.ctx); err != nil || got != (drive.Tidied{}) {
					t.Errorf("it ended %+v, %v", got, err)
				}
				r.holds("ann", 4, 0)
			})
		})
	}
}

// TestADriveThatFailsKeepsBackNoOther: of each of the three kinds, the oldest
// is in a drive that can't be held, or whose change is not kept. The pass says
// so, counts only what was ended, ends the others', and the next one ends it.
func TestADriveThatFailsKeepsBackNoOther(t *testing.T) {
	who := []string{"ann", "bob", "cat"}
	for kind, c := range map[string]struct {
		make func(r *rig, name string)
		of   func(n int) drive.Tidied
		left drive.Quota // what each drive holds before
		then drive.Quota // and after
	}{
		"overdue uploads": {func(r *rig, name string) { r.must2(r.begin(name, drive.Upload{Name: "u", Size: 10})) },
			func(n int) drive.Tidied { return drive.Tidied{Uploads: n} }, drive.Quota{Reserved: 10}, drive.Quota{}},
		"the trash": {func(r *rig, name string) { r.must(r.d.Trash(r.ctx, r.who(name), r.put(name, 0, "f", 10).ID)) },
			func(n int) drive.Tidied { return drive.Tidied{Trashed: n} }, drive.Quota{Used: 10}, drive.Quota{}},
		"old contents": {func(r *rig, name string) {
			r.must2(r.commit(r.sent(name, drive.Upload{File: r.put(name, 0, "f", 10).ID, Size: 1})))
		}, func(n int) drive.Tidied { return drive.Tidied{Replaced: n} }, drive.Quota{Used: 11}, drive.Quota{Used: 1}},
	} {
		for how, broken := range map[string]func(s *tidyThen, ann int64){
			"not held": func(s *tidyThen, ann int64) { s.fails = ann },
			"not kept": func(s *tidyThen, ann int64) { s.undone = ann },
		} {
			t.Run(kind+", "+how, func(t *testing.T) {
				each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
					for _, name := range who {
						c.make(r, name)
					}
					r.pass(month)
					s := &tidyThen{Store: r.drives()}
					broken(s, r.who("ann"))
					if got, err := r.over(s).Tidy(r.ctx); !errors.Is(err, errHeld) || got != c.of(2) {
						t.Errorf("it ended %+v, %v; want %+v", got, err, c.of(2))
					}
					r.holds("ann", c.left.Used, c.left.Reserved)
					r.holds("bob", c.then.Used, c.then.Reserved)
					r.holds("cat", c.then.Used, c.then.Reserved)
					r.tidies(c.of(1))
					r.holds("ann", c.then.Used, c.then.Reserved)
				})
			})
		}
	}
}

// TestFiguresThatAreAstrayAreFound: none on drives in every state, and the
// one whose row was changed under it.
func TestFiguresThatAreAstrayAreFound(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		r.put("ann", 0, "f", 10)
		r.sent("bob", drive.Upload{Name: "g", Size: 5})
		r.must2(r.begin("cat", drive.Upload{Name: "h", Size: 5}))
		if names, err := r.d.Astray(r.ctx); err != nil || len(names) != 0 {
			t.Fatalf("astray: %v, %v", names, err)
		}
		r.must(r.drives().Change(r.ctx, r.who("bob"), 0, func(tx drive.Tx) error {
			q := tx.Quota()
			q.Reserved++
			tx.SetQuota(q)
			return nil
		}))
		if names, err := r.d.Astray(r.ctx); err != nil || !slices.Equal(names, []string{"bob"}) {
			t.Errorf("astray: %v, %v", names, err)
		}
	})
}

// TestAPageThatFailsWholeIsPassedOver: more overdue uploads than a page holds,
// all in a drive that can't be held, before the one of another drive.
func TestAPageThatFailsWholeIsPassedOver(t *testing.T) {
	limits := drive.DefaultLimits()
	limits.UploadsMember, limits.UploadsAll = 200, 400
	each(t, limits, func(t *testing.T, r *rig) {
		for range 120 {
			r.must2(r.begin("ann", drive.Upload{Name: "u", Size: 1}))
		}
		r.must2(r.begin("bob", drive.Upload{Name: "u", Size: 1}))
		r.pass(time.Hour)
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second) // one that begins again never ends
		defer cancel()
		got, err := r.over(&tidyThen{Store: r.drives(), fails: r.who("ann")}).Expire(ctx)
		if got != 1 || !errors.Is(err, errHeld) || ctx.Err() != nil {
			t.Errorf("it ended %d, %v", got, ctx.Err())
		}
		r.holds("bob", 0, 0)
		r.holds("ann", 0, 120)
	})
}

// TestWhatTheBucketIsOwed: every dead content and no other, by pages, and its
// grace over exactly when Gone lets its row go: an hour after it died, or
// after its sender's lease ended when that is later.
func TestWhatTheBucketIsOwed(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		r.put("ann", 0, "whole", 1)
		up := r.sent("ann", drive.Upload{Name: "aborted", Size: 2})
		r.must(r.d.Abort(r.ctx, up.Content, up.Attempt)) // its lease ends two minutes from now
		f := r.put("ann", 0, "purged", 3)
		purged := r.contentOf(f.ID)
		r.must(r.d.Trash(r.ctx, ann, f.ID))
		r.must(r.d.Purge(r.ctx, ann, f.ID, false))
		sending := r.sent("ann", drive.Upload{Name: "sending", Size: 4})
		owed := func() map[int64]bool {
			t.Helper()
			page, more, _, err := r.d.Owed(r.ctx, 0, 0)
			if err != nil || more {
				t.Fatalf("%v, more: %v", err, more)
			}
			out := map[int64]bool{}
			for _, c := range page {
				if got, ok := r.content(c.ID); !ok || got.Object != c.Object || got.Died != c.Died {
					t.Errorf("owed %+v, its row %+v", c, got)
				}
				out[c.ID] = c.Over
			}
			return out
		}
		want := func(what string, over map[int64]bool) {
			t.Helper()
			if got := owed(); !maps.Equal(got, over) {
				t.Errorf("%s: %v, want %v", what, got, over)
			}
			for id, is := range over {
				if is {
					continue
				}
				if err := r.d.Gone(r.ctx, id); !errors.Is(err, drive.ErrNotYet) {
					t.Errorf("%s: %d may go: %v", what, id, err)
				}
			}
		}
		want("just dead", map[int64]bool{up.Content: false, purged: false})
		r.pass(time.Minute)
		r.must(r.d.Renew(r.ctx, sending.Content, sending.Attempt))
		r.pass(58 * time.Minute)
		r.must2(r.d.Expire(r.ctx)) // the sender was silent: dead now, an hour to go
		want("a second and a minute short", map[int64]bool{up.Content: false, purged: false, sending.Content: false})
		r.pass(time.Minute)
		want("an hour after they died", map[int64]bool{up.Content: r.lapsed(up.Content), purged: r.lapsed(purged), sending.Content: false})
		r.pass(3 * time.Minute)
		want("and after the lease", map[int64]bool{up.Content: true, purged: true, sending.Content: false})
		r.must(r.d.Gone(r.ctx, purged))
		want("one gone", map[int64]bool{up.Content: true, sending.Content: false})
	})
}

// lapsed says from a content's row alone whether its hour is over.
func (r *rig) lapsed(id int64) bool {
	c, ok := r.content(id)
	return ok && max(c.Died, c.Lease)+3600 <= r.now()
}

// TestTheOwedComeByPages: each once, over more than two pages.
func TestTheOwedComeByPages(t *testing.T) {
	limits := drive.DefaultLimits()
	limits.UploadsMember, limits.UploadsAll = 300, 300
	each(t, limits, func(t *testing.T, r *rig) {
		for range 230 {
			r.must2(r.begin("ann", drive.Upload{Name: "u", Size: 1}))
		}
		r.pass(time.Hour)
		r.must2(r.d.Expire(r.ctx))
		// They died now, and the graces end while the pages are asked for: by the
		// first page's moment none is over, on any page.
		seen, after, pages, asOf := 0, int64(0), 0, int64(0)
		for more := true; more; pages++ {
			var page []drive.DeadContent
			var err error
			if page, more, asOf, err = r.d.Owed(r.ctx, after, asOf); err != nil {
				t.Fatal(err)
			}
			r.pass(2 * time.Hour)
			for _, c := range page {
				if c.ID <= after {
					t.Fatalf("%d after %d", c.ID, after)
				}
				if c.Over {
					t.Fatalf("page %d: %d is over, and was not when the first was asked for", pages, c.ID)
				}
				after = c.ID
				seen++
			}
		}
		if seen != 230 || pages != 3 {
			t.Errorf("%d in %d pages", seen, pages)
		}
		if page, _, _, err := r.d.Owed(r.ctx, 0, 0); err != nil || !page[0].Over {
			t.Errorf("asked anew: %+v, %v", page[0], err)
		}
		r.at(time.Hour) // as they died
		if page, _, _, err := r.d.Owed(r.ctx, 0, r.now()+int64((48*time.Hour).Seconds())); err != nil || page[0].Over {
			t.Errorf("a moment to come ended a grace: %+v, %v", page[0], err)
		}
	})
}

// TestWhichNamesAreNobodys: of a content in every state, an unfinished upload
// is somebody's only while it is being sent, and an object while the content
// has a row; asked with more names than one statement takes. A store that
// can't answer gives no names at all.
func TestWhichNamesAreNobodys(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		object := func(id int64) string { c, _ := r.content(id); return c.Object }
		f := r.put("ann", 0, "f", 1)
		kept := object(r.contentOf(f.ID))
		r.must2(r.commit(r.sent("ann", drive.Upload{File: f.ID, Size: 1})))
		whole := object(r.contentOf(f.ID))
		sending := object(r.sent("ann", drive.Upload{Name: "s", Size: 1}).Content)
		up := r.sent("ann", drive.Upload{Name: "d", Size: 1})
		dead := object(up.Content)
		r.must(r.d.Abort(r.ctx, up.Content, up.Attempt))
		var nobodys []string
		for i := range 450 {
			nobodys = append(nobodys, fmt.Sprint("nobody-", i))
		}
		all := slices.Concat(nobodys[:225], []string{kept, whole, sending, dead}, nobodys[225:])
		if got, err := r.d.Unknown(r.ctx, all); err != nil || !slices.Equal(got, nobodys) {
			t.Errorf("unknown: %d names, %v", len(got), err)
		}
		if got, err := r.d.Unsent(r.ctx, all); err != nil || !slices.Equal(got, slices.Concat(nobodys[:225], []string{kept, whole, dead}, nobodys[225:])) {
			t.Errorf("unsent: %d names, %v", len(got), err)
		}
		for _, ask := range []func(context.Context, []string) ([]string, error){r.d.Unknown, r.d.Unsent} {
			if got, err := ask(r.ctx, nil); err != nil || len(got) != 0 {
				t.Errorf("no names: %v, %v", got, err)
			}
			over, cancel := context.WithCancel(r.ctx)
			cancel()
			if got, err := ask(over, all); err == nil || got != nil {
				t.Errorf("a store that can't answer: %d names, %v", len(got), err)
			}
		}
	})
}
