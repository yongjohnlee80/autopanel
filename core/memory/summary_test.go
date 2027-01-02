package memory

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestAMonthIsSummedARowEach(t *testing.T) {
	ctx := context.Background()
	web := Service("shop", "web", "id2")
	h10, old := at(10, 0, 0), at(0, 0, 0)-28*day+5*hour
	h := History{
		Hours: []Reading{
			{Component: "gate", Hour: at(0, 0, 0) - 30*day, Peak: 900}, // the day before the first
			{Component: "gate", Hour: old, Peak: 70, Sampled: true},
			{Component: web, Hour: old, Peak: 5, Killed: 1},
			{Component: "gate", Hour: old + hour, Peak: 60},
			{Component: "core", Hour: h10, Peak: 40, Swap: 9, Killed: 2},
			{Component: "gate", Hour: h10, Peak: 30},
			{Component: "core", Hour: at(11, 0, 0), Sampled: true}, // it ran, and was not read
			{Component: Service("shop", "web", "id1"), Hour: h10, Peak: 1},
			{Component: "core", Hour: at(13, 0, 0), Peak: 999, Killed: 9}, // of before the clock was put back
			{Component: "gate", Hour: at(0, 0, 0) + day, Peak: 999},
		},
		Late: []Late{{Component: "core", Since: h10, Until: at(11, 30, 0), Killed: 3}, {Component: "core", Since: h10, Until: at(12, 0, 0), Held: 1},
			{Component: "core", Since: at(0, 0, 0) - 29*day - 9, Until: at(0, 0, 0) - 29*day + 9, Killed: 7}}, // it may all be of the day before the first
		Kills: []Kill{{Component: "core", At: at(10, 1, 0)}, {Component: web, At: old + 9}, {Component: web, At: old + 10}, {Component: "gone", At: 1}},
		Ends: []Ended{{Component: "core", End: at(9, 0, 0), Result: ForMemory}, {Component: "core", End: at(8, 0, 0), Result: ForMemory}, {Component: "core", End: at(11, 0, 0), Result: "success"},
			{Component: "core", End: at(0, 0, 0) - 30*day, Result: ForMemory}, {Component: "gate", End: at(9, 30, 0), Result: ForMemory}},
	}
	m, st := historyModule(h, Base{Component: "core", Ceiling: 128, High: 100, At: at(12, 25, 1)}, Base{Component: "gate", At: at(12, 20, 0)}, Base{Component: web, Ceiling: 50, At: at(12, 25, 0)})
	st.last = at(12, 25, 0)
	got, err := m.summary(ctx, struct{}{})
	days := func(in map[int]int64) []int64 {
		out := make([]int64, Days)
		for i, v := range in {
			out[i] = v
		}
		return out
	}
	want := []Summary{
		{Component: "core", At: at(12, 25, 1), Fresh: true, Now: 40, Ceiling: 128, High: 100, Peak: 40, PeakAt: h10, Sampled: true, Swap: 9, Killed: 5, KilledAt: at(11, 30, 0), Ended: 2, EndedAt: at(9, 0, 0), Days: days(map[int]int64{29: 40})},
		{Component: "gate", At: at(12, 20, 0), Now: 30, Peak: 70, PeakAt: old, Sampled: true, Ended: 1, EndedAt: at(9, 30, 0), Days: days(map[int]int64{1: 70, 29: 30})},
		{Component: "shop/web", At: at(12, 25, 0), Fresh: true, Now: 5, Ceiling: 50, Peak: 5, PeakAt: old, Killed: 2, KilledAt: old + 10, Days: days(map[int]int64{1: 5})},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v, %v\nwant %+v", got, err, want)
	}
	if st.asked != at(0, 0, 0)-29*day {
		t.Errorf("asked since %d", st.asked)
	}
	for _, last := range []int64{at(12, 18, 0), at(12, 30, 1)} { // the rounds stopped; or the clock was put back
		st.last = last
		if got, err := m.summary(ctx, struct{}{}); err != nil || got[0].Fresh || got[0].Now != 40 {
			t.Errorf("the last round at %d: %+v, %v", last, got[0], err)
		}
	}
	for _, now := range []int64{at(12, 59, 30), at(0, 0, 0) + day - 30} { // the next hour, and the next day's, are within the minute
		m.now = func() time.Time { return time.Unix(now, 0) }
		if got, err := m.summary(ctx, struct{}{}); err != nil || got[1].Peak != 70 || now < at(13, 0, 0) && got[0].Peak != 40 {
			t.Errorf("at %d: %+v, %v", now, got, err)
		}
	}
	m.sees = func(context.Context) bool { return false }
	if got, err := m.summary(ctx, struct{}{}); err != nil || len(got) != 2 {
		t.Errorf("who may not read the stacks: %+v, %v", got, err)
	}
	st.err = errors.New("the store is away")
	if _, err := m.summary(ctx, struct{}{}); !errors.Is(err, st.err) {
		t.Errorf("%v", err)
	}
}
