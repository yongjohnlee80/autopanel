package memory

import (
	"reflect"
	"testing"
	"time"
)

const mb = int64(1 << 20)

// at is a time of 9 January 2027, UTC.
func at(h, m, s int) int64 { return time.Date(2027, 1, 9, h, m, s, 0, time.UTC).Unix() }

// run reads a unit again and again as the rounds would, and keeps its rows as
// the store does.
type run struct {
	base *Base
	last int64
	rows map[int64]Reading
	late []Late
}

func (r *run) read(s Seen) {
	s.Component = "core"
	if s.Boot == "" {
		s.Boot, s.Cgroup = "boot", max(s.Cgroup, 1)
	}
	rows, late := fold(r.base, r.last, s)
	if r.rows == nil {
		r.rows = map[int64]Reading{}
	}
	for _, n := range rows {
		if was, ok := r.rows[n.Hour]; ok {
			n = merge(was, n)
		}
		r.rows[n.Hour] = n
	}
	if late != nil {
		r.late = append(r.late, *late)
	}
	b := s.Base
	r.base, r.last = &b, s.At
}

func seen(when, began, peak, current int64, killed int) Seen {
	return Seen{Base: Base{At: when, Began: began, Peak: peak * mb, Killed: killed}, Current: current * mb, Working: current * mb}
}

func (r *run) want(t *testing.T, name string, rows map[int64]Reading, late []Late) {
	t.Helper()
	for h, w := range rows {
		w.Component, w.Hour = "core", h
		if got := r.rows[h]; got != w {
			t.Errorf("%s, the hour of %s:\n got %+v\nwant %+v", name, time.Unix(h, 0).UTC().Format("15:04"), got, w)
		}
	}
	if len(r.rows) != len(rows) {
		t.Errorf("%s: %d hours have a row; want %d: %+v", name, len(r.rows), len(rows), r.rows)
	}
	for i := range late {
		late[i].Component = "core"
	}
	if !reflect.DeepEqual(r.late, late) {
		t.Errorf("%s: late %+v; want %+v", name, r.late, late)
	}
}

func TestAPeakIsTheHoursItRoseIn(t *testing.T) {
	old := at(3, 0, 0)
	var r run // known to the store since before: a spike, quiet, and a restart of the core between
	r.base, r.last = &Base{Boot: "boot", Cgroup: 1, Began: old, At: at(10, 0, 2), Peak: 40 * mb}, at(10, 0, 2)
	r.read(seen(at(10, 5, 0), old, 90, 30, 0))
	r.read(seen(at(10, 10, 0), old, 90, 31, 0))
	r.read(seen(at(11, 0, 4), old, 90, 30, 0)) // closes ten o'clock
	r.read(seen(at(11, 5, 0), old, 90, 33, 0))
	r.want(t, "a spike, then quiet", map[int64]Reading{
		at(10, 0, 0): {Peak: 90 * mb, Sampled: true, Working: 31 * mb},
		at(11, 0, 0): {Peak: 33 * mb, Sampled: true, Working: 33 * mb}}, nil)

	r = run{last: at(10, 55, 0)}
	r.read(seen(at(11, 0, 4), at(11, 0, 2), 20, 19, 1))
	r.want(t, "a unit started just after the hour", map[int64]Reading{at(11, 0, 0): {Peak: 20 * mb, Working: 19 * mb, Killed: 1}}, nil)

	r = run{last: at(10, 55, 0)}
	r.read(seen(at(11, 0, 4), at(10, 59, 50), 80, 19, 0))
	r.want(t, "a unit started just before the hour, and not read in it", map[int64]Reading{
		at(10, 0, 0): {Sampled: true}, at(11, 0, 0): {Peak: 19 * mb, Sampled: true, Working: 19 * mb}}, nil)

	r = run{}
	r.read(seen(at(11, 5, 0), at(11, 5, 0)-21*day, 300, 25, 7))
	r.want(t, "the first round ever, a unit three weeks old", map[int64]Reading{at(11, 0, 0): {Peak: 25 * mb, Sampled: true, Working: 25 * mb}}, nil)
}

