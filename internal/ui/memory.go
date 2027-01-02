package ui

import (
	"strings"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"

	"github.com/yongjohnlee80/autopanel/core/memory"
)

// MEMORY, 30 DAYS — System › Metrics…, Memory…: what each part of AutoPanel
// and each stack's service held. A row each, with a mark for each day; the
// selected one's figures on the right. What needs a look is said by the host
// checks, not here.
//
// Decision: docs/decisions/memory.md

// dayMarks are a day's height, from the lowest; notRead is a day it was not
// read in.
var dayMarks = []rune("▁▂▃▄▅▆▇█")

const notRead = '·'

// listDays is how many of them a row of the list has room for: the last ones,
// for a list cuts what does not fit at its end, which is today.
const listDays = 10

// daysText draws the last n days beside the most one may hold, or, where there
// is no limit, beside the month's own highest.
func daysText(s memory.Summary, n int) string {
	top := s.Ceiling
	if top <= 0 {
		top = s.Peak
	}
	var b strings.Builder
	for _, d := range s.Days[max(0, len(s.Days)-n):] {
		switch {
		case d <= 0 || top <= 0:
			b.WriteRune(notRead)
		default:
			i := int(d * int64(len(dayMarks)) / top)
			b.WriteRune(dayMarks[max(0, min(i, len(dayMarks)-1))])
		}
	}
	return b.String()
}

func heldText(n int64) string { return bytesText(uint64(max(0, n))) }

// most is the month's highest: with a mark when the true one may be higher.
func most(s memory.Summary) string {
	if s.Sampled {
		return "≥ " + heldText(s.Peak)
	}
	return heldText(s.Peak)
}

func memoryRow(w wording, s memory.Summary) tuidecl.Row {
	now, ceiling := w.tr("autopanel.value.memory.notRead"), w.tr("autopanel.value.memory.noLimit")
	if s.Fresh {
		now = heldText(s.Now)
	}
	if s.Ceiling > 0 {
		ceiling = heldText(s.Ceiling)
	}
	return tuidecl.Row{"key": s.Component, "component": plainLine(s.Component), "now": now, "peak": most(s), "ceiling": ceiling, "days": daysText(s, listDays)}
}

// memoryDetail has the month first: on a small screen the pane is short, and
// what is below is scrolled to.
func memoryDetail(w wording, s memory.Summary) string {
	r := memoryRow(w, s)
	text := func(k string) string { v, _ := r[k].(string); return v }
	out := text("component") + "\n" + daysText(s, memory.Days) + "\n"
	if s.Ceiling > 0 {
		out += w.tr("autopanel.notice.memory.daysOfCeiling")
	} else {
		out += w.tr("autopanel.notice.memory.daysOfPeak")
	}
	rows := [][2]string{
		{"autopanel.label.memory.now", text("now")},
		{"autopanel.label.memory.at", hourText(s.At)},
		{"autopanel.label.memory.peak", most(s)},
		{"autopanel.label.memory.peakAt", hourText(s.PeakAt)},
	}
	if s.High > 0 {
		rows = append(rows, [2]string{"autopanel.label.memory.high", heldText(s.High)})
	}
	rows = append(rows, [2]string{"autopanel.label.memory.ceiling", text("ceiling")})
	// Two things: a process of it that was killed, while it may have gone on,
	// and the component's own end.
	none := w.tr("autopanel.value.memory.none") // and not "never": the journal may not have been read
	killed, ended := none, none
	if s.Killed > 0 {
		killed = w.trf("autopanel.value.memory.killed", s.Killed, hourText(s.KilledAt))
	}
	if s.Ended > 0 {
		ended = w.trf("autopanel.value.memory.ended", s.Ended, hourText(s.EndedAt))
	}
	rows = append(rows, [2]string{"autopanel.label.memory.killed", killed}, [2]string{"autopanel.label.memory.ended", ended})
	swap := w.tr("autopanel.value.memory.noSwap")
	if s.Swap > 0 {
		swap = heldText(s.Swap)
	}
	rows = append(rows, [2]string{"autopanel.label.memory.swap", swap})
	if s.GrewTo > 0 {
		rows = append(rows, [2]string{"autopanel.label.memory.grows", heldText(s.GrewFrom) + " → " + heldText(s.GrewTo)})
	}
	out += "\n\n" + facts(w, rows...)
	if s.Ceiling <= 0 {
		out += "\n\n" + w.tr("autopanel.notice.memory.noLimit")
	}
	if s.Sampled {
		out += "\n\n" + w.tr("autopanel.notice.memory.sampled")
	}
	return out
}

// hourText is an hour of the history in the panel's local time.
func hourText(at int64) string {
	if at == 0 {
		return "-"
	}
	return stamp(at)[:len("2006-01-02 15:04")]
}

func (m *monitors) memoryDetailAt(w wording, row int) string {
	if row < 0 || row >= len(m.lastMemory) {
		return ""
	}
	return memoryDetail(w, m.lastMemory[row])
}
