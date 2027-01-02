package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// TestTheMailRoleSeesNoStacksMemory: sys.memory.history is for every role that
// reads the server's state, and a stack's rows in it for one that reads stacks.
func TestTheMailRoleSeesNoStacksMemory(t *testing.T) {
	f := newDeployCore(t)
	ctx := context.Background()
	ids, err := stackIDs(f.st.Services())(ctx)
	if err != nil || len(ids) != 2 || ids["shop"] == "" || ids["shop"] == ids["blog"] {
		t.Fatalf("the stacks: %v, %v", ids, err)
	}
	if err := f.st.Memory().Round(ctx, 1, []memory.Reading{{Component: "core", Hour: 1}, {Component: memory.Service("shop", "web", ids["shop"]), Hour: 1}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	post, err := f.st.Users().AddUser(ctx, "post", auth.RoleMail, nil, "v", false)
	if err != nil {
		t.Fatal(err)
	}
	sees := seesStacks(f.am)
	for who, want := range map[string]bool{userPrincipal(f.ids["ada"]): true, userPrincipal(f.ids["vera"]): true, userPrincipal(post.ID): false, "": false, "user:9999": false} {
		if got := sees(module.WithPrincipal(ctx, who)); got != want {
			t.Errorf("%q sees the stacks: %v; want %v", who, got, want)
		}
	}
	// The verb, and the host check that reads the same.
	web := memory.Service("shop", "web", ids["shop"])
	if err := f.st.Memory().Journal(ctx, 1, memory.Found{Kills: []memory.Kill{{Component: web, At: time.Now().Unix(), Entry: "e"}}}); err != nil {
		t.Fatal(err)
	}
	m := memoryOf(f.st.Memory(), f.st.Services(), f.am)
	fakeHostReads(t, nil, nil)
	sys := checkModule(sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{}}, nil, nil)
	sys.memoryFindings = m.Findings
	for who, want := range map[string]bool{userPrincipal(f.ids["vera"]): true, userPrincipal(post.ID): false} {
		as := module.WithPrincipal(ctx, who)
		told, err := m.Verbs()[0].Call(as, []any{map[string]any{"days": 1}})
		if got := strings.Contains(fmt.Sprint(told), "shop/web"); err != nil || got != want {
			t.Errorf("%s is told of the stack: %v, %v; want %v", who, got, err, want)
		}
		said, err := sys.checks(as, struct{}{})
		if got := strings.Contains(fmt.Sprint(said), "shop/web"); err != nil || got != want {
			t.Errorf("%s's host checks name the stack: %v, %v; want %v: %+v", who, got, err, want, said)
		}
	}
	_ = f.st.Close()
	if _, err := stackIDs(f.st.Services())(ctx); err == nil {
		t.Error("a store that is closed has stacks")
	}
}

// TestTheHistorysFindingsAreChecks, and a history that cannot be read takes no
// other check away.
func TestTheHistorysFindingsAreChecks(t *testing.T) {
	fakeHostReads(t, map[string]string{"/var/run/reboot-required": ""}, nil)
	m := checkModule(sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{}}, nil, nil)
	m.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	m.memoryFindings = func(context.Context) ([]memory.Finding, error) {
		return []memory.Finding{{ID: "memory-near", Detail: "core"}, {ID: "memory-killed", Alert: true, Detail: "gate"}}, nil
	}
	got, err := m.checks(context.Background(), struct{}{})
	want := []Check{{ID: "memory-killed", Severity: alert, Detail: "gate"}, {ID: "reboot-required", Severity: notice}, {ID: "memory-near", Severity: notice, Detail: "core"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	m.memoryFindings = func(context.Context) ([]memory.Finding, error) { return nil, errors.New("the store is away") }
	if got, err := m.checks(context.Background(), struct{}{}); err != nil || len(got) != 1 {
		t.Errorf("without the history: %+v, %v", got, err)
	}
}
