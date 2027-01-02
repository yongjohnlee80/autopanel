package memory

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// histStore is a store that holds one history.
type histStore struct {
	*fakeStore
	h     History
	asked int64
	err   error
}

func (s *histStore) History(_ context.Context, _ string, since int64) (History, error) {
	s.asked = since
	return s.h, s.err
}

func historyModule(h History, bases ...Base) (*Module, *histStore) {
	st := &histStore{fakeStore: newStore(), h: h}
	for _, b := range bases {
		st.bases[b.Component] = b
	}
	m := NewModule(st, func(context.Context) (map[string]string, error) { return map[string]string{"shop": "id2"}, nil }, func(context.Context) bool { return true })
	m.now = func() time.Time { return time.Unix(at(12, 30, 0), 0) }
	return m, st
}

// TestTheHistoryTellsStacksToWhoMayReadThem, and those that are there now: one
// that was made again under its name is another.
func TestTheHistoryTellsStacksToWhoMayReadThem(t *testing.T) {
	ctx := context.Background()
	web, was := Service("shop", "web", "id2"), Service("shop", "web", "id1")
	h := History{
		Hours: []Reading{{Component: "core", Hour: 1}, {Component: web, Hour: 1}, {Component: was, Hour: 1}},
		Late:  []Late{{Component: web}}, Kills: []Kill{{Component: web}, {Component: "core"}}, Ends: []Ended{{Component: web}}, Gaps: []Gap{{1, 2}}}
	m, st := historyModule(h, Base{Component: web, Ceiling: 5}, Base{Component: "core", Ceiling: 128, High: 100})
	a, err := m.history(ctx, Ask{})
	want := Answer{Hours: []Reading{{Component: "core", Hour: 1}, {Component: "shop/web", Hour: 1}}, Late: []Late{{Component: "shop/web"}},
		Kills: []Kill{{Component: "shop/web"}, {Component: "core"}}, Ends: []Ended{{Component: "shop/web"}}, Gaps: []Gap{{1, 2}},
		Limits: []Limit{{"core", 128, 100}, {"shop/web", 5, 0}}}
	if err != nil || !reflect.DeepEqual(a, want) {
		t.Errorf("got %+v, %v\nwant %+v", a, err, want)
	}
	if st.asked != at(12, 0, 0)-day {
		t.Errorf("asked since %d", st.asked)
	}
	if a, _ = m.history(ctx, Ask{Component: "shop/web", Days: 99}); len(a.Hours) != 1 || len(a.Kills) != 1 || len(a.Limits) != 1 || st.asked != at(12, 0, 0)-Kept {
		t.Errorf("one component, as far back as there is: %+v since %d", a, st.asked)
	}
	m.sees = func(context.Context) bool { return false }
	if a, err = m.history(ctx, Ask{}); err != nil || len(a.Hours) != 1 || len(a.Late)+len(a.Ends) != 0 || len(a.Kills) != 1 || len(a.Limits) != 1 {
		t.Errorf("who may not read the stacks is told %+v, %v", a, err)
	}
	if a, _ = m.history(ctx, Ask{Component: "shop/web"}); len(a.Hours)+len(a.Kills)+len(a.Limits) != 0 {
		t.Errorf("and by its name %+v", a)
	}

	m.sees = func(context.Context) bool { return true }
	st.basesErr = errors.New("no bases")
	if _, err := m.history(ctx, Ask{}); !errors.Is(err, st.basesErr) {
		t.Errorf("%v", err)
	}
	st.err = errors.New("no history")
	if _, err := m.history(ctx, Ask{}); !errors.Is(err, st.err) {
		t.Errorf("%v", err)
	}
	gone := errors.New("no stacks")
	m.stacks = func(context.Context) (map[string]string, error) { return nil, gone }
	if _, err := m.Findings(ctx); !errors.Is(err, gone) {
		t.Errorf("%v", err)
	}
	if v := m.Verbs(); m.Name() != "memory" || m.Errors() != nil || len(v) != 2 || v[0].Discloses != module.Plain || v[0].Mutates || v[1].Mutates {
		t.Errorf("the module: %d verbs", len(v))
	}
}

