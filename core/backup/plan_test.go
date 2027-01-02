package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAPlanSaysTheNextNight(t *testing.T) {
	zone := time.FixedZone("", 2*3600)
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04:05", s, zone); return v }
	p := DefaultPlan()
	for from, want := range map[string]string{"2027-01-31 03:29:59": "2027-01-31 03:30:00", "2027-01-31 03:30:00": "2027-02-01 03:30:00", "2027-01-31 12:00:00": "2027-02-01 03:30:00"} {
		if got, any := p.next(at(from)); !any || !got.Equal(at(want)) {
			t.Errorf("after %s: %s, %v; want %s", from, got, any, want)
		}
	}
	p.At = ""
	if _, any := p.next(at("2027-01-31 03:00:00")); any {
		t.Error("a plan of no nights has one")
	}
	for what, spoil := range map[string]func(*Plan){"an hour": func(p *Plan) { p.At = "3:30" }, "no hour": func(p *Plan) { p.At = "25:00" }, "no time": func(p *Plan) { p.Stop = 0 },
		"no copy kept": func(p *Plan) { p.Rule.Daily = 0 }, "less than none": func(p *Plan) { p.Rule.Weekly = -1 }} {
		p := DefaultPlan()
		spoil(&p)
		if err := p.Check(); !errors.Is(err, ErrBadPlan) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// TestTheNightsRunByThemselves: once a night, not for a night that was slept
// through, and not where nothing is set.
func TestTheNightsRunByThemselves(t *testing.T) {
	w, s := newWorld(t), &settled{plan: DefaultPlan()}
	s.care = Care{Since: 1, Pruned: 1 << 40, Checked: 1 << 40}
	m := NewModule(s, func(context.Context) (*Tools, error) { return tools(w, s), nil }, unlocked, nil, nothing())
	m.look = time.Microsecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.life = ctx
	// The clock is a list of looks: the nights end with the last.
	from := time.Date(2027, 3, 1, 3, 29, 0, 0, time.UTC)
	var looks []time.Duration
	m.clock = func() time.Time {
		m.going.Wait() // a run is as quick as no time
		if len(looks) == 0 {
			cancel()
			return from
		}
		from = from.Add(looks[0])
		looks = looks[1:]
		return from
	}
	nights := func(l ...time.Duration) int {
		ctx, cancel = context.WithCancel(context.Background())
		m.life, looks = ctx, append([]time.Duration{0}, l...)
		from = time.Date(2027, 3, 1, 3, 29, 0, 0, time.UTC)
		clear(w.runs)
		m.nights(ctx)
		m.going.Wait()
		return len(w.runs)
	}
	const day = 24 * time.Hour
	if n := nights(30 * time.Second); n != 0 {
		t.Errorf("before the hour: %d runs", n)
	}
	if n := nights(time.Minute, time.Minute, time.Hour, day-time.Hour-time.Minute, time.Minute); n != 2 {
		t.Errorf("two nights: %d runs", n)
	}
	if n := nights(2 * time.Hour); n != 0 {
		t.Errorf("a night that was slept through: %d runs", n)
	}
	if n := nights(2*time.Minute, -time.Hour, 30*time.Minute, 31*time.Minute); n != 1 {
		t.Errorf("a clock that was set back: %d runs", n)
	}
	s.able = ErrNoPlace
	if n := nights(2 * time.Minute); n != 0 {
		t.Errorf("with no place set: %d runs", n)
	}
	s.able, s.plan.At = nil, ""
	if n := nights(2 * time.Minute); n != 0 {
		t.Errorf("a plan of no nights: %d runs", n)
	}
}

// TestTheRepositoryIsLookedAfter: old copies go after each run of everything;
// their room is given back, and what is there read, once a week.
func TestTheRepositoryIsLookedAfter(t *testing.T) {
	ctx := context.Background()
	w, s := newWorld(t), &settled{plan: DefaultPlan()}
	m := NewModule(s, nil, unlocked, nil, nothing())
	care := func() []string { w.calls = nil; m.care(ctx, w.runner()); return w.calls }
	part := int(w.now.Unix()/(7*24*3600)%parts) + 1
	if got := care(); !reflect.DeepEqual(got, []string{"LetGo", checkOf(part)}) || w.rule != s.plan.Rule || s.care.Well != w.now.Unix() || s.care.Since != w.now.Unix() {
		t.Errorf("the first time: %q, %+v, %+v", got, w.rule, s.care)
	}
	w.now = w.now.Add(24 * time.Hour)
	if got := care(); !reflect.DeepEqual(got, []string{"LetGo"}) {
		t.Errorf("a day later: %q", got)
	}
	w.now = w.now.Add(6 * 24 * time.Hour)
	well := s.care.Well
	w.fail[checkOf(part%parts+1)] = errors.New("unreadable")
	if got := care(); !reflect.DeepEqual(got, []string{"LetGo", "Prune", checkOf(part%parts + 1)}) || s.care.Well != well || s.care.Why != "unreadable" || s.care.Pruned != w.now.Unix() {
		t.Errorf("a week later: %q, %+v", got, s.care)
	}
	// The next night, and not the next week, and well again.
	w.now = w.now.Add(24 * time.Hour)
	clear(w.fail)
	if got := care(); len(got) != 2 || !strings.HasPrefix(got[1], "Check") || s.care.Why != "" || s.care.Well != w.now.Unix() {
		t.Errorf("the night after a look that failed: %q, %+v", got, s.care)
	}
	// It ended some hours into the night, and comes again on the seventh.
	w.now = w.now.Add(7*24*time.Hour - 5*time.Hour)
	if got := care(); !strings.HasPrefix(got[len(got)-1], "Check") {
		t.Errorf("a week later: %q", got)
	}
	w.fail["LetGo"] = errors.New("no")
	w.now = w.now.Add(8 * 24 * time.Hour)
	if got := care(); !strings.HasPrefix(got[len(got)-1], "Check") || s.care.Checked != w.now.Unix() {
		t.Errorf("old copies that cannot be let go keep the look from being made: %q, %+v", got, s.care)
	}
}

// TestWhatTheChecksSay of the backups, each alone.
func TestWhatTheChecksSay(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	day := int64(24 * 3600)
	t0 := now.Unix()
	good := func() (*world, *settled) {
		w := newWorld(t)
		w.told = []Told{{Run: Run{ID: "r9", Ended: t0 - day, Outcome: Whole}}}
		return w, &settled{plan: DefaultPlan(), key: Recovery{Last: "x", Made: t0 - 90*day, Confirmed: t0 - 90*day}, care: Care{Since: t0 - 90*day, Well: t0 - 3*day, Checked: t0 - 3*day}}
	}
	for what, c := range map[string]struct {
		spoil func(w *world, s *settled, m *Module)
		want  []Finding
	}{
		"all is well":  {func(*world, *settled, *Module) {}, nil},
		"no place":     {func(_ *world, s *settled, _ *Module) { s.able = ErrNoPlace }, []Finding{{"backup-off", false, ""}}},
		"a folder":     {func(_ *world, s *settled, _ *Module) { s.here = "/mnt/b" }, []Finding{{"backup-here", false, "/mnt/b"}}},
		"no one's key": {func(_ *world, s *settled, _ *Module) { s.key.Confirmed = 0 }, []Finding{{"backup-recovery", true, ""}}},
		"a part failed": {func(w *world, _ *settled, _ *Module) {
			w.told = append([]Told{{Run: Run{Ended: t0 - 60, Outcome: Partial, Why: "shop: secret words"}, Parts: []Part{{Stack: Host, Outcome: Failed}, {Stack: "blog", Outcome: Whole}, {Stack: "shop", Outcome: Failed}}}}, w.told...)
		}, []Finding{{"backup-failed", true, "2027-01-15 07:59 UTC: AutoPanel, shop"}}},
		"one stack alone failed": {func(w *world, _ *settled, _ *Module) {
			w.told = append([]Told{{Run: Run{Stack: "shop", Ended: t0 - 60, Outcome: Failed}}}, w.told...)
		}, nil},
		"two nights missed":         {func(w *world, _ *settled, _ *Module) { w.told[0].Ended = t0 - 2*day - 1 }, []Finding{{"backup-late", true, "2027-01-13 07:59 UTC"}}},
		"never one":                 {func(w *world, _ *settled, _ *Module) { w.told = nil }, []Finding{{"backup-late", true, "–"}}},
		"just set":                  {func(w *world, s *settled, _ *Module) { w.told, s.since, s.care = nil, t0-day, Care{} }, nil},
		"a new key is no whole run": {func(w *world, s *settled, _ *Module) { w.told, s.key.Made = nil, t0 }, []Finding{{"backup-late", true, "–"}}},
		"the vault locked":          {func(_ *world, s *settled, _ *Module) { s.able = ErrLocked }, nil},
		"unreadable":                {func(_ *world, s *settled, _ *Module) { s.care.Why = "secret words" }, []Finding{{"backup-unread", true, "2027-01-12 08:00 UTC"}}},
		"not read for long":         {func(_ *world, s *settled, _ *Module) { s.care.Well = t0 - 16*day }, []Finding{{"backup-unread", true, "2026-12-30 08:00 UTC"}}},
		"a restore is stuck": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1, Ended: 2, Outcome: Stuck}}}
		}, []Finding{{"backup-restore", true, "blog"}}},
		"one that is down on its own data": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1, Ended: 2, Outcome: Back, Down: "not up", Was: []string{"web", "db"}}}}
			w.up["blog/db"] = false
		}, []Finding{{"backup-down", true, "blog (db)"}}},
		"a later one ended well": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1, Ended: 2, Outcome: Stuck}, "2": {ID: "2", Stack: "blog", StackID: "id-blog", Began: 3, Ended: 4, Outcome: Done}}}
		}, nil},
		"a later one failed": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1, Ended: 2, Outcome: Stuck}, "2": {ID: "2", Stack: "blog", StackID: "id-blog", Began: 3, Ended: 4, Outcome: Failed}}}
		}, []Finding{{"backup-restore", true, "blog"}}},
		"another try goes on": {func(w *world, s *settled, m *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1, Ended: 2, Outcome: Stuck}, "2": {ID: "2", Stack: "blog", StackID: "id-blog", Began: 3}}}
			m.tellRestore(&Restore{ID: "2"})
		}, []Finding{{"backup-restore", true, "blog"}}},
		"a stuck stack that was removed": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "gone", StackID: "id-gone", Began: 1, Ended: 2, Outcome: Stuck}}}
		}, nil},
		"and made again under its name": {func(w *world, s *settled, _ *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "the one before", Began: 1, Ended: 2, Outcome: Stuck}}}
		}, nil},
		"one that goes on": {func(w *world, s *settled, m *Module) {
			s.shelf = &shelf{world: w, rows: map[string]Restore{"1": {ID: "1", Stack: "blog", StackID: "id-blog", Began: 1}}}
			m.tellRestore(&Restore{ID: "1"})
		}, nil},
		"a volume is gone": {func(w *world, _ *settled, _ *Module) {
			night := func(ended int64, without string) Told {
				return Told{Run: Run{Ended: ended, Outcome: Whole}, Parts: []Part{{Stack: "shop", Outcome: Whole, Copy: Copy{Without: without}}}}
			}
			w.told = []Told{night(t0-60, "shop-db shop-new"), night(t0-day, "shop-db shop-new"), night(t0-2*day, "shop-new")}
		}, []Finding{{"backup-lacks", true, "shop-db"}}},
		"a service is down": {func(w *world, _ *settled, _ *Module) {
			w.parts["r9 blog"] = Part{Run: "r9", Stack: "blog", Ran: []string{"web", "db"}, Was: []string{"web", "db"}, Outcome: Whole}
			w.up["blog/web"] = false
		}, []Finding{{"backup-down", true, "blog (web)"}}},
		"somebody started it since": {func(w *world, _ *settled, _ *Module) {
			w.parts["r9 blog"] = Part{Run: "r9", Stack: "blog", Ran: []string{"web"}, Was: []string{"web"}, Outcome: Whole}
		}, nil},
		"somebody stopped it for good": {func(w *world, _ *settled, _ *Module) {
			w.parts["r9 blog"] = Part{Run: "r9", Stack: "blog", Ran: []string{"cron"}, Was: []string{"cron"}, Outcome: Whole}
		}, nil},
		"it is down for the run that goes on": {func(w *world, _ *settled, m *Module) {
			w.parts["r9 blog"] = Part{Run: "r9", Stack: "blog", Ran: []string{"web"}}
			m.tell(&Run{ID: "r9"})
		}, nil},
		"to somebody who sees no stacks": {func(w *world, _ *settled, m *Module) {
			m.sees = func(context.Context) bool { return false }
			w.parts["r9 blog"] = Part{Run: "r9", Stack: "blog", Ran: []string{"web"}, Was: []string{"web"}, Outcome: Failed}
			w.up["blog/web"] = false
			w.told = append([]Told{{Run: Run{Ended: t0 - 60, Outcome: Partial}, Parts: []Part{{Stack: "shop", Outcome: Failed}}}}, w.told...)
		}, []Finding{{"backup-down", true, "–"}, {"backup-failed", true, "2027-01-15 07:59 UTC"}}},
	} {
		w, s := good()
		m := NewModule(s, func(context.Context) (*Tools, error) { return tools(w, s), nil }, unlocked, nil, nothing())
		m.clock = func() time.Time { return now }
		c.spoil(w, s, m)
		if got, err := m.Findings(context.Background()); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, %v\nwant %+v", what, got, err, c.want)
		}
	}
}

// TestThePlanIsSetInPart, and a bad one changes nothing.
func TestThePlanIsSetInPart(t *testing.T) {
	m, _, s, end := served(t)
	defer end()
	want := Plan{At: "04:15", Stop: 30, Rule: Rule{Daily: 3, Weekly: 1, Monthly: 0}}
	if got, err := call[Plan](t, m, "backup.set", map[string]any{"at": "04:15", "keep": map[string]any{"daily": 3, "weekly": 1, "monthly": 0}}); err != nil || got != want || s.plan != want {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := call[Plan](t, m, "backup.set", map[string]any{"stop": 0}); !errors.Is(err, ErrBadPlan) || s.plan != want {
		t.Errorf("%v, %+v", err, s.plan)
	}
}

func nothing() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func checkOf(part int) string { return fmt.Sprintf("Check %d of %d", part, parts) }
