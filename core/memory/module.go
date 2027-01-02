package memory

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// Finding is one thing the history shows that an administrator should see.
type Finding struct {
	ID     string
	Alert  bool
	Detail string // names, figures and times: no sentence
}

// Module answers for the history.
type Module struct {
	st     Store
	stacks func(ctx context.Context) (map[string]string, error) // the stacks there are, each name with its id
	sees   func(ctx context.Context) bool                       // whether the caller may read the stacks
	now    func() time.Time

	watched atomic.Pointer[time.Time] // since when this core makes the rounds; nil when it makes none
}

// NewModule is the history of st. All three are nil for the list of contracts.
func NewModule(st Store, stacks func(context.Context) (map[string]string, error), sees func(context.Context) bool) *Module {
	return &Module{st: st, stacks: stacks, sees: sees, now: time.Now}
}

// Watched says that this core makes the rounds from now on: from then on it is
// a finding when they, or the journal's reads, do not come.
func (m *Module) Watched() {
	now := m.now()
	m.watched.Store(&now)
}

// Name is the module's.
func (m *Module) Name() string { return "memory" }

// Errors are none of its own.
func (m *Module) Errors() []module.PublicError { return nil }

// Ask is sys.memory.history's param.
type Ask struct {
	Component string `json:"component,omitempty"` // as the answer names them; "" for all
	Days      int    `json:"days,omitempty"`      // 1 to 30; 0 is 1
}

// Limit is what a component may hold, as it was last seen.
type Limit struct {
	Component string `json:"component"`
	Ceiling   int64  `json:"ceiling"` // 0: none
	High      int64  `json:"high"`    // 0: none
}

// Answer is sys.memory.history's.
type Answer struct {
	Hours  []Reading `json:"hours"`
	Late   []Late    `json:"late"`
	Kills  []Kill    `json:"kills"`
	Ends   []Ended   `json:"ends"`
	Gaps   []Gap     `json:"gaps"`
	Limits []Limit   `json:"limits"`
}

// Verbs are the history's two: every hour of it, and a row a component.
func (m *Module) Verbs() []module.Verb {
	return []module.Verb{module.Handle(module.Contract{Verb: "sys.memory.history", Discloses: module.Plain, Since: 19, Param: "{component?, days?}",
		Result: "{hours: [{component, hour, peak, sampled, working, swap, killed, held}], late: [{component, since, until, killed, held}], kills: [{component, at}], ends: [{component, began, end, result}], gaps: [{since, until}], limits: [{component, ceiling, high}]}",
		Doc:    "What each part of AutoPanel held in memory, by the hour, and what was killed for it: the last day unless days says, 30 at most. A stack's service is stack/service, and is told to those who may read the stacks. sampled says that the true peak may be higher; with a peak of 0, that it ran and was not read in that hour. late is what was counted between two readings that are not of one hour, and gaps are the times for which the journal could not be read."}, m.history),
		module.Handle(module.Contract{Verb: "sys.memory.summary", Discloses: module.Plain, Since: 19,
			Result: "[{component, at, fresh, now, ceiling, high, peak, peak_at, sampled, swap, killed, killed_at, ended, ended_at, grew_from, grew_to, days: [bytes]}]",
			Doc:    "The last thirty days, by UTC and with today, of each part of AutoPanel that was read, and of each stack's service for those who may read the stacks, a row each: when it was last read, and whether that was in the last round; that hour's highest, the limits, the highest of these days and its hour, at least how many processes were killed for memory, how often the component itself ended for it, and the highest of each day, the oldest first and today last. sampled says that the true highest may be higher."}, m.summary)}
}

// shown are the components that are told, each with the name it is told by: of
// the stacks that are there now, and only when stacks says so.
func (m *Module) shown(ctx context.Context, stacks bool) (func(component string) (string, bool), error) {
	var now map[string]string
	if stacks {
		var err error
		if now, err = m.stacks(ctx); err != nil {
			return nil, err
		}
	}
	return func(component string) (string, bool) {
		stack, service, id, ok := Parts(component)
		if !ok {
			return component, true
		}
		is, there := now[stack]
		return stack + "/" + service, there && is == id
	}, nil
}