func TestWhatTheHistoryShowsIsSaid(t *testing.T) {
	h11, old := at(11, 0, 0), at(12, 0, 0)-day-hour
	hours := func(r ...Reading) History {
		for i := range r {
			r[i].Component = "core"
		}
		return History{Hours: r}
	}
	limits := Base{Component: "core", Ceiling: 128 * mb, High: 100 * mb}
	for name, tc := range map[string]struct {
		h    History
		base Base
		want string
	}{
		"nothing":                        {hours(Reading{Hour: h11, Peak: 50 * mb, Working: 9}), limits, ""},
		"killed, by systemd's word":      {History{Kills: []Kill{{Component: "core", At: at(11, 57, 0)}, {Component: "core", At: old}}}, limits, "! memory-killed core ≥1 (2027-01-09 11:57 UTC)"},
		"killed, counted alone":          {hours(Reading{Hour: h11, Killed: 2}), limits, "! memory-killed core ≥2 (2027-01-09 11:00 UTC)"},
		"killed, late in the day":        {History{Late: []Late{{Component: "core", Since: at(8, 55, 0), Until: at(11, 3, 0), Killed: 2, Held: 4}}}, limits, "! memory-killed core ≥2\n  memory-held core ≥4"},
		"killed, perhaps before the day": {History{Late: []Late{{Component: "core", Since: old, Until: at(1, 0, 0), Killed: 2, Held: 4}}}, limits, "! memory-killed core ?2 (2027-01-08 11:00 – 2027-01-09 01:00 UTC)"},
		"ended for memory, killed before": {History{Kills: []Kill{{Component: "core", At: at(12, 0, 0) - day - 1}}, Ends: []Ended{{Component: "core", End: at(12, 0, 0) - day + 1, Result: ForMemory}}}, limits,
			"! memory-killed core × (2027-01-08 12:00 UTC)"},
		"killed, and ended for it": {History{Kills: []Kill{{Component: "core", At: at(11, 57, 0)}}, Ends: []Ended{{Component: "core", End: at(11, 58, 0), Result: ForMemory}}}, limits,
			"! memory-killed core ≥1 (2027-01-09 11:57 UTC), core × (2027-01-09 11:58 UTC)"},
		"another end":                         {History{Ends: []Ended{{Component: "core", End: h11, Result: "exit-code"}}}, limits, ""},
		"held":                                {hours(Reading{Hour: h11, Held: 3}, Reading{Hour: old, Held: 9}), limits, "  memory-held core ≥3"},
		"swap in use":                         {hours(Reading{Hour: at(12, 0, 0), Swap: 5}), limits, "! memory-swap core 1 MiB"},
		"swap no more in use":                 {hours(Reading{Hour: at(10, 0, 0), Swap: 5 * mb}), limits, ""},
		"near where it is slowed":             {hours(Reading{Hour: h11, Peak: 90 * mb}), limits, "  memory-near core 90 MiB / 100 MiB"},
		"near its ceiling, where it has only": {hours(Reading{Hour: h11, Peak: 116 * mb}), Base{Component: "core", Ceiling: 128 * mb}, "  memory-near core 116 MiB / 128 MiB"},
		"not near":                            {hours(Reading{Hour: h11, Peak: 89 * mb}), limits, ""},
		"no ceiling":                          {hours(Reading{Hour: h11, Peak: 9000 * mb}), Base{Component: "core"}, ""},
		"a gap":                               {History{Gaps: []Gap{{at(1, 0, 0), at(2, 0, 0)}, {old - 9, old}}}, limits, "  memory-gap 2027-01-09 01:00 – 2027-01-09 02:00 UTC"},
	} {
		m, _ := historyModule(tc.h, tc.base)
		found, err := m.Findings(context.Background())
		var got []string
		for _, f := range found {
			mark := "  "
			if f.Alert {
				mark = "! "
			}
			got = append(got, mark+f.ID+" "+f.Detail)
		}
		if s := strings.Join(got, "\n"); err != nil || s != tc.want {
			t.Errorf("%s:\n got %q, %v\nwant %q", name, s, err, tc.want)
		}
	}

	var leak History
	for h := at(0, 0, 0) - 8*day; h < at(12, 0, 0); h += hour {
		leak.Hours = append(leak.Hours, Reading{Component: "core", Hour: h, Peak: 1, Working: 30*mb + (h-at(0, 0, 0)+8*day)/hour*mb})
	}
	m, _ := historyModule(leak)
	if f, err := m.Findings(context.Background()); err != nil || len(f) != 1 || f[0].ID != "memory-growing" || f[0].Alert || f[0].Detail != "core 149 MiB → 173 MiB" {
		t.Errorf("a leak: %+v, %v", f, err)
	}
	var many History
	for _, c := range "abcdefg" {
		many.Hours = append(many.Hours, Reading{Component: string(c), Hour: h11, Held: 1})
	}
	m, _ = historyModule(many)
	if f, _ := m.Findings(context.Background()); len(f) != 1 || !strings.HasSuffix(f[0].Detail, "e ≥1, +2") {
		t.Errorf("seven: %+v", f)
	}
}

