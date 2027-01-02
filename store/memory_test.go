package store

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/memory"
)

// TestMemoryIsKeptByTheHour, on both engines: what is added to an hour never
// lowers it, and the bases and the round's time are kept with it or not at all.
func TestMemoryIsKeptByTheHour(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, m := context.Background(), s.Memory()
			if b, last, err := m.Bases(ctx); err != nil || len(b) != 0 || last != 0 {
				t.Fatalf("a new store: %v, %d, %v", b, last, err)
			}
			base := memory.Base{Component: "core", Boot: "b", Cgroup: 1<<64 - 1, Invocation: "i", Began: 7, At: 7205, Peak: 90, Killed: 1, Held: 2, Ceiling: 128, High: 100}
			if err := m.Round(ctx, 7205, []memory.Reading{{Component: "core", Hour: 7200, Peak: 90, Working: 10, Swap: 5, Killed: 1, Held: 2}, {Component: "gate", Hour: 7200, Peak: 1}},
				[]memory.Late{{Component: "core", Since: 3000, Until: 7205, Killed: 4}}, []memory.Base{base}); err != nil {
				t.Fatal(err)
			}
			base.At, base.Peak = 7505, 95
			if err := m.Round(ctx, 7505, []memory.Reading{{Component: "core", Hour: 7200, Peak: 80, Sampled: true, Working: 20, Killed: 1}}, nil, []memory.Base{base}); err != nil {
				t.Fatal(err)
			}
			if err := m.Round(ctx, 7805, []memory.Reading{{Component: "core", Hour: 7200, Peak: 85}}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if b, last, err := m.Bases(ctx); err != nil || last != 7805 || !reflect.DeepEqual(b, []memory.Base{base}) {
				t.Errorf("the bases: %+v, %d, %v", b, last, err)
			}
			h, err := m.History(ctx, "core", 7200)
			want := []memory.Reading{{Component: "core", Hour: 7200, Peak: 90, Sampled: true, Working: 20, Swap: 5, Killed: 2, Held: 2}}
			if err != nil || !reflect.DeepEqual(h.Hours, want) || !reflect.DeepEqual(h.Late, []memory.Late{{Component: "core", Since: 3000, Until: 7205, Killed: 4}}) {
				t.Errorf("the core's: %+v, %v", h, err)
			}
			if h, err := m.History(ctx, "", 0); err != nil || len(h.Hours) != 2 {
				t.Errorf("everything: %+v, %v", h, err)
			}

			// One that cannot be kept whole is not kept in part.
			again := []memory.Late{{Component: "core", Since: 3000, Until: 9999}}
			if err := m.Round(ctx, 8105, []memory.Reading{{Component: "core", Hour: 7200, Peak: 999}}, again, nil); err == nil {
				t.Fatal("the same Late twice was kept")
			}
			if h, _ := m.History(ctx, "core", 0); h.Hours[0].Peak != 90 {
				t.Errorf("a round that failed left its row: %+v", h.Hours)
			}
			if _, last, _ := m.Bases(ctx); last != 7805 {
				t.Errorf("a round that failed left its time: %d", last)
			}
		})
	}
}

// TestAnEntryOfTheJournalIsKeptOnce, on both engines, and a kill is in the
// audit log: the first of a component in an hour, whichever start it was of.
func TestAnEntryOfTheJournalIsKeptOnce(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, m := context.Background(), s.Memory()
			f := memory.Found{Cursor: "c1",
				Kills: []memory.Kill{{Component: "core", Invocation: "i", At: 7300, Entry: "e1"}, {Component: "core", Invocation: "next", At: 7400, Entry: "e2"}, {Component: "core", Invocation: "i", At: 10900, Entry: "e3"}, {Component: memory.Service("shop", "web", "x"), Invocation: "j", At: 7300, Entry: "e4"}},
				Ends:  []memory.Ended{{Component: "core", Invocation: "i", Began: 1, End: 7301, Result: memory.ForMemory}},
				Gap:   &memory.Gap{Since: 100, Until: 200}}
			if c, at, err := m.Cursor(ctx); err != nil || c != "" || at != 0 {
				t.Errorf("before any read: %q, %d, %v", c, at, err)
			}
			if err := m.Round(ctx, 7200, nil, nil, []memory.Base{{Component: "core", Ceiling: 128 << 20}}); err != nil {
				t.Fatal(err)
			}
			for range 2 { // read again, as after a write that failed
				if err := m.Journal(ctx, 7500, f); err != nil {
					t.Fatal(err)
				}
			}
			h, err := m.History(ctx, "", 0)
			if err != nil || len(h.Kills) != 4 || !reflect.DeepEqual(h.Ends, f.Ends) || !reflect.DeepEqual(h.Gaps, []memory.Gap{*f.Gap}) || h.Kills[3].Entry != "e3" {
				t.Errorf("%+v, %v", h, err)
			}
			if c, at, err := m.Cursor(ctx); err != nil || c != "c1" || at != 7500 {
				t.Errorf("the cursor: %q, %d, %v", c, at, err)
			}
			log, err := s.AuditLog(ctx, "sys.memory.killed", 10)
			var said []string
			for _, e := range log {
				said = append(said, e.Subject+"|"+e.Detail)
			}
			if err != nil || strings.Join(said, " ") != "stack shop, service web| core|ceiling 128 MiB core|ceiling 128 MiB" {
				t.Errorf("the audit log: %v, %v", said, err)
			}

			if err := m.Prune(ctx, 10000); err != nil {
				t.Fatal(err)
			}
			if h, err := m.History(ctx, "", 0); err != nil || len(h.Kills) != 1 || len(h.Ends) != 0 || len(h.Gaps) != 0 {
				t.Errorf("after the old is forgotten: %+v, %v", h, err)
			}
		})
	}
}

// TestAComponentFillsNoTable, on both engines: a stack's own systemd may say
// what it likes of its own services.
func TestAComponentFillsNoTable(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, m := context.Background(), s.Memory()
			var f memory.Found
			for i := range memory.Most + 50 {
				id := strconv.Itoa(i)
				f.Kills = append(f.Kills, memory.Kill{Component: "a", Invocation: id, At: 7200, Entry: id})
				f.Ends = append(f.Ends, memory.Ended{Component: "a", Invocation: id, End: 7200})
			}
			f.Kills = append(f.Kills, memory.Kill{Component: "b", At: 7200, Entry: "b"}, memory.Kill{Component: "a", At: 10800, Entry: "next hour"})
			f.Ends = append(f.Ends, memory.Ended{Component: "a", Invocation: "for memory", End: 7201, Result: memory.ForMemory})
			if err := m.Journal(ctx, 1, f); err != nil {
				t.Fatal(err)
			}
			h, err := m.History(ctx, "", 0)
			if err != nil || len(h.Kills) != memory.Most+2 || len(h.Ends) != memory.Most+1 || h.Ends[memory.Most].Result != memory.ForMemory {
				t.Errorf("%d kills, %d ends, %v", len(h.Kills), len(h.Ends), err)
			}
		})
	}
}
