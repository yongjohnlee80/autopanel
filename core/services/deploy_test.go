package services

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// runs is a container of the fake machine: the image its last start took from
// its unit, and that start.
type runs struct {
	digest string
	start  int
	looks  int
	gone   bool
	was    int // the start before
}

// How an image behaves, by its digest (machine.images); one with no entry
// comes up and has no health check.
const (
	exits     = "exits"      // systemd gives up on it
	missing   = "missing"    // it is not in the storage
	loops     = "loops"      // it ends and is started again, for ever
	sick      = "sick"       // its check says unhealthy
	pending   = "pending"    // its check never ran
	healsLate = "heals late" // its check says healthy from the tenth look on
)

var unitImage = regexp.MustCompile(`(?m)^Image=.*@(sha256:[0-9a-f]+)$`)

func (h *machine) Restart(_ context.Context, n string, u []string) error {
	if err := h.act("restart", n, u); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stop("Restart:before")
	for _, unit := range u {
		c := strings.TrimSuffix(unit, ".service")
		body := h.units[n][unitDir+c+".container"]
		m := unitImage.FindStringSubmatch(body)
		if m == nil {
			return fmt.Errorf("no image in the unit of %s", c)
		}
		h.starts++
		if h.run == nil {
			h.run = map[string]*runs{}
		}
		was := 0
		if old := h.run[c]; old != nil {
			was = old.start
		}
		h.run[c] = &runs{digest: m[1], start: h.starts, was: was}
		ref := strings.TrimPrefix(m[0], "Image=")
		h.run[c].gone = !h.held[n][ref] // nothing to run: the unit fails
	}
	h.stop("Restart:after")
	return nil
}

func (h *machine) Running(_ context.Context, name string, units []string) (map[string]Running, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]Running{}
	for _, u := range units {
		r := Running{Active: "active", Sub: "running", MemoryBytes: 1 << 20, Invocation: "first"}
		// A unit behind one it needs shows how its old start ended.
		if c := h.run[strings.TrimSuffix(u, ".service")]; c != nil && c.looks < h.turn {
			c.looks++
			r = Running{Active: "failed", Sub: "failed", Invocation: "first", Queued: true}
			if c.was != 0 {
				r.Invocation = fmt.Sprint(c.was)
			}
			out[u] = r
			continue
		}
		if c := h.run[strings.TrimSuffix(u, ".service")]; c != nil {
			c.looks++
			r.Invocation = fmt.Sprint(c.start)
			behaves := h.images[c.digest]
			if c.gone {
				behaves = missing
			}
			switch behaves {
			case exits, missing:
				r.Active, r.Restarts = "failed", 5
			case loops:
				r.Restarts = c.looks
				r.Invocation += fmt.Sprint(".", c.looks)
			}
		}
		out[u] = r
	}
	return out, nil
}

func (h *machine) Seen(ctx context.Context, name string, images map[string]string) (map[string]Seen, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unseen != nil {
		return nil, h.unseen
	}
	if h.slow != nil {
		if err := h.slow(ctx); err != nil {
			return nil, err
		}
	}
	out := map[string]Seen{}
	for c, ref := range images {
		r := h.run[c]
		if r == nil {
			r = &runs{digest: digestA}
		}
		s := Seen{Asked: strings.HasSuffix(ref, "@"+r.digest)}
		switch h.images[r.digest] {
		case sick:
			s.Check, s.Health = true, "unhealthy"
		case pending:
			s.Check, s.Health = true, "starting"
		case healsLate:
			s.Check, s.Health = true, "starting"
			if r.looks > 9 {
				s.Health = "healthy"
			}
		}
		out[c] = s
	}
	return out, nil
}

func (h *machine) Installed(_ context.Context, name string, paths []string) (map[string]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]string{}
	for _, p := range paths {
		if b, ok := h.units[name][p]; ok {
			out[p] = b
		}
	}
	return out, nil
}

func (h *machine) Keep(_ context.Context, name string, images []string, _ Creds) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing("Keep"); err != nil {
		return err
	}
	for _, ref := range images {
		if !h.held[name][ref] {
			return fmt.Errorf("%s: image not known", ref)
		}
	}
	if h.kept == nil {
		h.kept = map[string][]string{}
	}
	h.kept[name] = images
	return nil
}