func TestAMissedBoundaryGivesAPeakToNoHour(t *testing.T) {
	old := at(3, 0, 0)
	var r run
	r.base, r.last = &Base{Boot: "boot", Cgroup: 1, Began: old, At: at(8, 50, 0), Peak: 50 * mb}, at(8, 50, 0)
	r.read(seen(at(8, 55, 0), old, 60, 30, 0))
	r.read(seen(at(12, 3, 0), old, 99, 32, 2)) // the core was away for three hours
	r.read(seen(at(12, 5, 0), old, 99, 32, 3))
	r.want(t, "three hours away", map[int64]Reading{
		at(8, 0, 0):  {Peak: 60 * mb, Sampled: true, Working: 30 * mb}, // what was exact stays
		at(9, 0, 0):  {Sampled: true},
		at(10, 0, 0): {Sampled: true},
		at(11, 0, 0): {Sampled: true},
		at(12, 0, 0): {Peak: 32 * mb, Sampled: true, Working: 32 * mb, Killed: 1}},
		[]Late{{Since: at(8, 55, 0), Until: at(12, 3, 0), Killed: 2}})

	for _, tc := range []struct {
		sec    int
		closes bool
	}{{9, true}, {10, false}} {
		r = run{base: &Base{Boot: "boot", Cgroup: 1, Began: old, At: at(11, 55, 0), Peak: 50 * mb}, last: at(11, 55, 0)}
		s := seen(at(12, 0, tc.sec), old, 70, 30, 1)
		s.Swap = 5
		r.read(s)
		if tc.closes {
			r.want(t, "nine seconds after", map[int64]Reading{at(11, 0, 0): {Peak: 70 * mb, Working: 30 * mb, Swap: 5, Killed: 1}}, nil)
		} else {
			r.want(t, "ten seconds after", map[int64]Reading{at(11, 0, 0): {Sampled: true}, at(12, 0, 0): {Peak: 30 * mb, Sampled: true, Working: 30 * mb, Swap: 5}},
				[]Late{{Since: at(11, 55, 0), Until: at(12, 0, 10), Killed: 1}})
		}
	}

	r = run{base: &Base{Boot: "boot", Cgroup: 1, Began: old, At: at(1, 0, 0) - 50*day, Peak: 50 * mb}, last: at(1, 0, 0) - 50*day}
	r.read(seen(at(12, 5, 0), old, 50, 30, 0))
	if len(r.rows) != 30*24+1 || len(r.late) != 0 {
		t.Errorf("fifty days away: %d rows, late %v; want the thirty days that are kept and this hour, and no Late", len(r.rows), r.late)
	}
}

// TestTheCountsAreJudgedApartFromThePeak: nothing is counted twice and no kill
// is lost while one cgroup lives.
func TestTheCountsAreJudgedApartFromThePeak(t *testing.T) {
	began := at(10, 5, 0)
	var r run
	r.read(seen(at(10, 10, 0), began, 50, 30, 1)) // killed a child at :07
	r.read(seen(at(10, 15, 0), began, 50, 30, 1)) // the core was restarted at :12
	r.read(seen(at(10, 20, 0), began, 40, 30, 1)) // the peak went down: no kernel does it
	r.read(seen(at(10, 25, 0), began, 40, 30, 2))
	r.want(t, "one cgroup", map[int64]Reading{at(10, 0, 0): {Peak: 50 * mb, Sampled: true, Working: 30 * mb, Killed: 2}}, nil)

	r = run{base: &Base{Component: "core", Boot: "boot", Cgroup: 1, Began: began, At: at(10, 30, 0), Peak: 90 * mb, Killed: 5, Held: 9}, last: at(10, 30, 0)}
	next := seen(at(10, 35, 0), at(10, 32, 0), 45, 30, 1)
	next.Cgroup = 2
	r.read(next)
	r.want(t, "another cgroup", map[int64]Reading{at(10, 0, 0): {Peak: 45 * mb, Sampled: true, Working: 30 * mb, Killed: 1}}, nil)

	r = run{base: &Base{Component: "core", Boot: "before", Cgroup: 1, Began: began, At: at(10, 30, 0), Peak: 90 * mb, Killed: 5}, last: at(10, 30, 0)}
	r.read(seen(at(10, 35, 0), at(10, 33, 0), 45, 30, 0))
	r.want(t, "another boot", map[int64]Reading{at(10, 0, 0): {Peak: 45 * mb, Sampled: true, Working: 30 * mb}}, nil)

	r = run{base: &Base{Component: "core", Boot: "boot", Cgroup: 9, At: at(10, 55, 0), Peak: 90 * mb}, last: at(10, 55, 0)}
	r.read(seen(at(11, 5, 0), at(11, 2, 0), 45, 30, 0))
	r.want(t, "the one before ended unseen", map[int64]Reading{at(10, 0, 0): {Sampled: true}, at(11, 0, 0): {Peak: 45 * mb, Working: 30 * mb}}, nil)

	r = run{}
	no := seen(at(10, 10, 0), began, 0, 30, 0)
	no.NoPeak = true
	r.read(no)
	r.want(t, "a kernel with no memory.peak", map[int64]Reading{at(10, 0, 0): {Peak: 30 * mb, Sampled: true, Working: 30 * mb}}, nil)
}

