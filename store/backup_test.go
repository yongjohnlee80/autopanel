package store

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

// TestRunsAreKept, on both engines: what is open is told until it is not, and
// an old run goes, but for one that tells of a service that is down.
func TestRunsAreKept(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, b := context.Background(), s.Backups()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			open := func(runs []backup.Run, parts []backup.Part) {
				t.Helper()
				r, p, err := b.Open(ctx)
				if err != nil || !reflect.DeepEqual(r, runs) || !reflect.DeepEqual(p, parts) {
					t.Fatalf("open: %+v, %+v, %v\nwant %+v, %+v", r, p, err, runs, parts)
				}
			}
			open(nil, nil)
			one := backup.Run{ID: "r1", Began: 100}
			must(b.AddRun(ctx, one))
			if b.AddRun(ctx, one) == nil {
				t.Error("a run is added twice")
			}
			web := backup.Part{Run: "r1", Stack: "shop"}
			must(b.PutPart(ctx, web))
			open([]backup.Run{one}, []backup.Part{web})
			web.Ran, web.Was, web.Left = []string{"db", "web"}, []string{"db"}, "not up again"
			must(b.PutPart(ctx, web))
			web.Outcome, web.Why, web.Down, web.Copy = backup.Failed, "no", 9, backup.Copy{Snapshot: "abc", At: 5, Bytes: 1 << 40, Files: 7, Without: "volume x"}
			must(b.PutPart(ctx, web))
			host := backup.Part{Run: "r1", Stack: backup.Host, Outcome: backup.Whole}
			must(b.PutPart(ctx, host))
			one.Ended, one.Outcome, one.Why = 200, backup.Partial, "shop: no"
			must(b.EndRun(ctx, one))
			open(nil, []backup.Part{web}) // its services are down

			// A later one: the old one stays while it tells of them, and then goes.
			two := backup.Run{ID: "r2", Stack: "shop", Began: keptRuns + 1000}
			must(b.AddRun(ctx, two))
			two.Ended, two.Outcome = two.Began+1, backup.Whole
			must(b.EndRun(ctx, two))
			want := []backup.Told{{Run: two}, {Run: one, Parts: []backup.Part{host, web}}}
			if got, err := b.Last(ctx, 5, false); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("the last runs: %+v, %v\nwant %+v", got, err, want)
			}
			if got, err := b.Last(ctx, 1, true); err != nil || len(got) != 1 || got[0].ID != "r1" {
				t.Errorf("the last of everything: %+v, %v", got, err)
			}
			if got, err := b.Last(ctx, 1, false); err != nil || len(got) != 1 || got[0].ID != "r2" {
				t.Errorf("the last one: %+v, %v", got, err)
			}
			// A later stop of the same stack says what is to be up, and the one
			// before is asked for no more.
			later := backup.Part{Run: "r2", Stack: "shop", Ran: []string{"web"}, Was: []string{"web"}, Outcome: backup.Whole}
			must(b.PutPart(ctx, later))
			open(nil, []backup.Part{later})
			must(b.PutPart(ctx, backup.Part{Run: "r2", Stack: "blog", Outcome: backup.Whole}))
			later.Started = true
			must(b.PutPart(ctx, later))
			open(nil, nil)
			must(b.EndRun(ctx, two))
			if got, err := b.Last(ctx, 5, false); err != nil || len(got) != 1 || len(got[0].Parts) != 2 {
				t.Errorf("after %d seconds: %+v, %v", keptRuns, got, err)
			}
		})
	}
}

