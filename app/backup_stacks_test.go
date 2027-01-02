package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// What a backup asks of the stacks is what services answers.
var _ backup.Stacks = services.Halts{}

// keeps is a repository that notes whether what it copies is down.
type keeps struct {
	up   func() bool
	down []bool // at each kept copy
	dies bool   // the core stops in it
}

var errStopped = errors.New("the core stopped")

func (k *keeps) End(context.Context) error                  { return nil }
func (k *keeps) Answers(context.Context) error              { return nil }
func (k *keeps) Ready(context.Context) error                { return nil }
func (k *keeps) Live(context.Context, string, string) error { return nil }
func (k *keeps) DropLive(context.Context, string) error     { return nil }
func (k *keeps) Snapshot(context.Context) error             { return nil }
func (k *keeps) LetGo(context.Context, backup.Rule) error   { return nil }
func (k *keeps) Prune(context.Context) error                { return nil }
func (k *keeps) Check(context.Context, int, int) error      { return nil }
func (k *keeps) Keep(context.Context, string, backup.Run) (backup.Copy, error) {
	k.down = append(k.down, !k.up())
	if k.dies {
		panic(errStopped)
	}
	return backup.Copy{Snapshot: "s", At: 1, Bytes: 2, Files: 3}, nil
}
func (k *keeps) KeepHost(context.Context, string, []backup.Part) (backup.Copy, error) {
	return backup.Copy{Snapshot: "h"}, nil
}

// TestABackupStopsARealStack: the backups and the stacks as they are wired, on
// the store there is, with the machine alone made up.
func TestABackupStopsARealStack(t *testing.T) {
	ctx := context.Background()
	stacks := filepath.Join(t.TempDir(), "stacks")
	definition(t, stacks, "blog", map[string]string{"compose.yaml": blogCompose, ".env": "TOKEN=t0ken-value\n", "site.conf": "listen 8080\n"})
	host := newMachine(t, stacks)
	st, err := store.Open(ctx, store.Config{Path: filepath.Join(t.TempDir(), "autopanel.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svcs := services.NewModule(st.Services(), host)
	do := func(verb string, param, out any) {
		t.Helper()
		for _, v := range svcs.Verbs() {
			if v.Contract.Verb == verb {
				r, err := v.Call(ctx, []any{param})
				if err == nil && out != nil {
					err = module.Decode(r, out)
				}
				if err != nil {
					t.Fatalf("%s: %v", verb, err)
				}
				return
			}
		}
		t.Fatalf("no verb %s", verb)
	}
	var review services.Review
	do("services.check", map[string]any{"name": "blog"}, &review)
	do("services.add", map[string]any{"name": "blog", "accept": review.SHA256}, nil)
	up := func() bool {
		run, err := host.Running(ctx, "blog", []string{"blog-web.service"})
		return err == nil && run["blog-web.service"].Active == "active"
	}
	if !up() {
		t.Fatal("the stack does not run")
	}
	k := &keeps{up: up}
	runner := func() *backup.Runner {
		return &backup.Runner{Store: st.Backups(), Stacks: svcs.Halts(), Repository: k, Mail: "mail", Now: time.Now, NewID: runID, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	}
	got, err := runner().Run(ctx, "")
	if err != nil || got.Outcome != backup.Whole || !reflect.DeepEqual(k.down, []bool{true}) || !up() {
		t.Fatalf("%+v, %v; down at its copy %v, up after it %v", got, err, k.down, up())
	}
	last, err := st.Backups().Last(ctx, 1, false)
	if err != nil || len(last) != 1 || len(last[0].Parts) != 2 || !reflect.DeepEqual(last[0].Parts[1].Ran, []string{"web"}) || !last[0].Parts[1].Started {
		t.Errorf("its rows: %+v, %v", last, err)
	}

	// A core that goes in the middle, and the start of the next.
	k.dies = true
	func() {
		defer func() {
			if r := recover(); r != errStopped {
				t.Fatalf("it went on: %v", r)
			}
		}()
		// What is deferred runs in a panic, and would start the stack: a core
		// that is gone does nothing.
		r := runner()
		r.Stacks = gone{svcs.Halts()}
		_, _ = r.Run(ctx, "blog")
	}()
	if up() {
		t.Fatal("it runs: the core did not go in the middle")
	}
	if err := runner().Settle(ctx); err != nil || !up() {
		t.Errorf("after the next start: %v, up %v", err, up())
	}

	// What a copy is made of, and its sheet.
	svcHome := filepath.Join(t.TempDir(), "services")
	if _, err := copiedStack(Config{Services: svcHome, Stacks: stacks}, st, t.TempDir())(ctx, "none", "r"); err == nil {
		t.Error("a stack that is not there is copied")
	}
	cfg := Config{Stacks: stacks}
	if got := ownPaths(cfg); !reflect.DeepEqual(got[len(got)-1:], []string{stacks}) || strings.Contains(strings.Join(got, " "), "keyslot") {
		t.Errorf("AutoPanel's own: %q", got)
	}
}

// gone are the stacks of a core that is gone: what it had stopped stays so.
type gone struct{ services.Halts }

func (gone) Start(context.Context, string, []string) error { return errStopped }