func TestGrowingIsSaidOfALeakAndNotOfABusyWeek(t *testing.T) {
	monday := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC).Unix()
	month := func(f func(h int64) int64) (rows []Reading) {
		for h := int64(0); h < 28*24; h++ {
			if w := f(h); w > 0 {
				rows = append(rows, Reading{Hour: monday + h*hour, Working: w})
			}
		}
		return rows
	}
	busy := func(h int64) int64 {
		if d := h / 24 % 7; d < 5 && h%24 >= 8 && h%24 < 18 {
			return 100 * mb
		}
		return 40 * mb
	}
	leak := func(h int64) int64 { return 40*mb + h*mb }
	for name, tc := range map[string]struct {
		f        func(int64) int64
		from, to int64 // the days it is asked on
		want     bool
	}{
		"busy on weekdays":              {busy, 7, 28, false},
		"1 MiB an hour":                 {leak, 7, 8, true},
		"less than a week of it":        {func(h int64) int64 { return leak(h) * min(1, h/(24*8)) }, 8, 15, false},
		"ran on some days only":         {func(h int64) int64 { return leak(h) * (h / 24 % 2) }, 7, 28, false},
		"more by a tenth, not by 8 MiB": {func(h int64) int64 { return 10*mb + h/24*2*mb }, 7, 28, false},
		"steady":                        {func(int64) int64 { return 90 * mb }, 7, 28, false},
	} {
		for d := tc.from; d < tc.to; d++ {
			now := monday + d*day + 9*hour
			var rows []Reading
			for _, r := range month(tc.f) {
				if r.Hour < now {
					rows = append(rows, r)
				}
			}
			if from, to, got := growing(rows, now); got != tc.want {
				t.Errorf("%s, day %d: %v (%d to %d MiB); want %v", name, d, got, from/mb, to/mb, tc.want)
			}
		}
	}
}

func TestOneKillIsToldOnceAndOnlyOfTheDay(t *testing.T) {
	now := at(12, 30, 0)
	edge := now - 30*60 - day // the day's start
	for name, tc := range map[string]struct {
		rows  []Reading
		late  []Late
		kills []int64
		least int
		edges int
	}{
		"seen by both":                    {[]Reading{{Hour: at(11, 0, 0), Killed: 1}}, nil, []int64{at(11, 57, 0)}, 1, 0},
		"two by systemd, one counted":     {[]Reading{{Hour: at(11, 0, 0), Killed: 1}}, nil, []int64{at(11, 57, 0), at(11, 58, 0)}, 2, 0},
		"no round read it":                {nil, nil, []int64{at(12, 1, 0)}, 1, 0},
		"late, whole in the day":          {[]Reading{{Hour: at(9, 0, 0), Killed: 1}}, []Late{{Since: at(8, 0, 0), Until: at(10, 0, 0), Killed: 2}}, nil, 3, 0},
		"late, over the day's edge":       {nil, []Late{{Since: edge - 60, Until: edge + 60, Killed: 2}}, nil, 0, 1},
		"late, before the day":            {nil, []Late{{Since: edge - 900, Until: edge - 60, Killed: 2}}, nil, 0, 0},
		"late, only held":                 {nil, []Late{{Since: edge - 60, Until: edge + 60, Held: 2}}, nil, 0, 0},
		"the hour before the day, a kill": {[]Reading{{Hour: edge - hour, Killed: 1}}, nil, []int64{edge - 1}, 0, 0},
	} {
		if least, got := killed(tc.rows, tc.late, tc.kills, now); least != tc.least || len(got) != tc.edges {
			t.Errorf("%s: at least %d, %d at the edge; want %d, %d", name, least, len(got), tc.least, tc.edges)
		}
	}
}
