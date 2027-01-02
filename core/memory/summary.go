package memory

import (
	"cmp"
	"context"
	"slices"
)

// Days is how many days a summary tells of.
const Days = int(Kept / day)

// Summary is one component's month, in one row: what a panel draws. All of a
// month's hours, of every stack, are some megabytes.
type Summary struct {
	Component string `json:"component"`
	Running   bool   `json:"running"` // it was read in the last round
	Now       int64  `json:"now"`     // the highest of the last hour it was read in
	Ceiling   int64  `json:"ceiling"` // 0: none
	High      int64  `json:"high"`    // where it is slowed; 0: nowhere
	Peak      int64  `json:"peak"`    // the month's highest
	PeakAt    int64  `json:"peak_at"` // the hour it was in
	Sampled   bool   `json:"sampled"` // the true highest may be higher: an hour of it was sampled
	Swap      int64  `json:"swap"`    // the most of it in use in the last hour it was read in
	Killed    int    `json:"killed"`  // at least so many processes in the month
	KilledAt  int64  `json:"killed_at"`
	GrewFrom  int64  `json:"grew_from"` // it grows from day to day: from this
	GrewTo    int64  `json:"grew_to"`   // to this; both 0 when it does not
	// Days are the highest of each of the last thirty days, by UTC, the oldest
	// first and today last; 0 for a day it was not read in.
	Days []int64 `json:"days"`
}

// own is the order AutoPanel's own parts are told in; the stacks' services
// come after them, by name.
var own = []string{"core", "gate", "site", "drive", "mail"}

func rank(component string) int {
	if i := slices.Index(own, component); i >= 0 {
		return i
	}
	return len(own)
}

// summary is sys.memory.summary: a component that no round read is not in it.
func (m *Module) summary(ctx context.Context, _ struct{}) ([]Summary, error) {
	now := m.now().Unix()
	today := now - now%day
	first := today - int64(Days-1)*day
	a, err := m.read(ctx, min(first, now-9*day), m.sees(ctx))
	if err != nil {
		return nil, err
	}
	bases, last, err := m.st.Bases(ctx)
	if err != nil {
		return nil, err
	}
	shown, err := m.shown(ctx, true)
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, b := range bases {
		if name, ok := shown(b.Component); ok && last > 0 && b.At >= last {
			running[name] = true
		}
	}
	limits := map[string]Limit{}
	for _, l := range a.Limits {
		limits[l.Component] = l
	}
	hours := map[string][]Reading{}
	for _, r := range a.Hours { // oldest first
		hours[r.Component] = append(hours[r.Component], r)
	}
	out := make([]Summary, 0, len(hours))
	for c, rows := range hours {
		s := Summary{Component: c, Running: running[c], Ceiling: limits[c].Ceiling, High: limits[c].High, Days: make([]int64, Days)}
		counted, said := 0, 0
		for _, r := range rows {
			if i := (r.Hour - first) / day; r.Hour >= first && i < int64(Days) {
				s.Days[i] = max(s.Days[i], r.Peak)
			}
			if r.Peak > s.Peak {
				s.Peak, s.PeakAt = r.Peak, r.Hour
			}
			if r.Peak > 0 {
				s.Now, s.Swap = r.Peak, r.Swap
			}
			s.Sampled = s.Sampled || r.Sampled
			counted += r.Killed
			if r.Killed > 0 {
				s.KilledAt = max(s.KilledAt, r.Hour)
			}
		}
		for _, l := range a.Late {
			if l.Component == c && l.Killed > 0 {
				counted, s.KilledAt = counted+l.Killed, max(s.KilledAt, l.Until)
			}
		}
		for _, k := range a.Kills {
			if k.Component == c {
				said, s.KilledAt = said+1, max(s.KilledAt, k.At)
			}
		}
		s.Killed = max(counted, said)
		if from, to, yes := growing(rows, now); yes {
			s.GrewFrom, s.GrewTo = from, to
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(x, y Summary) int {
		return cmp.Or(cmp.Compare(rank(x.Component), rank(y.Component)), cmp.Compare(x.Component, y.Component))
	})
	return out, nil
}
