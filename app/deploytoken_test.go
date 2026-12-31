package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/services"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// deployCore is the users, the stacks and the HTTPS API on one real store: ada
// and eve are admins, vera a viewer; the stacks shop and blog are applied, and
// a deploy of either ends at once, for want of a host.
type deployCore struct {
	t    *testing.T
	st   *store.Store
	am   *auth.Module
	svcs *services.Module
	api  *apiModule
	aud  *fakeAudit
	ids  map[string]int64
}

func newDeployCore(t *testing.T) *deployCore {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Engine: dao.DialectSQLite, Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatal(err)
	}
	cheap := keyslot.Params{Time: 1, MemKiB: 64, Threads: 1}
	f := &deployCore{t: t, st: st, aud: &fakeAudit{}, ids: map[string]int64{}}
	// In this order: the first user of a store is its root, who is never demoted.
	for _, who := range []struct {
		name string
		role auth.Role
	}{{"ada", auth.RoleAdmin}, {"eve", auth.RoleAdmin}, {"vera", auth.RoleViewer}} {
		name, role := who.name, who.role
		var slot *keyslot.PassphraseSlot
		verifier := "v"
		if role == auth.RoleAdmin {
			mk, _ := keyslot.NewMasterKey()
			sl, err := keyslot.SealPassphrase(mk, goodPass, cheap)
			if err != nil {
				t.Fatal(err)
			}
			slot, verifier = &sl, ""
		}
		u, err := st.Users().AddUser(ctx, name, role, slot, verifier, false)
		if err != nil {
			t.Fatal(err)
		}
		f.ids[name] = u.ID
	}
	if f.am, err = auth.New(st.Users(), st, st, &keyslot.Vault{}, nil, cheap); err != nil {
		t.Fatal(err)
	}
	f.svcs = services.NewModule(st.Services(), notRoot{})
	f.svcs.SetLimits(f.am)
	t.Cleanup(func() { f.svcs.DeploysEnd(); _ = st.Close() })
	f.stack("shop")
	f.stack("blog")
	f.api = &apiModule{st: &fakeSettings{m: map[string]string{}}, auth: f.am, aud: f.aud, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		covered: func(context.Context, string) (bool, error) { return true, nil }, taken: func(string) bool { return false }, changed: func() {}}
	if err := f.api.serve(f.svcs, f.am, f.api); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *deployCore) stack(name string) {
	f.t.Helper()
	ctx, sv := context.Background(), f.st.Services()
	if err := sv.Accept(ctx, name, true, nil, services.Pending{}); err != nil {
		f.t.Fatal(err)
	}
	if err := sv.SetApplied(ctx, name, services.Applied{Units: []services.UnitFile{{Path: name + "-web.container", Kind: services.KindContainer, Service: "web", Image: "example.com/web:1", Digest: "sha256:" + strings.Repeat("a", 64)}}}); err != nil {
		f.t.Fatal(err)
	}
}

// verb calls a verb as the control socket does: the caller admitted by its
// contract, then the verb run.
func (f *deployCore) verb(principal, name string, param, out any) error {
	f.t.Helper()
	for _, m := range []module.Module{f.svcs, f.am} {
		for _, v := range m.Verbs() {
			if v.Verb != name {
				continue
			}
			ctx := context.Background()
			if _, err := f.am.Authorize(ctx, principal, time.Time{}, v.Contract); err != nil {
				return err
			}
			res, err := v.Call(module.WithPrincipal(ctx, principal), []any{param})
			if err == nil && out != nil {
				err = module.Decode(res, out)
			}
			return err
		}
	}
	f.t.Fatalf("no verb %s", name)
	return nil
}

// token is a deployer's token of stack, made by owner; its principal too.
func (f *deployCore) token(owner, stack string) (secret, principal string) {
	f.t.Helper()
	var nt auth.NewToken
	if err := f.verb(userPrincipal(f.ids[owner]), "auth.token.create", auth.TokenAsk{Name: "ci", Role: auth.RoleDeployer, Stack: stack, Passphrase: goodPass}, &nt); err != nil {
		f.t.Fatal(err)
	}
	p, err := f.am.APIToken(context.Background(), nt.Token, "test")
	if err != nil {
		f.t.Fatal(err)
	}
	return nt.Token, p
}

