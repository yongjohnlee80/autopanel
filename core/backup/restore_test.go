package backup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// shelf is the disk of a world: which data lies where. "own" is the stack's own,
// "copy" the copy's.
type shelf struct {
	*world
	disk map[string]string // "staged|live|kept <path>": what is there
	rows map[string]Restore
	sick bool // the stack does not come up on the copy
}

func newShelf(t *testing.T) *shelf {
	w := newWorld(t)
	return &shelf{world: w, rows: map[string]Restore{}, disk: map[string]string{"live stack/db": "own", "live stack/files": "own", "live volumes/v": "own"}}
}

var wanted = Restore{ID: "x", Stack: "blog", Snapshot: "s", Paths: pathsOf([]string{"stack/files", "stack/db", "stack/new", "volumes/v"})}

func (s *shelf) PutRestore(ctx context.Context, r Restore) error {
	r.Paths = slices.Clone(r.Paths)
	return s.do(ctx, "PutRestore", func() error { s.rows[r.ID] = r; return nil })
}
func (s *shelf) Restores(context.Context, int) (out []Restore, err error) {
	for _, k := range slices.Sorted(maps.Keys(s.rows)) {
		out = append([]Restore{s.rows[k]}, out...)
	}
	return out, nil
}
func (s *shelf) OpenRestores(ctx context.Context) (out []Restore, err error) {
	return out, s.do(ctx, "OpenRestores", func() error {
		for _, r := range s.rows {
			if r.Ended == 0 {
				r.Paths = slices.Clone(r.Paths)
				out = append(out, r)
			}
		}
		return nil
	})
}
func (s *shelf) Fetch(ctx context.Context, r Restore) error {
	return s.do(ctx, "Fetch", func() error {
		for _, p := range r.Paths {
			s.disk["staged "+p.Path] = "copy"
		}
		return nil
	})
}
func (s *shelf) Look(ctx context.Context, _ Restore, p string) (w Where, err error) {
	return w, s.do(ctx, "Look "+p, func() error {
		w = Where{Staged: s.disk["staged "+p] != "", Live: s.disk["live "+p] != "", Kept: s.disk["kept "+p] != ""}
		return nil
	})
}
func (s *shelf) move(ctx context.Context, name, p, from, to string) error {
	return s.do(ctx, name+" "+p, func() error {
		if len(s.down("blog")) == 0 {
			s.t.Errorf("%s %s while the stack runs", name, p)
		}
		if s.disk[from+" "+p] == "" || to != "" && s.disk[to+" "+p] != "" {
			return fmt.Errorf("%s %s: from %q to %q", name, p, s.disk[from+" "+p], s.disk[to+" "+p])
		}
		if to != "" {
			s.disk[to+" "+p] = s.disk[from+" "+p]
		} else if s.disk[from+" "+p] == "own" {
			s.t.Errorf("%s: the stack's own data is taken away for good", p)
		}
		delete(s.disk, from+" "+p)
		return nil
	})
}
func (s *shelf) Keep(ctx context.Context, _ Restore, p string) error {
	return s.move(ctx, "Keep it", p, "live", "kept")
}
func (s *shelf) Place(ctx context.Context, _ Restore, p string) error {
	return s.move(ctx, "Place", p, "staged", "live")
}
func (s *shelf) Unplace(ctx context.Context, _ Restore, p string) error {
	return s.move(ctx, "Unplace", p, "live", "")
}
func (s *shelf) Return(ctx context.Context, _ Restore, p string) error {
	return s.move(ctx, "Return", p, "kept", "live")
}
func (s *shelf) Drop(ctx context.Context, r Restore) error {
	return s.do(ctx, "Drop", func() error {
		for _, p := range r.Paths {
			delete(s.disk, "staged "+p.Path)
		}
		return nil
	})
}

// stacks are the world's, whose blog may not come up on the copy.
type stacks struct{ *shelf }

func (s stacks) Stop(ctx context.Context, name string, us []string) error {
	return s.do(ctx, "Stop "+name, func() error {
		for _, u := range us {
			s.up[name+"/"+u] = false
		}
		return nil
	})
}
func (s stacks) Start(ctx context.Context, name string, us []string) error {
	return s.do(ctx, "Start "+name, func() error {
		for _, u := range us {
			s.up[name+"/"+u] = !s.sick || s.disk["live stack/db"] != "copy"
		}
		return nil
	})
}

func (s *shelf) restorer() *Restorer {
	return &Restorer{Store: s, Stacks: stacks{s}, Shelf: s, Now: s.runner().Now, Log: nothing()}
}

// on says what the stack has: all its own, all the copy's, or a mix.
func (s *shelf) on() string {
	own := map[string]string{"live stack/db": "own", "live stack/files": "own", "live volumes/v": "own"}
	now := map[string]string{"live stack/db": "copy", "live stack/files": "copy", "live stack/new": "copy", "live volumes/v": "copy", "kept stack/db": "own", "kept stack/files": "own", "kept volumes/v": "own"}
	switch {
	case reflect.DeepEqual(s.disk, own):
		return "own"
	case reflect.DeepEqual(s.disk, now):
		return "copy"
	}
	return fmt.Sprint("a mix: ", s.disk)
}