// TestTheStoresCopyIsAStore, on SQLite: it is made while the store is in
// use, over one that is there, and opened it has the rows.
func TestTheStoresCopyIsAStore(t *testing.T) {
	ctx := context.Background()
	t.Run("sqlite", func(t *testing.T) {
		cfg := Config{Path: filepath.Join(t.TempDir(), "autopanel.db")}
		s, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		dir := t.TempDir()
		for _, v := range []string{"one", "two"} {
			if err := s.PutSetting(ctx, "x", v); err != nil {
				t.Fatal(err)
			}
			if err := s.CopyTo(ctx, cfg, dir); err != nil {
				t.Fatal(err)
			}
		}
		copied := filepath.Join(dir, CopyFile)
		if st, err := os.Stat(copied); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("its mode: %v, %v", st, err)
		}
		c, err := Open(ctx, Config{Path: copied})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if v, _, err := c.Setting(ctx, "x"); err != nil || v != "two" {
			t.Errorf("%q, %v", v, err)
		}
		if err := LookAtCopy(ctx, cfg, dir); err != nil {
			t.Errorf("a good copy: %v", err)
		}
		if b, err := os.ReadFile(copied); err != nil {
			t.Fatal(err)
		} else if half := t.TempDir(); os.WriteFile(filepath.Join(half, CopyFile), b[:len(b)/2], 0o600) != nil || LookAtCopy(ctx, cfg, half) == nil {
			t.Error("half a copy is taken for one")
		}
		if LookAtCopy(ctx, cfg, t.TempDir()) == nil {
			t.Error("no copy is taken for one")
		}
		if err := s.CopyTo(ctx, cfg, filepath.Join(dir, "none")); err == nil {
			t.Error("a folder that is not there")
		}
	})
}

// TestARestoreIsKeptStepByStep, on both engines.
func TestARestoreIsKeptStepByStep(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, b := context.Background(), s.Backups()
			r := backup.Restore{ID: "x", Stack: "shop", StackID: "one", Snapshot: "abc", Files: 9, Began: 5, Paths: []backup.Path{{Path: "stack/db"}}}
			for step, change := range []func(){func() {}, func() { r.Ran, r.Was, r.Stopped = []string{"db", "web"}, []string{"db"}, true },
				func() { r.Paths[0].Had, r.Paths[0].State, r.Kept = true, backup.Aside, true }, func() { r.Up = true }} {
				change()
				if err := b.PutRestore(ctx, r); err != nil {
					t.Fatal(err)
				}
				if got, err := b.OpenRestores(ctx); err != nil || !reflect.DeepEqual(got, []backup.Restore{r}) {
					t.Fatalf("step %d: %+v, %v; want %+v", step, got, err, r)
				}
			}
			r.Ended, r.Outcome, r.Why, r.Down = 9, backup.Back, "no", "not up"
			if err := b.PutRestore(ctx, r); err != nil {
				t.Fatal(err)
			}
			if got, err := b.OpenRestores(ctx); err != nil || len(got) != 0 {
				t.Errorf("one that ended is open: %+v, %v", got, err)
			}
			if got, err := b.Restores(ctx, 5); err != nil || !reflect.DeepEqual(got, []backup.Restore{r}) {
				t.Errorf("%+v, %v", got, err)
			}
			// The last one of that stack says, and no other stack's of the name.
			stuck := func(id string, want bool) {
				t.Helper()
				if got, err := b.StuckRestore(ctx, id); err != nil || got != want {
					t.Errorf("%s is stuck: %v, %v; want %v", id, got, err, want)
				}
			}
			stuck("one", false)
			for _, next := range []backup.Restore{{ID: "y", Stack: "shop", StackID: "one", Began: 6, Ended: 7, Outcome: backup.Stuck}, {ID: "z", Stack: "shop", StackID: "two", Began: 8, Ended: 9, Outcome: backup.Done}} {
				if err := b.PutRestore(ctx, next); err != nil {
					t.Fatal(err)
				}
				stuck("one", true)
			}
			stuck("two", false)
			if err := b.PutRestore(ctx, backup.Restore{ID: "zz", Stack: "shop", StackID: "one", Began: 9, Ended: 10, Outcome: backup.Done}); err != nil {
				t.Fatal(err)
			}
			stuck("one", false)
		})
	}
}