func (f *deployCore) call(token, verb, name string) hostgate.APIAnswer {
	f.t.Helper()
	b, _ := json.Marshal(map[string]string{"name": name})
	a, err := f.api.call(context.Background(), hostgate.APIAsk{Verb: verb, Param: b, Token: token, Client: "203.0.113.9", RequestID: "r1"})
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func TestATokenOfOneStackDeploysItAndNothingElse(t *testing.T) {
	f := newDeployCore(t)
	secret, principal := f.token("ada", "shop")

	// Its own stack, by both ways in.
	a := f.call(secret, "services.deploy", "shop")
	var d services.DeployView
	if a.Error != nil || json.Unmarshal(a.Result, &d) != nil || d.Outcome != services.DeployRunning || d.ID == "" {
		t.Fatalf("a deploy of its stack = %+v, %+v", a.Error, d)
	}
	f.svcs.DeploysEnd()
	if a := f.call(secret, "services.deploy.get", "shop"); a.Error != nil || !strings.Contains(string(a.Result), d.ID) {
		t.Fatalf("how it ended = %+v, %s", a.Error, a.Result)
	}
	if err := f.verb(principal, "services.deploy", services.DeployAsk{Ref: services.Ref{Name: "shop"}}, nil); err != nil {
		t.Fatalf("over the socket: %v", err)
	}
	f.svcs.DeploysEnd()

	// Another stack, a name no stack has and a name none can have: one answer,
	// the role's refusal.
	var first *hostgate.APIError
	for _, verb := range []string{"services.deploy", "services.deploy.get"} {
		for _, name := range []string{"blog", "nothing", "Not A Name", ""} {
			a := f.call(secret, verb, name)
			if kindOf(a) != hostgate.APIForbidden || a.Error.Name != "auth.forbidden" {
				t.Errorf("%s %q = %+v; want the role's refusal", verb, name, a.Error)
				continue
			}
			if first == nil {
				first = a.Error
			} else if *first != *a.Error {
				t.Errorf("%s %q answers %+v, the first %+v", verb, name, a.Error, first)
			}
			if e := f.aud.all(); len(e) == 0 || !strings.Contains(e[len(e)-1], verb) || !strings.Contains(e[len(e)-1], "auth.forbidden") {
				t.Errorf("%s %q is not on the audit log as a refusal: %q", verb, name, e)
			}
			if err := f.verb(principal, verb, services.Ref{Name: name}, nil); !errors.Is(err, auth.ErrForbidden) {
				t.Errorf("%s %q over the socket = %v", verb, name, err)
			}
		}
	}

	// Every other verb there is, those every signed-in caller has among them.
	for _, m := range contractModules() {
		if m.Name() == "link" {
			continue
		}
		for _, v := range m.Verbs() {
			if v.Verb == "services.deploy" || v.Verb == "services.deploy.get" || v.Open || v.Login {
				continue
			}
			if _, err := f.am.Authorize(context.Background(), principal, time.Time{}, v.Contract); !errors.Is(err, auth.ErrForbidden) {
				t.Errorf("%s = %v; want refused", v.Verb, err)
			}
		}
	}
	// What the API says it may call is those two.
	a = f.call(secret, apiContracts, "")
	var cs []module.Contract
	if err := json.Unmarshal(a.Result, &cs); err != nil || len(cs) != 2 {
		t.Errorf("its contracts = %+v, %v", cs, err)
	}
	// A person's calls, and a wider token's, are held to no stack.
	for _, name := range []string{"shop", "blog"} {
		if err := f.verb(userPrincipal(f.ids["ada"]), "services.deploy", services.DeployAsk{Ref: services.Ref{Name: name}}, nil); err != nil {
			t.Errorf("an admin's deploy of %s = %v", name, err)
		}
	}
	if err := f.verb(userPrincipal(f.ids["vera"]), "services.deploy.get", services.Ref{Name: "shop"}, nil); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("a viewer's = %v", err)
	}
}

func TestATokenOfOneStackEndsWithItsOwnerAndItsStack(t *testing.T) {
	ctx := context.Background()
	refused := func(t *testing.T, f *deployCore, secret, principal string) {
		t.Helper()
		for _, verb := range []string{"services.deploy", "services.deploy.get"} {
			if k := kindOf(f.call(secret, verb, "shop")); k != hostgate.APIForbidden && k != hostgate.APIToken {
				t.Errorf("%s over HTTPS = %q; want refused", verb, k)
			}
			if err := f.verb(principal, verb, services.Ref{Name: "shop"}, nil); !errors.Is(err, auth.ErrForbidden) && !errors.Is(err, auth.ErrExpired) {
				t.Errorf("%s over the socket = %v; want refused", verb, err)
			}
		}
		// Not a reader of anything either.
		if k := kindOf(f.call(secret, "services.list", "")); k != hostgate.APIForbidden && k != hostgate.APIToken {
			t.Errorf("services.list = %q", k)
		}
	}
	for what, end := range map[string]func(f *deployCore, id int64) error{
		"its owner made a viewer": func(f *deployCore, _ int64) error {
			return f.st.Users().SetLogin(ctx, f.ids["eve"], auth.RoleViewer, nil, "v", false)
		},
		"its owner disabled": func(f *deployCore, _ int64) error { return f.st.Users().SetDisabled(ctx, f.ids["eve"], true) },
		"revoked":            func(f *deployCore, id int64) error { return f.st.Users().RevokeToken(ctx, id) },
		"its stack removed":  func(f *deployCore, _ int64) error { return f.st.Services().Remove(ctx, "shop") },
		"its stack removed and another added": func(f *deployCore, _ int64) error {
			if err := f.st.Services().Remove(ctx, "shop"); err != nil {
				return err
			}
			f.stack("shop")
			return nil
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newDeployCore(t)
			secret, principal := f.token("eve", "shop")
			list, err := f.st.Users().Tokens(ctx, f.ids["eve"])
			if err != nil || len(list) != 1 || list[0].Stack != "shop" {
				t.Fatalf("eve's tokens = %+v, %v", list, err)
			}
			if err := end(f, list[0].ID); err != nil {
				t.Fatal(err)
			}
			refused(t, f, secret, principal)
			if left, err := f.st.Services().Deploying(ctx); err != nil || len(left) != 0 {
				t.Errorf("a deploy was admitted: %+v, %v", left, err)
			}
		})
	}
}