func TestAStackIsPutBack(t *testing.T) {
	s := newShelf(t)
	got, err := s.restorer().Run(context.Background(), wanted)
	if err != nil || got.Outcome != Done || !got.Kept || got.Why != "" || s.on() != "copy" || !reflect.DeepEqual(got.Ran, []string{"web", "db"}) {
		t.Fatalf("%+v, %v, on %s", got, err, s.on())
	}
	s.asBefore(t, "after it")
	if i, j := slices.Index(s.calls, "Fetch"), slices.Index(s.calls, "Stop blog"); i > j {
		t.Error("the stack is stopped before the copy is there")
	}

	// It does not come up: its own data, and up on it.
	s = newShelf(t)
	s.sick = true
	got, err = s.restorer().Run(context.Background(), wanted)
	if err != nil || got.Outcome != Back || got.Kept || !strings.Contains(got.Why, "not up again") || s.on() != "own" {
		t.Errorf("%+v, %v, on %s", got, err, s.on())
	}
	s.asBefore(t, "taken back")
}

// TestTheCoreKilledInARestore: before and after every call, and once more in the
// settling. The stack ends on its own data or on the copy, whole and up.
func TestTheCoreKilledInARestore(t *testing.T) {
	ctx := context.Background()
	for _, sick := range []bool{false, true} {
		steps := newShelf(t)
		steps.sick = sick
		if _, err := steps.restorer().Run(ctx, wanted); err != nil {
			t.Fatal(err)
		}
		for at := range len(steps.calls) {
			for _, after := range []bool{false, true} {
				for again := -1; again < 30; again++ {
					s := newShelf(t)
					s.sick, s.killAt, s.after = sick, at, after
					_, _ = s.restorer().Run(ctx, wanted)
					when := fmt.Sprintf("sick %v, killed at %d, %s (after it %v), and again at %d", sick, at, steps.calls[at], after, again)
					s.dead, s.n, s.killAt = false, 0, again
					clear(s.held)
					if again%3 == 0 { // the host was restarted, and started everything
						s.up["blog/web"], s.up["blog/db"] = true, true
					}
					_ = s.restorer().Settle(ctx)
					s.dead, s.killAt = false, -1
					clear(s.held)
					if err := s.restorer().Settle(ctx); err != nil {
						t.Fatalf("%s: %v", when, err)
					}
					if on := s.on(); on != "own" && on != "copy" {
						t.Fatalf("%s: %s", when, on)
					}
					s.asBefore(t, when)
					for _, r := range s.rows {
						if r.Ended == 0 || r.Outcome == Stuck || (r.Outcome == Done) != (s.on() == "copy") || r.Kept != (s.on() == "copy") {
							t.Fatalf("%s: %+v, on %s", when, r, s.on())
						}
					}
					if t.Failed() {
						return
					}
				}
			}
		}
	}
}

// TestWhatCannotBeToldApartIsLeft: nothing is taken away that may be the
// stack's own.
func TestWhatCannotBeToldApartIsLeft(t *testing.T) {
	ctx := context.Background()
	for what, c := range map[string]struct {
		row  Path
		disk map[string]string
	}{
		"both gone":                      {Path{Path: "p", Had: true, State: Aside}, map[string]string{}},
		"both there":                     {Path{Path: "p", Had: true, State: Aside}, map[string]string{"live p": "own", "kept p": "own"}},
		"a copy with nothing kept":       {Path{Path: "p", Had: true, State: Placed}, map[string]string{"live p": "own"}},
		"another's, the copy not placed": {Path{Path: "p", State: Placing}, map[string]string{"live p": "own", "staged p": "copy"}},
	} {
		s := newShelf(t)
		s.disk = maps.Clone(c.disk)
		s.rows["x"] = Restore{ID: "x", Stack: "blog", Ran: []string{"web", "db"}, Stopped: true, Paths: []Path{c.row}}
		delete(c.disk, "staged p") // the fetched copy is dropped
		if err := s.restorer().Settle(ctx); err == nil || s.rows["x"].Outcome != Stuck || !reflect.DeepEqual(s.disk, c.disk) {
			t.Errorf("%s: %v, %+v, %v", what, err, s.rows["x"], s.disk)
		}
	}
}

// TestWhatFailsInARestore leaves the stack as it was, and says what.
func TestWhatFailsInARestore(t *testing.T) {
	ctx := context.Background()
	no := errors.New("no")
	for call, want := range map[string]string{"Fetch": Failed, "Hold blog": Failed, "Wanted blog": Failed, "Look stack/new": Back, "Keep it stack/files": Back, "Place stack/new": Back, "Drop": Done} {
		s := newShelf(t)
		s.fail[call] = no
		got, err := s.restorer().Run(ctx, wanted)
		on := map[bool]string{true: "copy", false: "own"}[want == Done]
		if call == "Drop" {
			for k := range s.disk {
				if strings.HasPrefix(k, "staged") {
					delete(s.disk, k)
				}
			}
		}
		if call == "Look stack/new" && got.Outcome == Stuck { // it fails on the way back too
			continue
		}
		if err != nil || got.Outcome != want || s.on() != on && want != Failed {
			t.Errorf("%s fails: %+v, %v, on %s", call, got, err, s.on())
		}
		s.asBefore(t, call+" fails")
	}
	s := newShelf(t)
	r := wanted
	r.Stack = "none"
	if got, err := s.restorer().Run(ctx, r); err != nil || got.Outcome != Failed || got.Why != ErrNoStack.Error() {
		t.Errorf("a stack that went: %+v, %v", got, err)
	}
	s = newShelf(t)
	s.fail["PutRestore"] = no
	if _, err := s.restorer().Run(ctx, wanted); err == nil || s.on() != "own" {
		t.Errorf("one that cannot be written down: %v, on %s", err, s.on())
	}
}
