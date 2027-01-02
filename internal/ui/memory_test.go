package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/tui"
	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/memory"
)

func month(last ...int64) []int64 {
	out := make([]int64, memory.Days)
	for i, n := range last {
		out[memory.Days-len(last)+i] = n << 20
	}
	return out
}

// TestAMonthOfMemoryIsShown: from the metrics' panel, a row each, the selected
// one whole on the right, in the UI's language.
func TestAMonthOfMemoryIsShown(t *testing.T) {
	at := time.Date(2026, 12, 24, 14, 0, 0, 0, time.Local).Unix()
	f := newFakeClient()
	f.memory = []memory.Summary{
		{Component: "core", At: at + 300, Fresh: true, Now: 38 << 20, Ceiling: 128 << 20, High: 100 << 20, Peak: 119 << 20, PeakAt: at, Sampled: true, Killed: 2, KilledAt: at, Ended: 1, EndedAt: at + 60, GrewFrom: 30 << 20, GrewTo: 50 << 20, Days: month(16, 0, 64, 119)},
		{Component: "blog/web", Peak: 31 << 20, PeakAt: at, Swap: 3 << 20, Days: month(31, 1)},
	}
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	run(t, h, func() error { return h.openMonitor("metrics") })
	s.WaitForText(t, "Memory, 30 days…")
	s.Keys(t, decltest.Rune('m'))
	for _, part := range []string{"Components · 2 · read at ", "≥ 119.0 MiB", "▂·▅█", "not read", "█▁"} {
		s.WaitForText(t, part)
	}
	for _, fact := range [][2]string{{"Last hour's highest", "38.0 MiB"}, {"Last read", "2026-12-24 14:05"}, {"Highest", "≥ 119.0 MiB"}, {"Reached at", "2026-12-24 14:00"}, {"Slowed at", "100.0 MiB"}, {"Ended at", "128.0 MiB"},
		{"Processes killed", "at least 2, last about"}, {"It ended itself", "1×, last 2026-12-24 14:01"}, {"Swap", "none"}, {"Grows day by day", "30.0 MiB → 50.0 MiB"}} {
		waitFact(t, s, fact[0], fact[1])
	}
	s.WaitForText(t, "today last")
	s.WaitForText(t, "looks every five minutes")
	s.Keys(t, decltest.Rune('j'))
	for _, fact := range [][2]string{{"Ended at", "none"}, {"Processes killed", "none recorded"}, {"It ended itself", "none recorded"}, {"Swap", "3.0 MiB"}} {
		waitFact(t, s, fact[0], fact[1])
	}
	s.WaitForText(t, "mem_limit")
	if strings.Contains(s.String(), "Slowed at") || strings.Contains(s.String(), "Grows day by day") {
		t.Errorf("what it has not is shown:\n%s", s)
	}
	run(t, h, func() error { return h.setLanguage("ko_KR") })
	s.WaitForText(t, "읽지 못함")

	f.mu.Lock()
	f.memoryErr = errors.New("the store is away")
	f.mu.Unlock()
	s.Keys(t, decltest.Rune('r'))
	s.WaitForText(t, "the store is away")
	s.WaitForText(t, "blog/web") // what was read before stays
}

// TestTodayIsInAListOfAnyWidth: a terminal of 120 columns still shows it.
func TestTodayIsInAListOfAnyWidth(t *testing.T) {
	f := newFakeClient()
	f.memory = []memory.Summary{{Component: "gate", Fresh: true, Now: 1 << 30, Ceiling: 2 << 30, Peak: 1 << 30, Sampled: true, Days: month(1, 1, 1, 1, 1, 1, 1, 1, 1, 2048)}}
	h, s := openHost(t, f, 100, 40)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	run(t, h, func() error { return h.openMonitor("memory") })
	s.WaitForText(t, "▁▁▁▁▁▁▁▁▁█  1.0 GiB")
}

// TestEveryFactIsReachedOnASmallScreen: at 80 by 24, in the language with the
// longest words, the month is on the screen and the rest is scrolled to.
func TestEveryFactIsReachedOnASmallScreen(t *testing.T) {
	f := newFakeClient()
	f.memory = []memory.Summary{{Component: "core", At: 1, Fresh: true, Now: 38 << 20, Ceiling: 128 << 20, High: 100 << 20, Peak: 119 << 20, PeakAt: 1, Sampled: true,
		Killed: 2, KilledAt: 1, Ended: 1, EndedAt: 1, GrewFrom: 30 << 20, GrewTo: 50 << 20, Swap: 7 << 20, Days: month(16, 0, 64, 119)}}
	h, s := openHost(t, f, 80, 24)
	signIn(t, s)
	run(t, h, func() error { return h.setLanguage("es") })
	run(t, h, func() error { return h.openMonitor("memory") })
	s.WaitForText(t, strings.Repeat("·", 20)) // the month's: the list has ten marks
	s.WaitForText(t, "Una marca por")
	s.Keys(t, tab)
	for _, part := range []string{"Última lectura", "Procesos", "Terminó el", "7.0 MiB", "Crece cada", "pudo ser mayor."} { // to the last words
		for n := 0; !strings.Contains(s.String(), part); n++ {
			if n == 60 {
				t.Fatalf("%q is never seen; at last:\n%s", part, s)
			}
			before := s.String()
			s.Keys(t, tui.KeyEvent{Kind: tui.KeyPress, Code: tui.KeyDown})
			s.WaitFor(t, "the cursor goes down", func(now string) bool { return now != before || n < 20 })
		}
	}
}

func TestADaysHeightIsBesideTheLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		s    memory.Summary
		want string
	}{
		"beside a limit":             {memory.Summary{Ceiling: 80, Peak: 80, Days: []int64{1, 10, 39, 40, 79, 80, 90, 0}}, "▁▂▄▅███·"},
		"no limit: beside its peak":  {memory.Summary{Peak: 8, Days: []int64{1, 4, 8}}, "▂▅█"},
		"never read":                 {memory.Summary{Days: []int64{0, 0}}, "··"},
		"a figure that no one gives": {memory.Summary{Ceiling: 8, Days: []int64{-1}}, "·"},
	} {
		if got := daysText(tc.s, memory.Days); got != tc.want {
			t.Errorf("%s: %q; want %q", name, got, tc.want)
		}
	}
}