// TestALimitIsReadWhereTheStackIs: a call admitted before its stack was
// removed and another added is refused by the row it finds.
func TestALimitIsReadWhereTheStackIs(t *testing.T) {
	f := newDeployCore(t)
	ctx := context.Background()
	_, principal := f.token("ada", "shop")
	v := find(t, f.svcs, "services.deploy")
	if _, err := f.am.Authorize(ctx, principal, time.Time{}, v.Contract); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Services().Remove(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	f.stack("shop")
	if _, err := v.Call(module.WithPrincipal(ctx, principal), []any{services.Ref{Name: "shop"}}); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("a deploy of the stack made again = %v", err)
	}
	// No caller to be read is limited to nothing.
	if _, err := v.Call(ctx, []any{services.Ref{Name: "shop"}}); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("a call with no caller = %v", err)
	}
}

func find(t *testing.T, m module.Module, name string) module.Verb {
	t.Helper()
	for _, v := range m.Verbs() {
		if v.Verb == name {
			return v
		}
	}
	t.Fatalf("no verb %s", name)
	return module.Verb{}
}

func TestWhatATokenOfOneStackIsMadeOf(t *testing.T) {
	f := newDeployCore(t)
	ada := userPrincipal(f.ids["ada"])
	for what, c := range map[string]struct {
		ask  auth.TokenAsk
		want error
	}{
		"a deployer with no stack":             {auth.TokenAsk{Role: auth.RoleDeployer}, auth.ErrBadTokenAsk},
		"an operator with a stack":             {auth.TokenAsk{Role: auth.RoleOperator, Stack: "shop"}, auth.ErrBadTokenAsk},
		"a stack and no role":                  {auth.TokenAsk{Stack: "shop"}, auth.ErrBadTokenAsk},
		"a deployer of a stack that is not":    {auth.TokenAsk{Role: auth.RoleDeployer, Stack: "nothing"}, auth.ErrNoStack},
		"a deployer with the wrong passphrase": {auth.TokenAsk{Role: auth.RoleDeployer, Stack: "shop", Passphrase: "another one of these"}, auth.ErrBadLogin},
	} {
		c.ask.Name = "x"
		if c.ask.Passphrase == "" {
			c.ask.Passphrase = goodPass
		}
		if err := f.verb(ada, "auth.token.create", c.ask, nil); !errors.Is(err, c.want) {
			t.Errorf("%s = %v; want %v", what, err, c.want)
		}
	}
	if err := f.st.Services().SetState(context.Background(), "shop", services.Removing); err != nil {
		t.Fatal(err)
	}
	if err := f.verb(ada, "auth.token.create", auth.TokenAsk{Name: "x", Role: auth.RoleDeployer, Stack: "shop", Passphrase: goodPass}, nil); !errors.Is(err, auth.ErrNoStack) {
		t.Errorf("a token of a stack that is being removed = %v", err)
	}
	// It is no user's role.
	if err := f.verb(ada, "auth.user.add", auth.UserAsk{Name: "bot", Role: auth.RoleDeployer, Passphrase: "a reset passphrase here"}, nil); !errors.Is(err, auth.ErrBadRole) {
		t.Errorf("a user of the role = %v", err)
	}
	if err := f.verb(ada, "auth.user.role", auth.UserAsk{Name: "vera", Role: auth.RoleDeployer, Passphrase: "a reset passphrase here"}, nil); !errors.Is(err, auth.ErrBadRole) {
		t.Errorf("a user changed to it = %v", err)
	}
	// A stack says how many tokens go with it.
	_, _ = f.token("ada", "blog")
	_, _ = f.token("eve", "blog")
	svc, err := f.st.Services().Get(context.Background(), "blog")
	if err != nil || svc.Tokens != 2 {
		t.Errorf("blog's tokens = %d, %v", svc.Tokens, err)
	}
}

func userPrincipal(id int64) string { return "user:" + strconv.FormatInt(id, 10) }