// TestTheFindingsTellStacksToWhoMayReadThem, as the history does.
func TestTheFindingsTellStacksToWhoMayReadThem(t *testing.T) {
	m, _ := historyModule(History{Kills: []Kill{{Component: Service("shop", "web", "id2"), At: at(11, 0, 0)}, {Component: "core", At: at(11, 0, 0)}}})
	for may, want := range map[bool]string{true: "core ≥1 (2027-01-09 11:00 UTC), shop/web ≥1 (2027-01-09 11:00 UTC)", false: "core ≥1 (2027-01-09 11:00 UTC)"} {
		m.sees = func(context.Context) bool { return may }
		if f, err := m.Findings(context.Background()); err != nil || len(f) != 1 || f[0].Detail != want {
			t.Errorf("may read the stacks %v: %+v, %v", may, f, err)
		}
	}
}

// TestBlindnessIsSaid: a round or the journal that was not read for more than
// two rounds, and not in the first minutes of a core.
func TestBlindnessIsSaid(t *testing.T) {
	ctx, now := context.Background(), at(12, 30, 0)
	for name, tc := range map[string]struct {
		watched, round, read int64
		want                 string
	}{
		"this core makes no rounds":    {0, 0, 0, ""},
		"all is read":                  {at(3, 0, 0), at(12, 25, 0), at(12, 25, 0), ""},
		"two rounds ago":               {at(3, 0, 0), now - 660, now - 660, ""},
		"the journal is not read":      {at(3, 0, 0), at(12, 25, 0), at(11, 0, 0), "journal (2027-01-09 11:00 UTC)"},
		"it never was":                 {at(3, 0, 0), at(12, 25, 0), 0, "journal (–)"},
		"nothing is":                   {at(3, 0, 0), now - 661, 0, "units (2027-01-09 12:18 UTC), journal (–)"},
		"the core has just begun":      {at(12, 25, 0), at(3, 0, 0), 0, ""},
		"begun a while ago, and blind": {at(12, 0, 0), at(3, 0, 0), 0, "units (2027-01-09 03:00 UTC), journal (–)"},
		"the clock was put back since": {at(3, 0, 0), at(20, 0, 0), now + 660, "units (2027-01-09 20:00 UTC)"},
	} {
		m, st := historyModule(History{})
		st.last, st.read = tc.round, tc.read
		if m.now = func() time.Time { return time.Unix(tc.watched, 0) }; tc.watched != 0 {
			m.Watched()
		}
		m.now = func() time.Time { return time.Unix(now, 0) }
		f, err := m.Findings(ctx)
		got := ""
		if len(f) > 0 {
			got = f[0].Detail
		}
		if err != nil || got != tc.want || len(f) > 0 && (f[0].ID != "memory-blind" || f[0].Alert) {
			t.Errorf("%s: %+v, %v; want %q", name, f, err, tc.want)
		}
	}
	m, st := historyModule(History{})
	m.Watched()
	began := m.now()
	m.now = func() time.Time { return began.Add(time.Hour) }
	st.cursorErr = errors.New("the store is away")
	if _, err := m.Findings(ctx); !errors.Is(err, st.cursorErr) {
		t.Errorf("%v", err)
	}
}
