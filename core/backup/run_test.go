package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var errDead = errors.New("the core is gone")

// world is a host: what is on the disk and what runs outlives the core, which
// can be killed at any call, before what the call does or after it.
type world struct {
	t         *testing.T
	now       time.Time
	calls     []string
	killAt, n int
	after     bool // the kill is after the call's effect
	dead      bool
	fail      map[string]error
	slow      time.Duration // what a kept copy takes

	runs    map[string]Run
	parts   map[string]Part // by run and stack
	applied map[string][]string
	byHand  map[string]bool // "stack/service": stopped by a person
	up      map[string]bool
	held    map[string]bool
	live    map[string]bool
	kept    map[string]string // by snapshot: the stack, and whether it was down
	rule    Rule
	told    []Told
	stored  []string // what was down when AutoPanel's store was copied
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, now: time.Unix(1_800_000_000, 0), killAt: -1, fail: map[string]error{}, runs: map[string]Run{}, parts: map[string]Part{}, up: map[string]bool{}, held: map[string]bool{},
		live: map[string]bool{}, kept: map[string]string{}, byHand: map[string]bool{"blog/cron": true},
		applied: map[string][]string{"blog": {"web", "db", "cron"}, "mail": {"stalwart"}, "shop": {"web"}, "empty": nil}}
	for s, us := range w.applied {
		for _, u := range us {
			w.up[s+"/"+u] = !w.byHand[s+"/"+u]
		}
	}
	return w
}

