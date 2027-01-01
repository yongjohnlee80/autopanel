// Package memory keeps what each part of AutoPanel holds in memory, by the
// hour, and says what those hours show: what was killed for memory, what came
// near its ceiling, and what grows.
//
// Decision: docs/decisions/memory.md
package memory

const (
	hour = int64(3600)
	day  = 24 * hour

	// Kept is how long the hours are kept.
	Kept = 30 * day

	// closing is how long after an hour's start a reading still closes the
	// hour before, for a unit that was read in it.
	closing = 10
)

// Reading is one component's hour.
type Reading struct {
	Component string `json:"component"`
	Hour      int64  `json:"hour"`    // its start, Unix seconds
	Peak      int64  `json:"peak"`    // the highest charge seen; 0 with Sampled: the unit ran and was not read in this hour
	Sampled   bool   `json:"sampled"` // the true peak may be higher than Peak
	Working   int64  `json:"working"` // the highest working set of its readings
	Swap      int64  `json:"swap"`    // the highest swap in use
	Killed    int    `json:"killed"`  // processes the kernel killed for memory
	Held      int    `json:"held"`    // times the unit was held at its MemoryHigh
}

// Late is an increase of the counts between two readings that are not of one
// hour: it happened between them, and no hour's row has it.
type Late struct {
	Component string `json:"component"`
	Since     int64  `json:"since"` // the two readings
	Until     int64  `json:"until"`
	Killed    int    `json:"killed"`
	Held      int    `json:"held"`
}

// Base is where a unit's next round counts from.
type Base struct {
	Component    string
	Boot         string // the boot's id, and
	Cgroup       uint64 // the cgroup directory's inode: the two are its identity
	Invocation   string
	Began        int64 // when the unit was started; 0 when that is not known
	At           int64 // when it was last read: the true time
	Peak         int64 // memory.peak then
	Killed, Held int   // memory.events' counts then
	Ceiling      int64 // memory.max: where the kernel ends it; 0 for none
	High         int64 // memory.high: where the kernel slows it; 0 for none
}

// Seen is one unit as a round read it.
type Seen struct {
	Base
	Current int64 // memory.current
	Working int64 // memory.current less memory.stat's inactive_file
	Swap    int64
	NoPeak  bool // this kernel has no memory.peak
}

func hourOf(t int64) int64 { return t - t%hour }

// fold is what one reading of a unit adds: the rows of every hour it touches,
// and what is no one hour's. base is the store's for that unit, nil when it
// has none of this cgroup; last is when the round before was, 0 when there was
// none. The next round counts from s.Base.
//
// The kernel's peak only rises while a cgroup lives. So when it rose between
// two readings of one hour, it is exactly the highest of that interval; else
// the highest is not known, and the row says so.
func fold(base *Base, last int64, s Seen) (rows []Reading, late *Late) {
	if base != nil && (base.Boot != s.Boot || base.Cgroup != s.Cgroup) {
		rows, base = append(rows, unseen(*base)), nil
	}
	h, from := hourOf(s.At), s.Began
	if base != nil {
		from = base.At
		if hourOf(from) == h-hour && s.At-h < closing {
			h -= hour
		}
	}
	whole := from > 0 && hourOf(from) == h

	row := Reading{Component: s.Component, Hour: h, Working: s.Working, Swap: s.Swap}
	if whole && !s.NoPeak && (base == nil || s.Peak > base.Peak) {
		row.Peak = s.Peak
	} else {
		row.Peak, row.Sampled = s.Current, true
	}
	if !whole && from > 0 && (base != nil || last > 0) {
		for g := max(hourOf(max(from, last)), h-Kept); g < h; g += hour {
			rows = append(rows, Reading{Component: s.Component, Hour: g, Sampled: true})
		}
	}

	// The counts, whatever became of the peak.
	switch {
	case base != nil && s.Killed >= base.Killed && s.Held >= base.Held:
		killed, held := s.Killed-base.Killed, s.Held-base.Held
		if whole {
			row.Killed, row.Held = killed, held
		} else if killed+held > 0 {
			late = &Late{Component: s.Component, Since: base.At, Until: s.At, Killed: killed, Held: held}
		}
	case base == nil && whole:
		row.Killed, row.Held = s.Killed, s.Held
	}
	return append(rows, row), late
}

// unseen is the row of a unit that ended after its last reading: it ran on in
// that hour, and what it held until its end was not read.
func unseen(b Base) Reading {
	return Reading{Component: b.Component, Hour: hourOf(b.At), Sampled: true}
}

// merge is two rows of one hour: what either saw.
func merge(a, b Reading) Reading {
	a.Peak, a.Working, a.Swap = max(a.Peak, b.Peak), max(a.Working, b.Working), max(a.Swap, b.Swap)
	a.Sampled = a.Sampled || b.Sampled
	a.Killed, a.Held = a.Killed+b.Killed, a.Held+b.Held
	return a
}

// What growing asks: each of the last days above each of the days before, by
// more than a tenth and by more than growMore.
const (
	growDays = 3
	growMore = 8 << 20
)

// growing reports whether a component's working set grows: the highest hour of
// each of the last three whole days is above the highest of each of the three
// before, by more than a tenth and more than 8 MiB. Hours it did not run, or
// was not read in, count for nothing; a day without any, or less than a week
// of hours, and it says nothing.
func growing(rows []Reading, now int64) (from, to int64, yes bool) {
	today := now - now%day
	tops, first := map[int64]int64{}, now
	for _, r := range rows {
		if r.Working > 0 {
			d := r.Hour - r.Hour%day
			tops[d], first = max(tops[d], r.Working), min(first, r.Hour)
		}
	}
	if first > now-7*day {
		return 0, 0, false
	}
	for i := int64(1); i <= 2*growDays; i++ {
		top := tops[today-i*day]
		switch {
		case top == 0:
			return 0, 0, false
		case i > growDays:
			from = max(from, top)
		case to == 0 || top < to:
			to = top
		}
	}
	return from, to, to > from+from/10 && to > from+growMore
}

// window is the day the checks speak of: the 24 whole hours before now's, and
// now's so far.
func window(now int64) (since int64) { return hourOf(now) - day }

// killed is the least that the kernel killed of a component in the day, and
// what it killed between two times of which the first is before the day. kills
// are the times systemd said so. The two sources see the same event, so they
// are not added: each alone is a lower bound, and so is the greater.
func killed(rows []Reading, late []Late, kills []int64, now int64) (least int, edge []Late) {
	since, counted, said := window(now), 0, 0
	for _, r := range rows {
		if r.Hour >= since {
			counted += r.Killed
		}
	}
	for _, l := range late {
		switch {
		case l.Killed == 0 || l.Until < since:
		case l.Since >= since:
			counted += l.Killed
		default:
			edge = append(edge, l)
		}
	}
	for _, at := range kills {
		if at >= since {
			said++
		}
	}
	return max(counted, said), edge
}
