package memory

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// Days is how many days a summary tells of: UTC's, today among them. So it
// begins later than a history of thirty days, which counts back from now.
const Days = int(Kept / day)

// stale is how many seconds after the last round the rounds have stopped: two
// of them, and a minute.
const stale = int64(2*every/time.Second) + 60

// Summary is one component's month, in one row: what a panel draws. All of a
// month's hours, of every stack, are some megabytes.
type Summary struct {
	Component string `json:"component"`
	At        int64  `json:"at"`      // when it was last read; 0 when that is not known any more
	Fresh     bool   `json:"fresh"`   // that was in the last round, and the rounds go on
	Now       int64  `json:"now"`     // the highest of the last hour it was read in
	Ceiling   int64  `json:"ceiling"` // 0: none
	High      int64  `json:"high"`    // where it is slowed; 0: nowhere
	Peak      int64  `json:"peak"`    // the month's highest
	PeakAt    int64  `json:"peak_at"` // the hour it was in
	Sampled   bool   `json:"sampled"` // the true highest may be higher: an hour of it was sampled
	Swap      int64  `json:"swap"`    // the most of it in use in the last hour it was read in
	// Killed is at least how many processes of it were ended for memory in the
	// month, and KilledAt about when the last was: a journal's time, or the hour
	// or the round it was counted in. The component may have gone on.
	Killed   int   `json:"killed"`
	KilledAt int64 `json:"killed_at"`
	// Ended is how often the component itself ended for it, by the journal.
	Ended    int   `json:"ended"`
	EndedAt  int64 `json:"ended_at"`
	GrewFrom int64 `json:"grew_from"` // it grows from day to day: from this
	GrewTo   int64 `json:"grew_to"`   // to this; both 0 when it does not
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
	a, err := m.read(ctx, first, m.sees(ctx))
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
	goes := now-last <= stale && last-now <= stale
	at, fresh := map[string]int64{}, map[string]bool{}
	for _, b := range bases {
		if name, ok := shown(b.Component); ok {
			at[name], fresh[name] = b.At, goes && b.At >= last
		}
	}
	// The month is what the chart shows: nothing of the days before it, and
	// nothing ahead of now, which a clock that was put back leaves behind.
	in := func(t int64) bool { return t >= first && t <= now+60 && t < today+day }
	limits := map[string]Limit{}
	for _, l := range a.Limits {
		limits[l.Component] = l
	}
	hours := map[string][]Reading{}
	for _, r := range a.Hours { // oldest first
		if in(r.Hour) {
			hours[r.Component] = append(hours[r.Component], r)
		}
	}
	out := make([]Summary, 0, len(hours))
	for c, rows := range hours {
		s := Summary{Component: c, At: at[c], Fresh: fresh[c], Ceiling: limits[c].Ceiling, High: limits[c].High, Days: make([]int64, Days)}
		counted, said := 0, 0
		for _, r := range rows {
			i := (r.Hour - first) / day
			s.Days[i] = max(s.Days[i], r.Peak)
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
			if l.Component == c && l.Killed > 0 && in(l.Since) && in(l.Until) { // one that began before the month may be all of then
				counted, s.KilledAt = counted+l.Killed, max(s.KilledAt, l.Until)
			}
		}
		for _, k := range a.Kills {
			if k.Component == c && in(k.At) {
				said, s.KilledAt = said+1, max(s.KilledAt, k.At)
			}
		}
		s.Killed = max(counted, said)
		for _, e := range a.Ends {
			if e.Component == c && e.Result == ForMemory && in(e.End) {
				s.Ended, s.EndedAt = s.Ended+1, max(s.EndedAt, e.End)
			}
		}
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