// told is rows with the names they are told by, and without those that are not.
func told[T any](rows []T, name func(*T) *string, shown func(string) (string, bool)) []T {
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		n := name(&r)
		if as, ok := shown(*n); ok {
			*n = as
			out = append(out, r)
		}
	}
	return out
}

// read is the history since then and the limits, by the names they are told by.
func (m *Module) read(ctx context.Context, since int64, stacks bool) (a Answer, err error) {
	shown, err := m.shown(ctx, stacks)
	if err != nil {
		return a, err
	}
	h, err := m.st.History(ctx, "", since)
	if err != nil {
		return a, err
	}
	bases, _, err := m.st.Bases(ctx)
	if err != nil {
		return a, err
	}
	for _, b := range bases {
		a.Limits = append(a.Limits, Limit{Component: b.Component, Ceiling: b.Ceiling, High: b.High})
	}
	slices.SortFunc(a.Limits, func(x, y Limit) int { return cmp.Compare(x.Component, y.Component) })
	a.Hours = told(h.Hours, func(r *Reading) *string { return &r.Component }, shown)
	a.Late = told(h.Late, func(r *Late) *string { return &r.Component }, shown)
	a.Kills = told(h.Kills, func(r *Kill) *string { return &r.Component }, shown)
	a.Ends = told(h.Ends, func(r *Ended) *string { return &r.Component }, shown)
	a.Limits = told(a.Limits, func(r *Limit) *string { return &r.Component }, shown)
	a.Gaps = append([]Gap{}, h.Gaps...)
	return a, nil
}

func (m *Module) history(ctx context.Context, p Ask) (Answer, error) {
	days := int64(min(max(p.Days, 1), int(Kept/day)))
	a, err := m.read(ctx, hourOf(m.now().Unix())-days*day, m.sees(ctx))
	if err != nil || p.Component == "" {
		return a, err
	}
	one := func(name string) (string, bool) { return name, name == p.Component }
	a.Hours = told(a.Hours, func(r *Reading) *string { return &r.Component }, one)
	a.Late = told(a.Late, func(r *Late) *string { return &r.Component }, one)
	a.Kills = told(a.Kills, func(r *Kill) *string { return &r.Component }, one)
	a.Ends = told(a.Ends, func(r *Ended) *string { return &r.Component }, one)
	a.Limits = told(a.Limits, func(r *Limit) *string { return &r.Component }, one)
	return a, nil
}

const clock = "2006-01-02 15:04"

func when(at int64) string { return time.Unix(at, 0).UTC().Format(clock) }

func mib(n int64) string { return fmt.Sprintf("%d MiB", n>>20) }