// keepsWhatItRuns holds the images kept to those the record names.
func (f fixture) keepsWhatItRuns() {
	f.t.Helper()
	svc, _ := f.s.Get(context.Background(), "shop")
	var want []string
	for _, u := range svc.Applied.Units {
		if u.Kind == KindContainer {
			want = append(want, u.imageRef())
		}
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if !slices.Equal(f.h.kept["shop"], want) {
		f.t.Errorf("the images kept = %v; want %v", f.h.kept["shop"], want)
	}
}

// theirs changes the row of the stack's deploy, as the store does.
func (r *rows) theirs(method, stackID string, holds func(*Deploy) bool, fn func(*Service)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down[method] > 0 {
		r.down[method]--
		return errors.New("the store does not answer")
	}
	if d := r.replace[method]; d != nil {
		for name, s := range r.all {
			s.Deploying = d
			r.all[name] = s
		}
	}
	for name, s := range r.all {
		if s.ID != stackID || !holds(s.Deploying) {
			continue
		}
		if r.die == method+":before" {
			r.die = ""
			panic(died{method + ":before"})
		}
		fn(&s)
		r.all[name] = s
		return r.failing(method + ":lost")
	}
	return ErrNotThisDeploy
}

func (r *rows) AdmitDeploy(_ context.Context, stackID string, d Deploy) error {
	return r.theirs("AdmitDeploy", stackID, func(have *Deploy) bool { return have == nil }, func(s *Service) { s.Deploying = &d })
}

func (r *rows) PlanDeploy(_ context.Context, stackID string, d Deploy) error {
	return r.theirs("PlanDeploy", stackID, is(d.ID), func(s *Service) { s.Deploying = &d })
}

func (r *rows) FailDeploy(_ context.Context, stackID string, d Deploy) error {
	return r.theirs("FailDeploy", stackID, is(d.ID), func(s *Service) { s.Deploying = &d })
}

func (r *rows) EndDeploy(_ context.Context, stackID, id string, a Applied) error {
	return r.theirs("EndDeploy", stackID, is(id), func(s *Service) { s.Applied, s.Deploying = a, nil })
}

func is(id string) func(*Deploy) bool {
	return func(d *Deploy) bool { return d != nil && d.ID == id }
}

func (r *rows) Deploying(ctx context.Context) ([]Service, error) {
	all, _ := r.All(ctx)
	return slices.DeleteFunc(all, func(s Service) bool { return s.Deploying == nil }), nil
}

// moved is a fixture whose shop runs, and whose web tag points to another
// image that behaves so.
func moved(t *testing.T, behaves string) fixture {
	t.Helper()
	f := setup(t)
	f.add("shop")
	f.h.registry["example.com/web:1"] = digestB
	f.h.images = map[string]string{digestB: behaves}
	return f
}

func (f fixture) deploy(service string) DeployView {
	f.t.Helper()
	d, err := f.m.deploy(context.Background(), DeployAsk{Ref: Ref{Name: "shop", Service: service}})
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f fixture) ended(id string) DeployView {
	f.t.Helper()
	f.m.DeploysEnd()
	d, err := f.m.deployGet(context.Background(), DeployOf{Name: "shop", ID: id})
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// runsOn holds the unit on disk, the record and the container to one digest.
func (f fixture) runsOn(digest string) {
	f.t.Helper()
	svc, err := f.s.Get(context.Background(), "shop")
	if err != nil {
		f.t.Fatal(err)
	}
	u, _ := svc.Applied.unit("web")
	if u.Digest != digest {
		f.t.Errorf("the record's web is on %.14s; want %.14s", u.Digest, digest)
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if !strings.Contains(f.h.units["shop"][unitDir+"shop-web.container"], "@"+digest+"\n") {
		f.t.Errorf("web's unit does not name %.14s", digest)
	}
	if r := f.h.run["shop-web"]; r != nil && r.digest != digest {
		f.t.Errorf("web runs %.14s; want %.14s", r.digest, digest)
	}
}

// again is the core started anew on the same store and machine.
func (f fixture) again() fixture {
	m := NewModule(f.s, f.h)
	m.pace = f.m.pace
	f.t.Cleanup(m.DeploysEnd)
	f.m = m
	return f
}

func (f fixture) settle() {
	f.t.Helper()
	if err := f.m.SettleDeploys(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	f.m.DeploysEnd()
}

func TestADeployStaysOrIsTakenBack(t *testing.T) {
	for behaves, want := range map[string]struct {
		outcome, why, digest string
		restarts             int
	}{
		"":        {DeployStayed, "", digestB, 1},
		healsLate: {DeployStayed, "", digestB, 1},
		exits:     {DeployBack, "web failed", digestA, 2},
		loops:     {DeployBack, "not up after", digestA, 2},
		sick:      {DeployBack, "health check that says unhealthy", digestA, 2},
		pending:   {DeployBack, "health check that says starting", digestA, 2},
	} {
		t.Run("an image that "+behaves, func(t *testing.T) {
			f := moved(t, behaves)
			d := f.deploy("")
			if d.Outcome != DeployRunning || d.ID == "" {
				t.Fatalf("a deploy answered %+v", d)
			}
			got := f.ended(d.ID)
			if got.Outcome != want.outcome || !strings.Contains(got.Why, want.why) || want.why == "" && got.Why != "" {
				t.Errorf("it ended %q, %q; want %q, %q", got.Outcome, got.Why, want.outcome, want.why)
			}
			if w := []DeployedUnit{{Service: "web", Image: "example.com/web:1", Was: digestA, Now: digestB}}; !reflect.DeepEqual(got.Services, w) {
				t.Errorf("its services = %+v", got.Services)
			}
			f.runsOn(want.digest)
			if n := f.h.calls("restart shop shop-web.service"); len(n) != want.restarts {
				t.Errorf("web was restarted %d times; want %d", len(n), want.restarts)
			}
			f.keepsWhatItRuns()
		})
	}
}

func TestADeployThatMovesNothingChangesNothing(t *testing.T) {
	f := setup(t)
	f.add("shop")
	if d := f.ended(f.deploy("").ID); d.Outcome != DeployUnchanged || d.Why != "" {
		t.Errorf("ended %+v", d)
	}
	f.h.registry["example.com/web:1"] = digestB
	if d := f.ended(f.deploy("db").ID); d.Outcome != DeployUnchanged {
		t.Errorf("a deploy of db alone, when web moved, ended %+v", d)
	}
	f.h.offline = true
	if d := f.ended(f.deploy("web").ID); d.Outcome != DeployUnchanged || !strings.Contains(d.Why, "registry") {
		t.Errorf("a deploy with the registry away ended %+v", d)
	}
	f.h.offline, f.h.fail["Keep"] = false, errors.New("no room")
	if d := f.ended(f.deploy("web").ID); d.Outcome != DeployUnchanged || !strings.Contains(d.Why, "no room") {
		t.Errorf("a deploy that could not keep the image before ended %+v", d)
	}
	f.runsOn(digestA)
	if got := f.h.calls("restart"); len(got) != 0 {
		t.Errorf("restarted %v", got)
	}
}

// TestAPullThatFailsHalfWay: the first image's tag has moved by then, and the
// image it runs is still found for a boot.
func TestAPullThatFailsHalfWay(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.registry["example.com/db:1"] = digestB
	delete(f.h.registry, "example.com/web:1")
	if d := f.ended(f.deploy("").ID); d.Outcome != DeployUnchanged || !strings.Contains(d.Why, "pulling example.com/web:1") {
		t.Errorf("ended %+v", d)
	}
	f.runsOn(digestA)
	f.keepsWhatItRuns()
	if !f.h.held["shop"]["example.com/db@"+digestA] {
		t.Error("the image db runs is not found any more")
	}
}

func TestADeployOutlivesTheCallThatAskedForIt(t *testing.T) {
	f := moved(t, healsLate)
	ctx, cancel := context.WithCancel(context.Background())
	d, err := f.m.deploy(ctx, DeployAsk{Ref: Ref{Name: "shop"}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if got := f.ended(d.ID); got.Outcome != DeployStayed {
		t.Errorf("ended %+v", got)
	}
	f.runsOn(digestB)
}

func TestAStackUnderADeployRefusesOtherChanges(t *testing.T) {
	f := moved(t, pending)
	ctx := context.Background()
	d := f.deploy("")
	shop := Ref{Name: "shop"}
	for what, fn := range map[string]func() error{
		"deploy":  func() error { _, err := f.m.deploy(ctx, DeployAsk{Ref: shop}); return err },
		"start":   func() error { _, err := f.m.start(ctx, shop); return err },
		"stop":    func() error { _, err := f.m.stop(ctx, shop); return err },
		"restart": func() error { _, err := f.m.restart(ctx, shop); return err },
		"apply":   func() error { _, err := f.apply("shop"); return err },
		"remove":  func() error { _, err := f.m.remove(ctx, Remove{Name: "shop"}); return err },
		"resolve": func() error { _, err := f.m.resolve(ctx, ResolveAsk{Name: "shop"}); return err },
	} {
		if err := fn(); !errors.Is(err, ErrDeploying) || !strings.Contains(err.Error(), d.ID) {
			t.Errorf("%s of a stack under a deploy = %v; want ErrDeploying, naming it", what, err)
		}
	}
	if got := f.ended(d.ID); got.Outcome != DeployBack {
		t.Fatalf("ended %+v", got)
	}
	if _, err := f.m.restart(ctx, shop); err != nil {
		t.Errorf("a restart after the deploy ended = %v", err)
	}

	if err := f.s.SetPending(ctx, "shop", Pending{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.deploy(ctx, DeployAsk{Ref: shop}); !errors.Is(err, ErrNotApplied) {
		t.Errorf("a deploy of a stack whose apply did not finish = %v", err)
	}
	for _, wait := range []int{-1, 1, 29, 601} {
		if _, err := f.m.deploy(ctx, DeployAsk{Ref: shop, Wait: wait}); !errors.Is(err, ErrBadWait) {
			t.Errorf("a wait of %d = %v", wait, err)
		}
	}
	if _, err := f.m.deployGet(ctx, DeployOf{Name: "shop", ID: "another"}); !errors.Is(err, ErrNoDeploy) {
		t.Errorf("a deploy the stack never had = %v", err)
	}
}

// notBack is a stack whose deploy failed, and whose way back failed too.
func notBack(t *testing.T) (fixture, string) {
	t.Helper()
	f := moved(t, sick)
	f.h.images[digestA] = sick
	d := f.deploy("")
	if got := f.ended(d.ID); got.Outcome != DeployNotBack || !strings.Contains(got.Why, "and the way back") {
		t.Fatalf("ended %+v; want not put back", got)
	}
	svc, _ := f.s.Get(context.Background(), "shop")
	if u, _ := svc.Applied.unit("web"); u.Digest != digestA || svc.Deploying == nil {
		t.Fatalf("the record changed: %+v", svc)
	}
	return f, d.ID
}

func TestADeployThatWasNotPutBack(t *testing.T) {
	ctx := context.Background()
	t.Run("the next start puts it back", func(t *testing.T) {
		f, id := notBack(t)
		if _, err := f.m.deploy(ctx, DeployAsk{Ref: Ref{Name: "shop"}}); !errors.Is(err, ErrDeploying) {
			t.Errorf("another deploy = %v", err)
		}
		delete(f.h.images, digestA)
		f = f.again()
		f.settle()
		if got := f.ended(id); got.Outcome != DeployBack || !strings.Contains(got.Why, "unhealthy") {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestA)
	})
	t.Run("a person has it tried again", func(t *testing.T) {
		f, id := notBack(t)
		delete(f.h.images, digestA)
		if d, err := f.m.resolve(ctx, ResolveAsk{Name: "shop"}); err != nil || d.Outcome != DeployRunning {
			t.Fatalf("resolve = %+v, %v", d, err)
		}
		if got := f.ended(id); got.Outcome != DeployBack {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestA)
	})
	t.Run("a person keeps what is installed", func(t *testing.T) {
		f, id := notBack(t)
		if _, err := f.m.resolve(ctx, ResolveAsk{Name: "shop", Keep: true}); err != nil {
			t.Fatal(err)
		}
		if got := f.ended(id); got.Outcome != DeployKept {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestA)
	})
	t.Run("a unit that cannot be written back leaves the deploy's", func(t *testing.T) {
		f := moved(t, exits)
		f.h.failLater = map[string]int{"Install": 2} // the first writes the deploy's
		d := f.deploy("")
		if got := f.ended(d.ID); got.Outcome != DeployNotBack || !strings.Contains(got.Why, "the way back: writing the units") {
			t.Fatalf("ended %+v", got)
		}
		delete(f.h.images, digestB)
		if _, err := f.m.resolve(ctx, ResolveAsk{Name: "shop", Keep: true}); err != nil {
			t.Fatal(err)
		}
		if got := f.ended(d.ID); got.Outcome != DeployStayed || got.Why == "" {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestB)
	})
	t.Run("the stack can be removed", func(t *testing.T) {
		f, _ := notBack(t)
		if _, err := f.m.remove(ctx, Remove{Name: "shop"}); err != nil {
			t.Errorf("remove = %v", err)
		}
	})
}

// TestACoreThatStopsInADeploy plays a core that stops at each step, and holds
// the next start to a stack whose units, record and container agree.
func TestACoreThatStopsInADeploy(t *testing.T) {
	for at, want := range map[string]struct {
		behaves, outcome, digest string
	}{
		"PlanDeploy:before": {"", DeployUnchanged, digestA},
		"Install:before":    {"", DeployBack, digestA},
		// The image before still runs, and the unit names the new one.
		"Restart:before": {"", DeployBack, digestA},
		// The restart was asked: it is watched, and judged by what it comes to.
		"Restart:after":      {healsLate, DeployStayed, digestB},
		"Restart:after sick": {sick, DeployBack, digestA},
		"EndDeploy:before":   {"", DeployStayed, digestB},
	} {
		t.Run(at, func(t *testing.T) {
			f := moved(t, want.behaves)
			svc, _ := f.s.Get(context.Background(), "shop")
			d := Deploy{ID: "d1", Was: slices.Clone(svc.Applied.Units)}
			if err := f.s.AdmitDeploy(context.Background(), svc.ID, d); err != nil {
				t.Fatal(err)
			}
			step, _, _ := strings.Cut(at, " ")
			if strings.HasSuffix(step, "Deploy:before") {
				f.s.die = step
			} else {
				f.h.die = step
			}
			if got := stopped(func() { f.m.carry(context.Background(), svc, "", d) }); got != step {
				t.Fatalf("the core stopped at %q; want %q", got, step)
			}
			f = f.again()
			f.h.calls("")
			f.settle()
			if got := f.ended("d1"); got.Outcome != want.outcome {
				t.Errorf("ended %+v; want %s", got, want.outcome)
			}
			f.runsOn(want.digest)
			if want.outcome == DeployStayed || want.outcome == DeployUnchanged {
				if got := f.h.calls("restart"); len(got) != 0 {
					t.Errorf("the start restarted %v", got)
				}
			}
		})
	}
	t.Run("in the way back", func(t *testing.T) {
		f := moved(t, sick)
		svc, _ := f.s.Get(context.Background(), "shop")
		d := Deploy{ID: "d1", Was: slices.Clone(svc.Applied.Units)}
		if err := f.s.AdmitDeploy(context.Background(), svc.ID, d); err != nil {
			t.Fatal(err)
		}
		f.h.dieOn = map[string]int{"Restart:before": 2}
		if got := stopped(func() { f.m.carry(context.Background(), svc, "", d) }); got != "Restart:before" {
			t.Fatalf("the core stopped at %q", got)
		}
		f = f.again()
		f.settle()
		if got := f.ended("d1"); got.Outcome != DeployBack {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestA)
	})
}

// TestADeployEndsWithTheCoresLife: a core told to stop leaves the deploy on
// record, and does not take it back.
func TestADeployEndsWithTheCoresLife(t *testing.T) {
	f := moved(t, pending)
	life, stop := context.WithCancel(context.Background())
	f.m.SetLife(life)
	f.m.pace.wait = time.Minute
	d := f.deploy("")
	for i := 0; ; i++ {
		f.h.mu.Lock()
		up := f.h.run["shop-web"] != nil
		f.h.mu.Unlock()
		if up {
			break
		}
		if i > 2000 {
			t.Fatal("web was never restarted")
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	if got := f.ended(d.ID); got.Outcome != DeployRunning {
		t.Errorf("after the core's end it reads %+v; want running", got)
	}
	if got := f.h.calls("restart"); len(got) != 1 {
		t.Errorf("restarted %v", got)
	}
}

func TestADeployLeavesAStoppedServiceStopped(t *testing.T) {
	for behaves, digest := range map[string]string{"": digestB, exits: digestA} {
		f := moved(t, "")
		f.h.registry["example.com/db:1"] = digestB
		f.h.images[digestB] = behaves
		if _, err := f.m.stop(context.Background(), Ref{Name: "shop", Service: "web"}); err != nil {
			t.Fatal(err)
		}
		f.h.calls("")
		f.ended(f.deploy("").ID)
		f.runsOn(digest)
		if strings.Contains(f.h.units["shop"][unitDir+"shop-web.container"], "[Install]") {
			t.Error("the stopped service's unit starts at a boot")
		}
		for _, c := range f.h.calls("restart") {
			if strings.Contains(c, "shop-web") {
				t.Errorf("a stopped service was started: %s", c)
			}
		}
	}
}

func TestWhatCannotBeReadIsNotUp(t *testing.T) {
	f := moved(t, "")
	f.h.unseen = errors.New("podman does not answer")
	if got := f.ended(f.deploy("").ID); got.Outcome != DeployNotBack || !strings.Contains(got.Why, "podman does not answer") {
		t.Errorf("ended %+v", got)
	}
}

// TestALookCutOffByTheLimit: the reason is what the look before it saw.
func TestALookCutOffByTheLimit(t *testing.T) {
	f := moved(t, sick)
	f.h.slow = func(ctx context.Context) error {
		if f.h.run["shop-web"] != nil && f.h.run["shop-web"].looks > 5 && f.h.run["shop-web"].digest == digestB {
			<-ctx.Done()
			return fmt.Errorf("runuser: %w", ctx.Err())
		}
		return nil
	}
	if got := f.ended(f.deploy("").ID); got.Outcome != DeployBack || !strings.Contains(got.Why, "says unhealthy") {
		t.Errorf("ended %+v; want what was seen of web", got)
	}
}

func TestAStoreThatRefusesAWriteOfADeploy(t *testing.T) {
	t.Run("the plan's", func(t *testing.T) {
		f := moved(t, "")
		f.s.down = map[string]int{"PlanDeploy": 1, "EndDeploy": 3}
		if got := f.ended(f.deploy("").ID); got.Outcome != DeployUnchanged || !strings.Contains(got.Why, "plan") {
			t.Errorf("ended %+v", got)
		}
		f.runsOn(digestA)
		if got := f.h.calls("restart"); len(got) != 0 {
			t.Errorf("restarted %v", got)
		}
	})
	t.Run("the end's, for a while", func(t *testing.T) {
		f := moved(t, "")
		f.s.down = map[string]int{"EndDeploy": 4}
		if got := f.ended(f.deploy("").ID); got.Outcome != DeployStayed {
			t.Errorf("ended %+v", got)
		}
		if got := f.h.calls("restart"); len(got) != 1 {
			t.Errorf("restarted %v", got)
		}
	})
	t.Run("the end's, until the next start", func(t *testing.T) {
		f := moved(t, "")
		f.m.pace.end = 5 * time.Millisecond
		f.s.down = map[string]int{"EndDeploy": 1000}
		d := f.deploy("")
		if got := f.ended(d.ID); got.Outcome != DeployRunning {
			t.Errorf("it reads %+v; want running", got)
		}
		f.s.down = nil
		f.h.calls("")
		f = f.again()
		f.settle()
		if got := f.ended(d.ID); got.Outcome != DeployStayed {
			t.Errorf("ended %+v", got)
		}
		if got := f.h.calls("restart"); len(got) != 0 {
			t.Errorf("the start restarted %v", got)
		}
	})
	t.Run("the end's answer is lost", func(t *testing.T) {
		f := moved(t, "")
		f.s.fail = map[string]error{"EndDeploy:lost": errors.New("the connection ended")}
		if got := f.ended(f.deploy("").ID); got.Outcome != DeployStayed {
			t.Errorf("ended %+v", got)
		}
		f.keepsWhatItRuns()
	})
	t.Run("the admission's answer is lost", func(t *testing.T) {
		f := moved(t, "")
		f.s.fail = map[string]error{"AdmitDeploy:lost": errors.New("the connection ended")}
		if _, err := f.m.deploy(context.Background(), DeployAsk{Ref: Ref{Name: "shop"}}); err == nil {
			t.Fatal("a deploy whose admission failed was answered")
		}
		if got := f.ended(""); got.Outcome != DeployUnchanged {
			t.Errorf("it is left %+v", got)
		}
	})
	t.Run("why it was not put back", func(t *testing.T) {
		f := moved(t, sick)
		f.h.images[digestA] = sick
		f.s.down = map[string]int{"FailDeploy": 1}
		d := f.deploy("")
		if got := f.ended(d.ID); got.Outcome != DeployRunning {
			t.Errorf("it reads %+v; want running", got)
		}
		delete(f.h.images, digestA)
		f = f.again()
		f.settle()
		if got := f.ended(d.ID); got.Outcome != DeployBack {
			t.Errorf("ended %+v", got)
		}
	})
}

type audits struct{ entries []string }

func (a *audits) Audit(_ context.Context, actor, action, subject, detail string) error {
	a.entries = append(a.entries, strings.Join([]string{actor, action, subject, detail}, "|"))
	return nil
}

// TestADeployWhoseRecordAnotherTook changes nothing more, and says so.
func TestADeployWhoseRecordAnotherTook(t *testing.T) {
	for _, method := range []string{"PlanDeploy", "EndDeploy", "FailDeploy"} {
		t.Run(method, func(t *testing.T) {
			f := moved(t, "")
			if method == "FailDeploy" {
				f.h.images = map[string]string{digestA: sick, digestB: sick}
			}
			a := &audits{}
			f.m.SetAudit(a)
			svc, _ := f.s.Get(context.Background(), "shop")
			d := Deploy{ID: "d1", By: "ann", Was: slices.Clone(svc.Applied.Units)}
			if err := f.s.AdmitDeploy(context.Background(), svc.ID, d); err != nil {
				t.Fatal(err)
			}
			other := &Deploy{ID: "d2", Was: d.Was}
			f.s.replace = map[string]*Deploy{method: other}
			f.m.carry(context.Background(), svc, "", d)
			now, _ := f.s.Get(context.Background(), "shop")
			if now.Deploying == nil || now.Deploying.ID != "d2" {
				t.Errorf("the other deploy's record is %+v", now.Deploying)
			}
			if len(a.entries) != 1 || !strings.HasPrefix(a.entries[0], "ann|services.deploy.ended|stack shop|not on record") {
				t.Errorf("the audit log = %q", a.entries)
			}
			if got := f.h.calls("restart"); method == "PlanDeploy" && len(got) != 0 {
				t.Errorf("restarted %v", got)
			}
		})
	}
}

// TestADeployOfAStackMadeAgain: a deploy of a stack that was removed does not
// touch the one added under its name.
func TestADeployOfAStackMadeAgain(t *testing.T) {
	f := setup(t)
	f.add("shop")
	first, _ := f.s.Get(context.Background(), "shop")
	if _, err := f.m.remove(context.Background(), Remove{Name: "shop", Purge: true}); err != nil {
		t.Fatal(err)
	}
	f.add("shop")
	second, _ := f.s.Get(context.Background(), "shop")
	if first.ID == "" || first.ID == second.ID {
		t.Fatalf("the ids are %q and %q", first.ID, second.ID)
	}
	if err := f.s.AdmitDeploy(context.Background(), first.ID, Deploy{ID: "d1"}); !errors.Is(err, ErrNotThisDeploy) {
		t.Errorf("a deploy for the first was admitted on the second: %v", err)
	}
}

func TestADeploysEndIsAudited(t *testing.T) {
	f := moved(t, exits)
	a := &audits{}
	f.m.SetAudit(a)
	f.ended(f.deploy("").ID)
	if len(a.entries) != 1 || !strings.HasPrefix(a.entries[0], "autopanel|services.deploy.ended|stack shop|taken back, web aaaaaaaaaaaa to bbbbbbbbbbbb: web failed") {
		t.Errorf("the audit log = %q", a.entries)
	}
}

// TestAUnitThatWaitsForItsTurn: it shows "failed", in its old start, while the
// one it needs stops and starts. That is no end of the new one: not of a
// deploy, not of a way back, and not when the core started in between.
func TestAUnitThatWaitsForItsTurn(t *testing.T) {
	for behaves, want := range map[string]string{"": DeployStayed, sick: DeployBack} {
		f := moved(t, behaves)
		f.h.turn = 6
		if got := f.ended(f.deploy("").ID); got.Outcome != want {
			t.Errorf("an image that %q ended %+v; want %s", behaves, got, want)
		}
	}
	f := moved(t, "")
	f.h.turn = 6
	svc, _ := f.s.Get(context.Background(), "shop")
	d := Deploy{ID: "d1", Was: slices.Clone(svc.Applied.Units)}
	if err := f.s.AdmitDeploy(context.Background(), svc.ID, d); err != nil {
		t.Fatal(err)
	}
	f.h.die = "Restart:after"
	if got := stopped(func() { f.m.carry(context.Background(), svc, "", d) }); got != "Restart:after" {
		t.Fatalf("the core stopped at %q", got)
	}
	f = f.again()
	f.h.calls("")
	f.settle()
	if got := f.ended("d1"); got.Outcome != DeployStayed || len(f.h.calls("restart")) != 0 {
		t.Errorf("after the core's start it ended %+v; want stayed, with no restart", got)
	}
}

// TestTheStartTakesUpWhatIsStillThere: between the start's list and the lock, a
// person's resolve or a removal can have come first. Then it is theirs.
func TestTheStartTakesUpWhatIsStillThere(t *testing.T) {
	ctx := context.Background()
	for what, first := range map[string]func(f fixture) error{
		"a resolve": func(f fixture) error { _, err := f.m.resolve(ctx, ResolveAsk{Name: "shop"}); return err },
		"a removal": func(f fixture) error { _, err := f.m.remove(ctx, Remove{Name: "shop"}); return err },
	} {
		t.Run(what, func(t *testing.T) {
			f, _ := notBack(t)
			delete(f.h.images, digestA)
			listed, _ := f.s.Get(ctx, "shop")
			f = f.again()
			if err := first(f); err != nil {
				t.Fatal(err)
			}
			if d, ok := f.m.takeUp(ctx, listed); ok {
				t.Errorf("the start took up %+v as well", d)
			}
		})
	}
	// Taken up, it is under way: neither may come between.
	f, _ := notBack(t)
	listed, _ := f.s.Get(ctx, "shop")
	if _, ok := f.m.takeUp(ctx, listed); !ok {
		t.Fatal("the deploy was not taken up")
	}
	if _, err := f.m.remove(ctx, Remove{Name: "shop"}); !errors.Is(err, ErrDeploying) {
		t.Errorf("a removal under it = %v", err)
	}
	if _, err := f.m.resolve(ctx, ResolveAsk{Name: "shop"}); !errors.Is(err, ErrDeploying) {
		t.Errorf("a resolve under it = %v", err)
	}
}

// TestATakenBackDeployIsRememberedUntilOneStays.
func TestATakenBackDeployIsRememberedUntilOneStays(t *testing.T) {
	f := moved(t, exits)
	takenBack := func() bool {
		svc, _ := f.s.Get(context.Background(), "shop")
		return svc.Applied.Last.TakenBack
	}
	f.ended(f.deploy("").ID)
	if !takenBack() {
		t.Error("a deploy that was taken back is not remembered")
	}
	f.h.offline = true
	f.ended(f.deploy("").ID)
	if !takenBack() {
		t.Error("one that could not pull made it forgotten")
	}
	f.h.offline = false
	// An apply that changes no image leaves it; one that names another ends it.
	f.h.defs["shop"][".env"] = "TOKEN=other\n"
	if _, err := f.apply("shop"); err != nil || !takenBack() {
		t.Errorf("an apply of another variable: %v, remembered %v; want it remembered", err, takenBack())
	}
	f.h.registry["example.com/web:2"] = digestA
	f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:2", 1)
	if _, err := f.apply("shop"); err != nil || takenBack() {
		t.Errorf("an apply of another image: %v, remembered %v; want it forgotten", err, takenBack())
	}
	f.h.registry["example.com/web:2"] = digestB
	f.ended(f.deploy("").ID)
	if !takenBack() {
		t.Error("the next one that was taken back is not remembered")
	}
	delete(f.h.images, digestB)
	f.ended(f.deploy("").ID)
	if takenBack() {
		t.Error("one that stayed did not end it")
	}
}

// TestAnApplyKeepsWhatRuns: a second service of one repository and tag pulls the
// tag anew, and the first one's image is still found.
func TestAnApplyKeepsWhatRuns(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.keepsWhatItRuns()
	f.h.registry["example.com/web:1"] = digestB
	f.h.defs["shop"]["compose.yaml"] = site + "  web2:\n    image: example.com/web:1\n"
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	f.runsOn(digestA) // an apply moves no tag for a service that has its image
	for _, d := range []string{digestA, digestB} {
		if !f.h.held["shop"]["example.com/web@"+d] {
			t.Errorf("%.14s is not found any more", d)
		}
	}
	f.keepsWhatItRuns()
	// An image that can't be kept stops no apply.
	f.h.fail["Keep"] = errors.New("no room")
	f.h.defs["shop"][".env"] = "TOKEN=other\n"
	if _, err := f.apply("shop"); err != nil {
		t.Errorf("an apply that could not keep an image = %v", err)
	}
}

// holder is an owner of every stack, which holds them or does not.
type holder struct {
	Guard
	holds atomic.Bool
}

func (*holder) Owns(string) bool { return true }
func (h *holder) Held(context.Context, string) error {
	if h.holds.Load() {
		return ErrHeld
	}
	return nil
}

// TestAStackIsReservedBetweenDeploys: an owner never holds a stack a deploy
// has, and no deploy is admitted to one it holds, whichever comes first.
func TestAStackIsReservedBetweenDeploys(t *testing.T) {
	ctx := context.Background()
	f := moved(t, "")
	own := &holder{}
	f.m.SetGuard(own)
	svc, _ := f.s.Get(ctx, "shop")
	if err := f.s.AdmitDeploy(ctx, svc.ID, Deploy{ID: "d1", Was: slices.Clone(svc.Applied.Units)}); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Reserve(ctx, "shop", func() error { t.Error("held while a deploy has it"); return nil }); !errors.Is(err, ErrDeploying) {
		t.Errorf("during a deploy: %v", err)
	}
	f = moved(t, "")
	f.m.SetGuard(own)
	asked := make(chan error, 1)
	if err := f.m.Reserve(ctx, "shop", func() error {
		go func() { _, err := f.m.deploy(ctx, DeployAsk{Ref: Ref{Name: "shop"}}); asked <- err }()
		select {
		case err := <-asked:
			t.Errorf("a deploy was answered while the stack was being reserved: %v", err)
			asked <- err
		case <-time.After(20 * time.Millisecond):
		}
		own.holds.Store(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-asked; !errors.Is(err, ErrHeld) {
		t.Errorf("a deploy of a stack its owner holds: %v", err)
	}
	if now, _ := f.s.Get(ctx, "shop"); now.Deploying != nil {
		t.Errorf("it is on record: %+v", now.Deploying)
	}
	if err := f.m.Reserve(ctx, "nothing", func() error { t.Error("held, and there is none"); return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("a stack there is none of: %v", err)
	}
}
