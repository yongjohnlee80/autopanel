package services

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// comes is a host whose units are up as it says.
type comes struct {
	Host
	up func(look int, unit string) Running
	n  int
}

func (c *comes) Running(_ context.Context, _ string, units []string) (map[string]Running, error) {
	c.n++
	out := map[string]Running{}
	for _, u := range units {
		out[u] = c.up(c.n, u)
	}
	return out, nil
}

// TestAHaltIsNoStopOfAPersons: what a person stopped is not in it, and nothing
// of it is remembered.
func TestAHaltIsNoStopOfAPersons(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.add("shop")
	h := f.m.Halts()
	if got, err := h.Names(ctx); err != nil || !reflect.DeepEqual(got, []string{"shop"}) {
		t.Fatalf("%v, %v", got, err)
	}
	if got, there, err := h.Wanted(ctx, "shop"); err != nil || !there || !reflect.DeepEqual(got, []string{"db", "web"}) {
		t.Fatalf("%v, %v, %v", got, there, err)
	}
	if _, err := f.m.stop(ctx, Ref{Name: "shop", Service: "web"}); err != nil {
		t.Fatal(err)
	}
	before, _ := f.s.Get(ctx, "shop")
	f.h.calls("")
	got, _, err := h.Wanted(ctx, "shop")
	if err == nil {
		err = errors.Join(h.Stop(ctx, "shop", got), h.Start(ctx, "shop", got), h.Stop(ctx, "shop", nil), h.Start(ctx, "shop", nil), h.Await(ctx, "shop", nil))
	}
	if err != nil {
		t.Fatal(err)
	}
	if calls := f.h.calls(""); !reflect.DeepEqual(calls, []string{"stop shop shop-db.service", "start shop shop-db.service"}) {
		t.Errorf("%q", calls)
	}
	if after, _ := f.s.Get(ctx, "shop"); !reflect.DeepEqual(after, before) {
		t.Errorf("the row was changed:\n%+v\n%+v", after, before)
	}

	// One that is there no more, one being removed, one never applied.
	if got, there, err := h.Wanted(ctx, "gone"); got != nil || there || err != nil {
		t.Errorf("a stack that is not there: %v, %v, %v", got, there, err)
	}
	f.s.all["half"] = Service{Name: "half", State: Deploying}
	f.s.all["old"] = Service{Name: "old", State: Deployed, Legacy: true, Applied: before.Applied}
	_ = f.s.SetState(ctx, "shop", Removing)
	if got, err := h.Names(ctx); err != nil || len(got) != 0 {
		t.Errorf("%v, %v", got, err)
	}
	if _, there, err := h.Wanted(ctx, "shop"); there || err != nil {
		t.Errorf("a stack that is being removed: %v, %v", there, err)
	}
}

func TestAHaltWaitsForWhatGoesOn(t *testing.T) {
	ctx := context.Background()
	short := func() (context.Context, func()) { return context.WithTimeout(ctx, 20*time.Millisecond) }
	for name, c := range map[string]struct {
		begin func(f fixture) (end func())
		waits bool
	}{
		"an apply":                        {func(f fixture) func() { return f.m.lock("shop") }, true},
		"a deploy":                        {func(f fixture) func() { return deploying(f, "") }, true},
		"a deploy that waits for someone": {func(f fixture) func() { return deploying(f, "it could not be put back") }, false},
		"its owner's work": {func(f fixture) func() {
			own := &holder{}
			own.holds.Store(true)
			f.m.SetGuard(own)
			return func() { own.holds.Store(false) }
		}, true},
	} {
		f := setup(t)
		f.add("shop")
		end, h := c.begin(f), f.m.Halts()
		wait, cancel := short()
		release, err := h.Hold(wait, "shop")
		cancel()
		if c.waits != (err != nil) || err != nil && !errors.Is(err, errGoing) {
			t.Errorf("%s: %v", name, err)
		}
		if release != nil {
			release()
		}
		// It ends, and the one that waits has the stack.
		got := make(chan error, 1)
		go func() {
			release, err := h.Hold(ctx, "shop")
			if err == nil {
				release()
			}
			got <- err
		}()
		end()
		if err := <-got; err != nil {
			t.Errorf("%s, ended: %v", name, err)
		}
		// Nobody is kept out by one that gave up.
		f.m.lock("shop")()
	}
}

func deploying(f fixture, why string) func() {
	_ = f.s.set("shop", func(s *Service) { s.Deploying = &Deploy{ID: "d1", Why: why} })
	return func() { _ = f.s.set("shop", func(s *Service) { s.Deploying = nil }) }
}