// Findings are the host checks the history makes. The day is the 24 whole hours
// before this one, and this one so far. A stack's are for those who may read
// the stacks, as in the history.
func (m *Module) Findings(ctx context.Context) ([]Finding, error) {
	now := m.now().Unix()
	a, err := m.read(ctx, now-9*day, m.sees(ctx))
	if err != nil {
		return nil, err
	}
	since := window(now)
	type of struct {
		hours []Reading
		late  []Late
		kills []int64
		ended int64 // the last end for memory in the day
		limit Limit
	}
	all := map[string]*of{}
	at := func(c string) *of {
		if all[c] == nil {
			all[c] = &of{}
		}
		return all[c]
	}
	for _, r := range a.Hours {
		at(r.Component).hours = append(at(r.Component).hours, r)
	}
	for _, l := range a.Late {
		at(l.Component).late = append(at(l.Component).late, l)
	}
	for _, k := range a.Kills {
		at(k.Component).kills = append(at(k.Component).kills, k.At)
	}
	for _, e := range a.Ends {
		if e.Result == ForMemory && e.End >= since {
			at(e.Component).ended = e.End
		}
	}
	for _, l := range a.Limits {
		at(l.Component).limit = l
	}

	said := map[string][]string{}
	say := func(id, format string, args ...any) { said[id] = append(said[id], fmt.Sprintf(format, args...)) }
	for _, c := range slices.Sorted(maps.Keys(all)) {
		v := all[c]
		least, edge := killed(v.hours, v.late, v.kills, now)
		last := int64(0)
		for _, k := range v.kills {
			last = max(last, k)
		}
		for _, r := range v.hours {
			if r.Killed > 0 && last < r.Hour {
				last = r.Hour
			}
		}
		switch {
		case least > 0 && last >= since:
			say("memory-killed", "%s ≥%d (%s UTC)", c, least, when(last))
		case least > 0:
			say("memory-killed", "%s ≥%d", c, least)
		}
		if v.ended > 0 { // another event: what was killed may be from before the day
			say("memory-killed", "%s × (%s UTC)", c, when(v.ended))
		}
		for _, l := range edge {
			say("memory-killed", "%s ?%d (%s – %s UTC)", c, l.Killed, when(l.Since), when(l.Until))
		}

		held, top, swap := 0, int64(0), int64(0)
		for _, r := range v.hours {
			if r.Hour >= since {
				held, top = held+r.Held, max(top, r.Peak)
			}
			if r.Hour >= hourOf(now)-hour { // in use: this hour's or the last one's
				swap = max(swap, r.Swap)
			}
		}
		for _, l := range v.late {
			if l.Since >= since {
				held += l.Held
			}
		}
		if held > 0 {
			say("memory-held", "%s ≥%d", c, held)
		}
		if swap > 0 {
			say("memory-swap", "%s %s", c, mib(max(swap, 1<<20)))
		}
		if line := cmp.Or(v.limit.High, v.limit.Ceiling); line > 0 && top >= line-line/10 {
			say("memory-near", "%s %s / %s", c, mib(top), mib(line))
		}
		if from, to, yes := growing(v.hours, now); yes {
			say("memory-growing", "%s %s → %s", c, mib(from), mib(to))
		}
	}
	for _, g := range a.Gaps {
		if g.Until >= since {
			say("memory-gap", "%s – %s UTC", when(g.Since), when(g.Until))
		}
	}
	blind, err := m.blind(ctx, now)
	if err != nil {
		return nil, err
	}
	said["memory-blind"] = blind
	var out []Finding
	for _, id := range []string{"memory-killed", "memory-blind", "memory-swap", "memory-held", "memory-near", "memory-growing", "memory-gap"} {
		if list := said[id]; len(list) > 0 {
			if n := len(list); n > 5 {
				list = append(list[:5:5], fmt.Sprintf("+%d", n-5))
			}
			out = append(out, Finding{ID: id, Alert: id == "memory-killed" || id == "memory-swap", Detail: strings.Join(list, ", ")})
		}
	}
	return out, nil
}

// blind is what is not being read: the units, or the journal, when the last
// time is more than two rounds ago. A core that began since is given as long.
func (m *Module) blind(ctx context.Context, now int64) (said []string, err error) {
	began := m.watched.Load()
	const late = 2*every + time.Minute
	// How long it has run is not read off the host's clock, which may be put.
	if began == nil || m.now().Sub(*began) <= late {
		return nil, nil
	}
	_, round, err := m.st.Bases(ctx)
	if err != nil {
		return nil, err
	}
	_, read, err := m.st.Cursor(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range []struct {
		what string
		at   int64
	}{{"units", round}, {"journal", read}} {
		ago := time.Duration(now-v.at) * time.Second
		if v.at > 0 && ago <= late && ago >= -late { // one from far ahead is from before the clock was put back
			continue
		}
		since := "–"
		if v.at > 0 {
			since = when(v.at) + " UTC"
		}
		said = append(said, v.what+" ("+since+")")
	}
	return said, nil
}