// do is one call: effect happens unless the core is dead, or dies before it.
func (w *world) do(ctx context.Context, name string, effect func() error) error {
	if w.dead {
		return errDead
	}
	w.calls = append(w.calls, name)
	w.n++
	if w.n-1 == w.killAt && !w.after {
		w.dead = true
		return errDead
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := w.fail[name]
	if err == nil && effect != nil {
		err = effect()
	}
	if w.n-1 == w.killAt {
		w.dead = true
		return errDead
	}
	return err
}

func (w *world) AddRun(ctx context.Context, r Run) error {
	return w.do(ctx, "AddRun", func() error { w.runs[r.ID] = r; return nil })
}
func (w *world) EndRun(ctx context.Context, r Run) error {
	return w.do(ctx, "EndRun", func() error { w.runs[r.ID] = r; return nil })
}
func (w *world) PutPart(ctx context.Context, p Part) error {
	return w.do(ctx, "PutPart "+p.Stack, func() error { w.parts[p.Run+" "+p.Stack] = p; return nil })
}
func (w *world) Open(ctx context.Context) (runs []Run, parts []Part, err error) {
	return runs, parts, w.do(ctx, "Open", func() error {
		for _, k := range slices.Sorted(maps.Keys(w.runs)) {
			if w.runs[k].Ended == 0 {
				runs = append(runs, w.runs[k])
			}
		}
		for _, k := range slices.Sorted(maps.Keys(w.parts)) {
			if p := w.parts[k]; p.Outcome == "" || len(p.Ran) > 0 && !p.Started {
				parts = append(parts, p)
			}
		}
		return nil
	})
}
func (w *world) Last(context.Context, int) ([]Told, error) { return w.told, nil }
func (w *world) Names(ctx context.Context) (out []string, err error) {
	return slices.Sorted(maps.Keys(w.applied)), w.do(ctx, "Names", nil)
}
func (w *world) Hold(ctx context.Context, name string) (func(), error) {
	err := w.do(ctx, "Hold "+name, func() error {
		if w.held[name] {
			return errors.New("held already")
		}
		w.held[name] = true
		return nil
	})
	return func() { w.held[name] = false }, err
}
func (w *world) Wanted(ctx context.Context, name string) (out []string, there bool, err error) {
	return out, there, w.do(ctx, "Wanted "+name, func() error {
		us, ok := w.applied[name]
		for _, u := range us {
			if !w.byHand[name+"/"+u] {
				out = append(out, u)
			}
		}
		there = ok
		return nil
	})
}
func (w *world) Stop(ctx context.Context, name string, us []string) error {
	return w.do(ctx, "Stop "+name, func() error {
		for _, u := range us {
			if !w.held[name] || !slices.Contains(w.parts[w.newest()+" "+name].Ran, u) {
				w.t.Errorf("%s/%s is stopped with the lock held %v, and no row tells of it", name, u, w.held[name])
			}
			w.up[name+"/"+u] = false
		}
		return nil
	})
}
func (w *world) Start(ctx context.Context, name string, us []string) error {
	return w.do(ctx, "Start "+name, func() error {
		for _, u := range us {
			w.up[name+"/"+u] = true
		}
		return nil
	})
}

// newest is the run that goes on.
func (w *world) newest() (id string) {
	for k := range w.runs {
		id = max(id, k)
	}
	return id
}
func (w *world) rowOf(stack string) (p Part) {
	for _, q := range w.parts {
		if q.Stack == stack && q.Run >= p.Run {
			p = q
		}
	}
	return p
}
func (w *world) down(name string) (out []string) {
	for _, u := range w.applied[name] {
		if w.up[name+"/"+u] {
			return nil
		}
		out = append(out, name+"/"+u)
	}
	return out
}
func (w *world) End(ctx context.Context) error { return w.do(ctx, "End", nil) }
func (w *world) Ready(ctx context.Context) error {
	return w.do(ctx, "Ready", func() error { clear(w.live); return nil })
}
func (w *world) Live(ctx context.Context, name, run string) error {
	return w.do(ctx, "Live "+name, func() error { w.live[name] = true; return nil })
}
func (w *world) DropLive(ctx context.Context, name string) error {
	return w.do(ctx, "DropLive "+name, func() error { delete(w.live, name); return nil })
}
func (w *world) LetGo(ctx context.Context, rule Rule) error {
	return w.do(ctx, "LetGo", func() error { w.rule = rule; return nil })
}
func (w *world) Prune(ctx context.Context) error { return w.do(ctx, "Prune", nil) }
func (w *world) Check(ctx context.Context, part, parts int) error {
	return w.do(ctx, fmt.Sprintf("Check %d of %d", part, parts), nil)
}
func (w *world) Keep(ctx context.Context, name string, _ Run) (c Copy, err error) {
	return c, w.do(ctx, "Keep "+name, func() error {
		if len(w.applied[name]) > 0 && len(w.down(name)) == 0 {
			w.t.Errorf("%s is copied while it runs", name)
		}
		if w.slow > 0 {
			<-ctx.Done()
			return ctx.Err()
		}
		c = Copy{Snapshot: fmt.Sprint("s", len(w.kept)), At: w.now.Unix(), Bytes: 7, Files: 2}
		w.kept[c.Snapshot] = name
		w.now = w.now.Add(8 * time.Second)
		return nil
	})
}
func (w *world) Snapshot(ctx context.Context) error {
	return w.do(ctx, "Snapshot", func() error { w.stored = w.down("mail"); return nil })
}
func (w *world) KeepHost(ctx context.Context, run string, parts []Part) (c Copy, err error) {
	return c, w.do(ctx, "KeepHost", func() error { c = Copy{Snapshot: "h", Bytes: 1, Files: int64(len(parts))}; return nil })
}

func (w *world) runner() *Runner {
	id := len(w.runs)
	return &Runner{Store: w, Stacks: w, Repository: w, Mail: "mail", Now: func() time.Time { return w.now }, NewID: func() string { id++; return fmt.Sprint("r", id) },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// asBefore: every service a person wants up is up, and no other.
func (w *world) asBefore(t *testing.T, when string) {
	t.Helper()
	for s, us := range w.applied {
		for _, u := range us {
			if k := s + "/" + u; w.up[k] == w.byHand[k] {
				t.Errorf("%s: %s is up %v; a person stopped it %v", when, k, w.up[k], w.byHand[k])
			}
		}
	}
}

func (w *world) outcomes() map[string]string {
	out := map[string]string{}
	for _, p := range w.parts {
		out[p.Stack] = p.Outcome
	}
	return out
}

func TestANightCopiesEverything(t *testing.T) {
	w := newWorld(t)
	got, err := w.runner().Run(context.Background(), "")
	if err != nil || got.Outcome != Whole || got.Why != "" || got.Ended == 0 || w.runs["r1"] != got {
		t.Fatalf("%+v, %v", got, err)
	}
	w.asBefore(t, "after it")
	if want := map[string]string{"blog": Whole, "empty": Whole, "shop": Whole, "mail": Whole, Host: Whole}; !reflect.DeepEqual(w.outcomes(), want) {
		t.Errorf("%v", w.outcomes())
	}
	if p := w.rowOf("blog"); !reflect.DeepEqual(p.Ran, []string{"web", "db"}) || !p.Started || p.Down != 8 || p.Snapshot == "" || p.Files != 2 {
		t.Errorf("a part: %+v", p)
	}
	if p := w.rowOf("empty"); len(p.Ran) != 0 || p.Down != 0 || p.Snapshot == "" {
		t.Errorf("a stack with nothing that runs: %+v", p)
	}
	if !reflect.DeepEqual(w.stored, []string{"mail/stalwart"}) || slices.Index(w.calls, "Stop mail") < slices.Index(w.calls, "Keep shop") {
		t.Errorf("the store is copied with mail stopped, which is the last stack: %q, %q", w.stored, w.calls)
	}
	if n := len(slices.DeleteFunc(slices.Clone(w.calls), func(s string) bool { return s != "Snapshot" })); n != 1 || len(w.live) != 0 {
		t.Errorf("the store is copied %d times, and %d live copies are left", n, len(w.live))
	}
}

// TestTheCoreKilledAtAnyStep: before or after whatever it was doing, the next
// start brings up what the run had stopped, and nothing a person had stopped;
// and killed once more in the middle of that, the one after does.
func TestTheCoreKilledAtAnyStep(t *testing.T) {
	steps := newWorld(t)
	if _, err := steps.runner().Run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	for _, after := range []bool{false, true} {
		for at := range len(steps.calls) {
			for again := -1; again < 12; again++ {
				w := newWorld(t)
				w.killAt, w.after = at, after
				_, _ = w.runner().Run(context.Background(), "")
				if !w.dead {
					t.Fatalf("it was not killed at %d", at)
				}
				when := fmt.Sprintf("killed at %d, %s (after it: %v), and again at %d", at, w.calls[at], after, again)
				w.dead, w.n, w.killAt = false, 0, again
				clear(w.held) // the locks were the process's
				_ = w.runner().Settle(context.Background())
				w.dead, w.killAt = false, -1
				clear(w.held)
				if err := w.runner().Settle(context.Background()); err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				w.asBefore(t, when)
				for _, r := range w.runs {
					if r.Ended == 0 || r.Outcome != Whole && r.Outcome != Interrupted {
						t.Errorf("%s: the run is %+v", when, r)
					}
				}
				for _, p := range w.parts {
					if p.Outcome == "" || p.Outcome == Whole && p.Snapshot == "" {
						t.Errorf("%s: a part is %+v", when, p)
					}
				}
				if t.Failed() {
					return
				}
				// And a night after it is as any.
				if r, err := w.runner().Run(context.Background(), ""); err != nil || r.Outcome != Whole || len(w.live) != 0 {
					t.Fatalf("%s, the next night: %+v, %v", when, r, err)
				}
			}
		}
	}
}

// TestWhatFailsIsToldAndNothingStaysDown: each call that can fail, failing.
func TestWhatFailsIsToldAndNothingStaysDown(t *testing.T) {
	no := errors.New("no")
	for call, want := range map[string]struct {
		outcome string
		parts   map[string]string
		down    string // a stack that stays down, for its start is what fails
	}{
		"Ready":         {Failed, nil, ""},
		"Names":         {Failed, nil, ""},
		"Live blog":     {Whole, map[string]string{"blog": Whole}, ""},
		"DropLive blog": {Whole, map[string]string{"blog": Whole}, ""},
		"Hold blog":     {Partial, map[string]string{"blog": Failed, "shop": Whole, Host: Whole}, ""},
		"Wanted blog":   {Partial, map[string]string{"blog": Failed, "shop": Whole, Host: Whole}, ""},
		"Stop blog":     {Partial, map[string]string{"blog": Failed, "shop": Whole, Host: Whole}, ""},
		"Keep blog":     {Partial, map[string]string{"blog": Failed, "shop": Whole, Host: Whole}, ""},
		"Keep mail":     {Partial, map[string]string{"mail": Failed, Host: Whole}, ""},
		"Start blog":    {Partial, map[string]string{"blog": Failed, "shop": Whole, Host: Whole}, "blog"},
		"Snapshot":      {Failed, map[string]string{"mail": Whole, Host: Failed}, ""},
		"KeepHost":      {Failed, map[string]string{"mail": Whole, Host: Failed}, ""},
		"PutPart blog":  {Partial, map[string]string{"shop": Whole, Host: Whole}, ""},
	} {
		w := newWorld(t)
		w.fail[call] = no
		got, err := w.runner().Run(context.Background(), "")
		if err != nil || got.Outcome != want.outcome || want.outcome != Whole && !strings.Contains(got.Why, "no") {
			t.Errorf("%s fails: %+v, %v; want %s", call, got, err, want.outcome)
		}
		for s, o := range want.parts {
			if w.outcomes()[s] != o {
				t.Errorf("%s fails: %s is %q, want %q (%s)", call, s, w.outcomes()[s], o, w.rowOf(s).Why)
			}
		}
		if want.down == "" {
			w.asBefore(t, call+" fails")
			continue
		}
		// It is down and its row says so, until a start of the core has it up.
		if len(w.down(want.down)) == 0 || w.rowOf(want.down).Started {
			t.Errorf("%s fails: %+v", call, w.rowOf(want.down))
		}
		if err := w.runner().Settle(context.Background()); err == nil || w.rowOf(want.down).Started {
			t.Errorf("%s fails at the next start too: %v, %+v", call, err, w.rowOf(want.down))
		}
		delete(w.fail, call)
		if err := w.runner().Settle(context.Background()); err != nil || !w.rowOf(want.down).Started {
			t.Errorf("it starts again: %v, %+v", err, w.rowOf(want.down))
		}
		w.asBefore(t, "after "+call+" failed")
	}
	w := newWorld(t)
	w.fail["AddRun"] = no
	if _, err := w.runner().Run(context.Background(), ""); err == nil || !slices.Equal(w.calls, []string{"Open", "AddRun"}) {
		t.Errorf("a run that cannot be written down goes on: %v, %q", err, w.calls)
	}
}

func TestACopyThatTakesTooLongIsGivenUp(t *testing.T) {
	w := newWorld(t)
	w.slow = time.Hour
	r := w.runner()
	r.StopLimit = 5 * time.Millisecond
	got, err := r.Run(context.Background(), "")
	if err != nil || got.Outcome != Partial || !strings.Contains(w.rowOf("blog").Why, "given up after 5ms") || w.outcomes()[Host] != Whole {
		t.Errorf("%+v, %v; %+v", got, err, w.rowOf("blog"))
	}
	w.asBefore(t, "after it")
}

// TestWhatPeopleDoMeanwhile: a stack removed during its live copy is no
// failure; and what somebody stopped between a crash and the next start is not
// started for them.
func TestWhatPeopleDoMeanwhile(t *testing.T) {
	w := newWorld(t)
	r := w.runner()
	r.Repository = removes{w}
	if got, err := r.Run(context.Background(), ""); err != nil || got.Outcome != Whole || w.rowOf("shop").Outcome != Gone {
		t.Errorf("a stack that went: %+v, %v, %+v", got, err, w.rowOf("shop"))
	}

	w = newWorld(t)
	w.parts["r1 blog"] = Part{Run: "r1", Stack: "blog", Ran: []string{"web", "db"}}
	w.parts["r1 left"] = Part{Run: "r1", Stack: "left", Ran: []string{"web"}} // removed since
	w.runs["r1"] = Run{ID: "r1", Began: 1}
	w.up["blog/web"], w.up["blog/db"], w.byHand["blog/db"] = false, false, true
	if err := w.runner().Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.asBefore(t, "settled")
	if w.up["left/web"] || !w.rowOf("left").Started || w.runs["r1"].Outcome != Interrupted {
		t.Errorf("%+v, %+v", w.rowOf("left"), w.runs["r1"])
	}
}

type removes struct{ *world }

func (r removes) Live(ctx context.Context, name, run string) error {
	if name == "shop" {
		delete(r.applied, "shop")
	}
	return r.world.Live(ctx, name, run)
}

// TestAStopOfTheCoreEndsARun: told to stop, it starts what it stopped, and the
// rows say that it was interrupted.
func TestAStopOfTheCoreEndsARun(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	r := w.runner()
	r.Repository = ends{w, cancel}
	got, err := r.Run(ctx, "")
	if err != nil || got.Outcome != Interrupted || w.rowOf("blog").Outcome != Interrupted || !w.rowOf("blog").Started || w.outcomes()["shop"] != "" {
		t.Errorf("%+v, %v, %+v, %v", got, err, w.rowOf("blog"), w.outcomes())
	}
	w.asBefore(t, "after it")
}

type ends struct {
	*world
	cancel func()
}

func (e ends) Keep(ctx context.Context, name string, run Run) (Copy, error) {
	e.cancel()
	return e.world.Keep(ctx, name, run)
}

// TestOneStackAlone: it is copied as any, with nothing else and no generation.
func TestOneStackAlone(t *testing.T) {
	w := newWorld(t)
	got, err := w.runner().Run(context.Background(), "blog")
	if err != nil || got.Outcome != Whole || got.Stack != "blog" || !reflect.DeepEqual(w.outcomes(), map[string]string{"blog": Whole}) || slices.Contains(w.calls, "KeepHost") {
		t.Errorf("%+v, %v, %v", got, err, w.outcomes())
	}
	w.asBefore(t, "after it")
	w.fail["Keep blog"] = errors.New("no")
	if got, err := w.runner().Run(context.Background(), "blog"); err != nil || got.Outcome != Failed {
		t.Errorf("one that fails: %+v, %v", got, err)
	}
	if got, err := w.runner().Run(context.Background(), "none"); err != nil || got.Outcome != Failed || got.Why != ErrNoStack.Error() {
		t.Errorf("one that is not there: %+v, %v", got, err)
	}
}