func TestAHaltEndsWhenTheServicesAreUp(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	f.add("shop")
	up := Running{Active: "active"}
	for name, c := range map[string]struct {
		up    func(look int, unit string) Running
		looks int // 0: it never comes up
	}{
		"at once": {func(int, string) Running { return up }, 2},
		"one after the other": {func(n int, u string) Running {
			return map[bool]Running{true: up, false: {Active: "activating"}}[n > 2 || u == "shop-db.service"]
		}, 4},
		"up, and down at once": {func(n int, _ string) Running {
			return map[bool]Running{true: up, false: {Active: "failed"}}[n == 1 || n > 3]
		}, 5},
		"still to be started": {func(n int, _ string) Running { return Running{Active: "active", Queued: n < 3} }, 4},
		"never":               {func(int, string) Running { return Running{Active: "failed"} }, 0},
	} {
		host := &comes{Host: f.h, up: c.up}
		f.m.host = host
		wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		err := f.m.Halts().Await(wait, "shop", []string{"db", "web"})
		cancel()
		switch {
		case c.looks == 0 && (err == nil || !strings.Contains(err.Error(), "shop-web.service")):
			t.Errorf("%s: %v", name, err)
		case c.looks > 0 && (err != nil || host.n != c.looks):
			t.Errorf("%s: %v after %d looks, want %d", name, err, host.n, c.looks)
		}
	}
	f.m.host = f.h
	f.h.fail = map[string]error{"start": errors.New("no")}
	if err := f.m.Halts().Start(ctx, "shop", []string{"db"}); err == nil {
		t.Error("a start that fails is not said")
	}
}

// TestWhatIsUpIsToldByService, and one that is on its way is not.
func TestWhatIsUpIsToldByService(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	f.add("shop")
	f.m.host = &comes{Host: f.h, up: func(_ int, u string) Running {
		return map[bool]Running{true: {Active: "active"}, false: {Active: "active", Queued: true}}[u == "shop-db.service"]
	}}
	if got, err := f.m.Halts().Seen(ctx, "shop", []string{"db", "web"}); err != nil || !reflect.DeepEqual(got, map[string]string{"db": "active", "web": "activating"}) {
		t.Errorf("%v, %v", got, err)
	}
	if got, err := f.m.Halts().Seen(ctx, "shop", []string{"db"}); err != nil || !reflect.DeepEqual(got, map[string]string{"db": "active"}) {
		t.Errorf("one alone: %v, %v", got, err)
	}
	if _, err := f.m.Halts().Seen(ctx, "gone", []string{"db"}); err == nil {
		t.Error("a stack that is not there is seen")
	}
}

// TestAStackWithBrokenDataIsNotStartedByAnybody: no start, restart or apply, and
// no boot, also after somebody stopped one service of it, which writes the units
// anew. A stop is taken. Once it is settled, a boot starts what nobody stopped.
func TestAStackWithBrokenDataIsNotStartedByAnybody(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	f.add("shop")
	boots := func() (out []string) {
		for p, body := range f.h.units["shop"] {
			if strings.HasSuffix(p, ".container") && strings.Contains(body, "[Install]") {
				out = append(out, p[strings.LastIndexByte(p, '/')+1:])
			}
		}
		slices.Sort(out)
		return out
	}
	if got := boots(); len(got) != 2 {
		t.Fatalf("a boot starts %q", got)
	}
	svc, _ := f.s.Get(ctx, "shop")
	broken := true
	f.m.SetBroken(func(_ context.Context, id string) (bool, error) { return broken && id == svc.ID, nil })
	if err := f.m.Halts().Park(ctx, "shop"); err != nil || len(boots()) != 0 {
		t.Errorf("parked: %v, a boot starts %q", err, boots())
	}
	f.h.calls("")
	_, started := f.m.start(ctx, Ref{Name: "shop"})
	_, restarted := f.m.restart(ctx, Ref{Name: "shop"})
	_, applied := f.apply("shop")
	_, deployed := f.m.deploy(ctx, DeployAsk{Ref: Ref{Name: "shop"}})
	for what, err := range map[string]error{"a start": started, "a restart": restarted, "an apply": applied, "a deploy": deployed} {
		if !errors.Is(err, ErrBrokenData) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := f.m.stop(ctx, Ref{Name: "shop", Service: "web"}); err != nil || len(boots()) != 0 {
		t.Errorf("one service stopped: %v, a boot starts %q", err, boots())
	}
	broken = false
	if err := f.m.Halts().Unpark(ctx, "shop"); err != nil || !reflect.DeepEqual(boots(), []string{"shop-db.container"}) {
		t.Errorf("settled: %v, a boot starts %q", err, boots())
	}
	away := errors.New("the store is away")
	f.m.SetBroken(func(context.Context, string) (bool, error) { return false, away })
	if _, err := f.m.start(ctx, Ref{Name: "shop"}); !errors.Is(err, away) {
		t.Errorf("while it is not known: %v", err)
	}
}
