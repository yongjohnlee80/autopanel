package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/auth/totp"
	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/gate"
	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

const (
	webHost   = "web.example.com"
	adminHost = "admin.example.com"
	webOrigin = "https://" + webHost
	goodPass  = "the right passphrase"
)

// appUsers signs people in from a store's users, by a passphrase every one of
// them shares, and authorises by their role in the store.
type appUsers struct {
	st     *store.Store
	mu     sync.Mutex
	logins []string // the names a sign-in was checked for
	busy   bool
}

func (u *appUsers) BrowserLogin(ctx context.Context, p auth.Login, host, _ string) (auth.User, error) {
	u.mu.Lock()
	u.logins = append(u.logins, p.User)
	busy := u.busy
	u.mu.Unlock()
	if busy {
		return auth.User{}, auth.ErrBusy
	}
	usr, err := u.st.Users().User(ctx, p.User)
	if err != nil || p.Passphrase != goodPass || auth.Refuses(host, usr) != "" {
		return auth.User{}, auth.ErrBadLogin
	}
	if p.Code == "locked" {
		return auth.User{}, auth.ErrThrottled
	}
	return usr, nil
}

func (u *appUsers) UserByID(ctx context.Context, id int64) (auth.User, error) {
	return u.st.Users().UserByID(ctx, id)
}

func (u *appUsers) APIToken(context.Context, string, string) (string, error) {
	return "", auth.ErrBadLogin
}

func (u *appUsers) Authorize(ctx context.Context, principal string, _ time.Time, c module.Contract) (string, error) {
	id, _ := strconv.ParseInt(strings.TrimPrefix(principal, "user:"), 10, 64)
	usr, err := u.st.Users().UserByID(ctx, id)
	if err != nil {
		return "", auth.ErrExpired
	}
	if !auth.Allows(usr.Role, c) {
		return usr.Name, auth.ErrForbidden
	}
	return usr.Name, nil
}

// sessionTestVerbs are session verbs of each kind the core must tell apart.
type sessionTestVerbs struct {
	mu  sync.Mutex
	ran []string
}

func (*sessionTestVerbs) Name() string { return "s" }
func (*sessionTestVerbs) Errors() []module.PublicError {
	return []module.PublicError{{Err: auth.ErrMustChange, Code: -32164, Name: "auth.must_change", Message: "change your passphrase first"}}
}

func (v *sessionTestVerbs) note(name string) {
	v.mu.Lock()
	v.ran = append(v.ran, name)
	v.mu.Unlock()
}

func (v *sessionTestVerbs) Verbs() []module.Verb {
	return []module.Verb{
		module.Handle(module.Contract{Verb: "mail.s.read", Area: "mail", Session: true, App: true, Discloses: module.Plain},
			func(context.Context, struct{}) (string, error) { v.note("read"); return "mine", nil }),
		module.Handle(module.Contract{Verb: "mail.s.change", Area: "mail", Session: true, App: true, Mutates: true, Privileged: true},
			func(context.Context, struct{}) (string, error) { v.note("change"); return "done", nil }),
		module.Handle(module.Contract{Verb: "mail.s.both", Area: "mail", Session: true, App: true, Public: true, Discloses: module.Plain},
			func(context.Context, struct{}) (string, error) { v.note("both"); return "either", nil }),
		// Of an area every role reads, and for the admin host all the same.
		module.Handle(module.Contract{Verb: "mail.s.admin", Area: "mail", Session: true, Discloses: module.Plain},
			func(context.Context, struct{}) (string, error) {
				v.note("mail admin")
				return "the admin application's", nil
			}),
		module.Handle(module.Contract{Verb: "sys.s.admin", Area: "sys.admin", Session: true, Discloses: module.Plain},
			func(context.Context, struct{}) (string, error) { v.note("admin"); return "the admin's", nil }),
		module.Handle(module.Contract{Verb: "auth.passphrase.change", Area: "auth", Session: true, App: true, Mutates: true},
			func(context.Context, struct{}) (string, error) { v.note("passphrase"); return "", nil }),
	}
}

type appFixture struct {
	m     *apiModule
	st    *store.Store
	users *appUsers
	verbs *sessionTestVerbs
	aud   *fakeAudit
	ids   map[string]int64
}

func newAppCore(t *testing.T) *appFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Engine: dao.DialectSQLite, Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &appFixture{st: st, users: &appUsers{st: st}, verbs: &sessionTestVerbs{}, aud: &fakeAudit{}, ids: map[string]int64{}}
	for _, p := range []struct {
		name string
		role auth.Role
	}{{"ada", auth.RoleAdmin}, {"vera", auth.RoleViewer}, {"neo", auth.RoleOperator}} {
		var slot *keyslot.PassphraseSlot
		verifier := "v"
		if p.role == auth.RoleAdmin {
			mk, _ := keyslot.NewMasterKey()
			sl, err := keyslot.SealPassphrase(mk, goodPass, keyslot.Params{Time: 1, MemKiB: 64, Threads: 1})
			if err != nil {
				t.Fatal(err)
			}
			slot, verifier = &sl, ""
		}
		u, err := st.Users().AddUser(ctx, p.name, p.role, slot, verifier, false)
		if err != nil {
			t.Fatal(err)
		}
		f.ids[p.name] = u.ID
		if p.role != auth.RoleViewer {
			f.enrol(t, p.name, auth.TOTPTerminal) // the admin host takes no one without
		}
	}
	settings := &fakeSettings{m: map[string]string{appHostSetting: webHost, adminHostSetting: adminHost, adminAllowSetting: "198.51.100.0/24 203.0.113.0/24"}}
	f.m = &apiModule{st: settings, auth: f.users, logins: f.users, sessions: auth.NewSessions(st.Sessions()), aud: f.aud,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		covered: func(_ context.Context, h string) (bool, error) { return gate.Under(h, "example.com"), nil },
		taken:   func(h string) bool { return h == "mail.example.com" || h == "blog.example.com" },
		changed: func() {}}
	if err := f.m.load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.m.serve(f.verbs, f.m); err != nil {
		t.Fatal(err)
	}
	return f
}

// enrol gives a user of the store a second factor, enrolled by, as the auth
// module does once a code of it was verified.
func (f *appFixture) enrol(t *testing.T, name, by string) {
	t.Helper()
	ctx, v := context.Background(), &keyslot.Vault{}
	mk, _ := keyslot.NewMasterKey()
	if err := v.Unlock(mk); err != nil {
		t.Fatal(err)
	}
	u := f.user(t, name)
	_, pending := auth.FactorSecrets(u.ID)
	if err := f.st.PutUserSecret(ctx, v, u.ID, pending, []byte("the seed of "+name)); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.st.Users().ConfirmTOTP(ctx, v, u.ID, u.TOTPGen, by, 0, []byte("the seed of "+name), nil); !ok || err != nil {
		t.Fatalf("enrolling %s: %v, %v", name, ok, err)
	}
}

func (f *appFixture) drop(t *testing.T, name string) {
	t.Helper()
	u := f.user(t, name)
	if ok, err := f.st.Users().DropTOTP(context.Background(), u.ID, u.TOTPGen); !ok || err != nil {
		t.Fatalf("dropping the factor of %s: %v, %v", name, ok, err)
	}
}

func (f *appFixture) user(t *testing.T, name string) auth.User {
	t.Helper()
	u, err := f.st.Users().User(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// onAdminHost is a session's call on the admin host, with the page's origin.
func (f *appFixture) onAdminHost(t *testing.T, cookie, csrf, verb string) hostgate.APIAnswer {
	t.Helper()
	return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf, Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST"})
}

// signIn opens a session on the app host as name, with the page's origin.
func (f *appFixture) signIn(t *testing.T, kind, name string) (cookie, csrf string) {
	t.Helper()
	host := webHost
	if kind == hostgate.HostAdmin {
		host = adminHost
	}
	a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionOpen, Host: kind, Authority: host, Origin: "https://" + host, FetchSite: "same-origin",
		Param: []byte(`{"name":"` + name + `","passphrase":"` + goodPass + `","code":""}`)})
	if a.Error != nil || a.Cookie == "" {
		t.Fatalf("signing %s in: %+v", name, a.Error)
	}
	var o SessionOpened
	if err := json.Unmarshal(a.Result, &o); err != nil || o.CSRF == "" {
		t.Fatalf("the sign-in's answer: %s", a.Result)
	}
	if o.User.ID != f.ids[name] {
		t.Fatalf("the sign-in says that %s is account %d, not %d", name, o.User.ID, f.ids[name])
	}
	return a.Cookie, o.CSRF
}

func (f *appFixture) session(t *testing.T, ask hostgate.SessionAsk) hostgate.SessionAnswer {
	t.Helper()
	if ask.Method == "" {
		ask.Method = "POST"
	}
	ask.Client, ask.RequestID = "203.0.113.9", "r1"
	a, err := f.m.session(context.Background(), ask)
	if err != nil {
		t.Fatalf("link.session itself failed: %v", err)
	}
	return a
}

// callAs is a session's call with the page's origin and its token.
func (f *appFixture) callAs(t *testing.T, cookie, csrf, verb string) hostgate.APIAnswer {
	t.Helper()
	return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostApp, Authority: webHost, Session: cookie, CSRF: csrf, Origin: webOrigin, FetchSite: "same-origin", Method: "POST"})
}

func (f *appFixture) ask(t *testing.T, ask hostgate.APIAsk) hostgate.APIAnswer {
	t.Helper()
	ask.Client, ask.RequestID = "203.0.113.9", "r2"
	a, err := f.m.call(context.Background(), ask)
	if err != nil {
		t.Fatalf("link.api itself failed: %v", err)
	}
	return a
}

func (f *appFixture) ran() []string {
	f.verbs.mu.Lock()
	defer f.verbs.mu.Unlock()
	return append([]string{}, f.verbs.ran...)
}

// TestTheAppHostsAreSetOnlyWhereTheyCanBeServed: each under a registered
// domain, held by nothing else, the two apart; the sources are prefixes.
func TestTheAppHostsAreSetOnlyWhereTheyCanBeServed(t *testing.T) {
	f := newAPICore(t)
	ctx := context.Background()
	if f.m.forApps() != nil {
		t.Fatal("the applications are on before they were set")
	}
	if _, err := f.m.set(ctx, APISettings{Host: "api.example.com"}); err != nil {
		t.Fatal(err)
	}
	bumps := f.bumps
	for _, c := range []struct {
		ask  AppSettings
		want error
	}{
		{AppSettings{Host: "web.other.net"}, gate.ErrNoDomain},
		{AppSettings{AdminHost: "mail.example.com"}, errAppHostTaken},
		{AppSettings{Host: "api.example.com"}, errAppHostTaken},
		{AppSettings{Host: "web.example.com", AdminHost: "WEB.example.com"}, errAppSameHost},
		{AppSettings{Host: "web.example.com", DavHost: "web.example.com"}, errAppSameHost},
		{AppSettings{AdminHost: "admin.example.com", DavHost: "admin.example.com"}, errAppSameHost},
		{AppSettings{DavHost: "mail.example.com"}, errAppHostTaken},
		{AppSettings{DavHost: "files.example.com", DavAllow: []string{"10.0.0.0/33"}}, errAPIAllow},
		{AppSettings{Host: "web.example.com", Allow: []string{"everyone"}}, errAPIAllow},
		{AppSettings{AdminHost: "admin.example.com", AdminAllow: []string{"10.0.0.0/33"}}, errAPIAllow},
		{AppSettings{Host: "bad host"}, gate.ErrBadHost},
	} {
		if _, err := f.m.appSet(ctx, c.ask); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v; want %v", c.ask, err, c.want)
		}
	}
	if f.bumps != bumps || f.m.forApps() != nil {
		t.Fatal("a refused setting changed something")
	}
	hosted := -1 // the hosts that were on as the serving process was looked at
	f.m.hosted = func(context.Context) { hosted = len(f.m.appHosts()) }
	defer func() {
		if hosted != 0 {
			t.Errorf("after the hosts were turned off, the serving process was looked at with %d of them on", hosted)
		}
	}()
	got, err := f.m.appSet(ctx, AppSettings{Host: " Web.Example.com", AdminHost: "admin.example.com", AdminAllow: []string{"198.51.100.7/24"}})
	if hosted != 2 {
		t.Errorf("after the hosts were set, the serving process was looked at with %d of them on, want 2", hosted)
	}
	if err != nil || got.Host != webHost || got.AdminHost != adminHost || got.AdminAllow[0] != "198.51.100.0/24" || len(got.Allow) != 0 {
		t.Fatalf("a good setting: %+v, %v", got, err)
	}
	if f.bumps != bumps+1 || !f.m.IsHost(webHost) || !f.m.IsHost(adminHost) || len(f.m.hosts()) != 3 {
		t.Fatalf("after the setting: %d bumps, hosts %v", f.bumps, f.m.hosts())
	}
	if g := f.m.forApps(); g == nil || g.Host != webHost || g.AdminHost != adminHost || len(g.AdminAllow) != 1 {
		t.Fatalf("what the gate is sent: %+v", g)
	}
	if _, err := f.m.set(ctx, APISettings{Host: webHost}); !errors.Is(err, errAPIHostTaken) {
		t.Fatalf("the API on the app host: %v", err)
	}
	again := &apiModule{st: f.st}
	if err := again.load(ctx); err != nil || again.appHostOf(hostgate.HostAdmin) != adminHost || len(again.app.AdminAllow) != 1 {
		t.Fatalf("read back at the next start: %+v %v", again.app, err)
	}
	// A change that fails at any of its writes leaves every host as it was,
	// also after the next start: never the new sources under an old name.
	was := AppSettings{AdminHost: adminHost, AdminAllow: []string{"198.51.100.0/24"}, DavHost: "files.example.com", DavAllow: []string{"192.0.2.0/24"}}
	for failAt := 1; failAt <= 6; failAt++ {
		fs := &failingSettings{fakeSettings: &fakeSettings{m: map[string]string{}}}
		half := &apiModule{st: fs, covered: f.m.covered, taken: f.m.taken, changed: func() {}}
		if _, err := half.appSet(ctx, was); err != nil {
			t.Fatal(err)
		}
		fs.writes, fs.failAt = 0, failAt
		if _, err := half.appSet(ctx, AppSettings{Host: webHost, AdminHost: "other.example.com", DavHost: "drive.example.com"}); err == nil {
			t.Fatalf("a write that failed at %d was not reported", failAt)
		}
		next := &apiModule{st: fs}
		if err := next.load(ctx); err != nil {
			t.Fatal(err)
		}
		for when, m := range map[string]*apiModule{"now": half, "after the next start": next} {
			if a := m.app; a.Host != "" || a.AdminHost != was.AdminHost || a.DavHost != was.DavHost || !slices.Equal(a.AdminAllow, was.AdminAllow) || !slices.Equal(a.DavAllow, was.DavAllow) ||
				m.reachable(hostgate.HostDevices, "203.0.113.9") || !m.reachable(hostgate.HostDevices, "192.0.2.9") {
				t.Fatalf("failed at %d, %s: %+v", failAt, when, a)
			}
		}
	}
	if _, err := f.m.appSet(ctx, AppSettings{}); err != nil || f.m.forApps() != nil {
		t.Fatalf("turning both off: %v", err)
	}
}

// TestAnOlderCallerLeavesTheDevicesHost: a sys.app.set that names neither of
// its fields leaves it as it is; one is changed without the other; and an
// empty name turns it off.
func TestAnOlderCallerLeavesTheDevicesHost(t *testing.T) {
	f := newAppCore(t)
	ctx := context.Background()
	for _, c := range []struct {
		what, param, host string
		allow             []string
	}{
		{"turned on", `{"host":"web.example.com","dav_host":"files.example.com","dav_allow":["192.0.2.0/24"]}`, "files.example.com", []string{"192.0.2.0/24"}},
		{"the four older fields", `{"host":"web.example.com","allow":[],"admin_host":"admin.example.com","admin_allow":["198.51.100.0/24"]}`, "files.example.com", []string{"192.0.2.0/24"}},
		{"another name", `{"host":"web.example.com","dav_host":"drive.example.com"}`, "drive.example.com", []string{"192.0.2.0/24"}},
		{"any address", `{"host":"web.example.com","dav_allow":[]}`, "drive.example.com", nil},
		{"turned off", `{"host":"web.example.com","dav_host":""}`, "", nil},
		{"left off", `{"host":"web.example.com"}`, "", nil},
	} {
		var p AppAsk
		if err := json.Unmarshal([]byte(c.param), &p); err != nil {
			t.Fatal(err)
		}
		got, err := f.m.appAsk(ctx, p)
		if err != nil || got.Host != webHost || got.DavHost != c.host || !slices.Equal(got.DavAllow, c.allow) {
			t.Fatalf("%s: %+v, %v", c.what, got, err)
		}
	}
}

// TestASignIn: from the host's own page only; one answer for every failure;
// a session id planted before it is not the session after it.
func TestASignIn(t *testing.T) {
	f := newAppCore(t)
	good := hostgate.SessionAsk{Op: hostgate.SessionOpen, Host: hostgate.HostApp, Authority: webHost, Origin: webOrigin, FetchSite: "same-origin",
		Param: []byte(`{"name":"vera","passphrase":"` + goodPass + `","code":""}`)}
	for name, mod := range map[string]func(*hostgate.SessionAsk){
		"no origin":         func(a *hostgate.SessionAsk) { a.Origin = "" },
		"another origin":    func(a *hostgate.SessionAsk) { a.Origin = "https://evil.example.net" },
		"plain http":        func(a *hostgate.SessionAsk) { a.Origin = "http://" + webHost },
		"cross-site":        func(a *hostgate.SessionAsk) { a.FetchSite = "cross-site" },
		"same-site":         func(a *hostgate.SessionAsk) { a.FetchSite = "same-site" },
		"another authority": func(a *hostgate.SessionAsk) { a.Authority, a.Origin = "evil.example.net", "https://evil.example.net" },
	} {
		ask := good
		mod(&ask)
		if a := f.session(t, ask); a.Error == nil || a.Error.Name != "app.cross_origin" || a.Cookie != "" {
			t.Errorf("%s: %+v", name, a.Error)
		}
	}
	if len(f.users.logins) != 0 {
		t.Fatalf("a sign-in from another page cost a check: %v", f.users.logins)
	}
	var first *hostgate.APIError
	for _, body := range []string{`{"name":"vera","passphrase":"wrong","code":""}`, `{"name":"nobody","passphrase":"` + goodPass + `"}`,
		`{"name":"vera","passphrase":"` + goodPass + `","code":"locked"}`} {
		ask := good
		ask.Param = []byte(body)
		a := f.session(t, ask)
		if a.Error == nil || a.Error.Kind != hostgate.APIToken || a.Cookie != "" {
			t.Fatalf("%s: %+v", body, a.Error)
		}
		if first == nil {
			first = a.Error
		} else if *a.Error != *first {
			t.Fatalf("%s answers %+v, another failure %+v", body, a.Error, first)
		}
	}
	f.users.busy = true
	if a := f.session(t, good); a.Error == nil || a.Error.Kind != hostgate.APIBusy {
		t.Fatalf("too many waiting: %+v", a.Error)
	}
	f.users.busy = false
	// with the port the page was served on
	ask := good
	ask.Authority, ask.Origin = webHost+":8443", webOrigin+":8443"
	if a := f.session(t, ask); a.Error != nil {
		t.Fatalf("a page on another port: %+v", a.Error)
	}
	planted, _ := f.signIn(t, hostgate.HostApp, "vera")
	ask = good
	ask.Session = planted
	a := f.session(t, ask)
	if a.Error != nil || a.Cookie == "" || a.Cookie == planted {
		t.Fatalf("a sign-in with an id already set: %+v", a.Error)
	}
	if _, err := f.m.sessions.Resolve(context.Background(), planted, hostgate.HostApp); !errors.Is(err, auth.ErrNoSession) {
		t.Fatal("the id set before the sign-in outlived it (fixation)")
	}
	var o SessionOpened
	_ = json.Unmarshal(a.Result, &o)
	if o.User.Name != "vera" || o.User.Role != auth.RoleViewer || o.ExpiresAt == 0 || o.IdleFor != 1800 || strings.Contains(string(a.Result), a.Cookie) {
		t.Fatalf("the answer: %s", a.Result)
	}
	if !strings.Contains(strings.Join(f.aud.all(), "\n"), "vera (browser 203.0.113.9) | auth.session.open | app | session ") {
		t.Fatalf("the sign-in is not on record: %v", f.aud.all())
	}
}

// TestTheAdminHostIsTheAdminsAndOperators: a viewer cannot sign in there, and
// a session of one host is none on the other.
func TestTheAdminHostIsTheAdminsAndOperators(t *testing.T) {
	f := newAppCore(t)
	a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionOpen, Host: hostgate.HostAdmin, Authority: adminHost, Origin: "https://" + adminHost,
		Param: []byte(`{"name":"vera","passphrase":"` + goodPass + `"}`)})
	if a.Error == nil || a.Error.Name != "auth.bad_login" || a.Cookie != "" {
		t.Fatalf("a viewer on the admin host: %+v", a.Error)
	}
	op, _ := f.signIn(t, hostgate.HostAdmin, "neo")
	web, _ := f.signIn(t, hostgate.HostApp, "ada")
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostApp, Session: op, Method: "GET"}); a.Error == nil || !a.Clear {
		t.Fatalf("an admin host's session on the app host: %+v", a.Error)
	}
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostAdmin, Session: web, Method: "GET"}); a.Error == nil {
		t.Fatalf("an app host's session on the admin host: %+v", a.Error)
	}
	// demoted, the operator's session is none on the admin host
	if err := f.st.Users().SetLogin(context.Background(), f.ids["neo"], auth.RoleViewer, nil, "v", false); err != nil {
		t.Fatal(err)
	}
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostAdmin, Session: op, Method: "GET"}); a.Error == nil {
		t.Fatal("a demoted operator keeps the admin host")
	}
}

// TestTheCoreChecksTheAdminHostsSourcesAgain: the gate's word for the
// address, the core's own check of it.
func TestTheCoreChecksTheAdminHostsSourcesAgain(t *testing.T) {
	f := newAppCore(t)
	op, csrf := f.signIn(t, hostgate.HostAdmin, "ada")
	ask := hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostAdmin, Session: op, Method: "GET", Client: "192.0.2.1"}
	if a, _ := f.m.session(context.Background(), ask); a.Error == nil || a.Error.Name != "app.not_allowed" {
		t.Fatalf("the admin host from outside its sources: %+v", a.Error)
	}
	call := hostgate.APIAsk{Verb: "sys.s.admin", Host: hostgate.HostAdmin, Authority: adminHost, Session: op, CSRF: csrf, Origin: "https://" + adminHost, Client: "192.0.2.1"}
	if a, _ := f.m.call(context.Background(), call); kindOf(a) != hostgate.APIForbidden || a.Error.Name != "app.not_allowed" {
		t.Fatalf("a call from outside: %+v", a.Error)
	}
	call.Client = "203.0.113.200"
	if a, _ := f.m.call(context.Background(), call); a.Error != nil {
		t.Fatalf("a call from inside: %+v", a.Error)
	}
	f.m.mu.Lock()
	f.m.app.AdminAllow = nil
	f.m.mu.Unlock()
	if a, _ := f.m.call(context.Background(), call); kindOf(a) != hostgate.APIForbidden {
		t.Fatalf("with no sources at all: %+v", a.Error)
	}
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostApp, Method: "GET"}); a.Error.Name == "app.not_allowed" {
		t.Fatal("the app host's empty list keeps people out")
	}
}

// TestASessionIsToldItsApplications: those the person has, on the app host
// alone; one that can't be read is left out, and none is an empty list.
func TestASessionIsToldItsApplications(t *testing.T) {
	f := newAppCore(t)
	told := func(kind, name string) (opened, state string) {
		t.Helper()
		host := webHost
		if kind == hostgate.HostAdmin {
			host = adminHost
		}
		a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionOpen, Host: kind, Authority: host, Origin: "https://" + host, FetchSite: "same-origin",
			Param: []byte(`{"name":"` + name + `","passphrase":"` + goodPass + `"}`)})
		b := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: kind, Session: a.Cookie, Method: "GET"})
		var o, s struct {
			Apps json.RawMessage `json:"apps"`
		}
		if json.Unmarshal(a.Result, &o) != nil || json.Unmarshal(b.Result, &s) != nil {
			t.Fatalf("%s %s: %s %s", kind, name, a.Result, b.Result)
		}
		return string(o.Apps), string(s.Apps)
	}
	is := func(what, kind, name, want string) {
		t.Helper()
		if o, s := told(kind, name); o != want || s != want {
			t.Errorf("%s: the sign-in says %s and the session %s, not %s", what, o, s, want)
		}
	}
	is("no application", hostgate.HostApp, "vera", `[]`)
	f.m.apps = []webApp{
		{"drive", func(context.Context, auth.User) (bool, error) { return true, nil }},
		{"broken", func(context.Context, auth.User) (bool, error) { return true, errors.New("no store") }},
		{"mail", func(_ context.Context, u auth.User) (bool, error) { return u.Name == "vera", nil }},
	}
	is("two, and one that can't be read", hostgate.HostApp, "vera", `["drive","mail"]`)
	is("another person", hostgate.HostApp, "neo", `["drive"]`)
	is("the admin host", hostgate.HostAdmin, "ada", `[]`)
}

// TestASessionsStateTokenAndSignOut: the page asks who it is with the cookie
// alone; its token again from its own origin; signing out is a change.
func TestASessionsStateTokenAndSignOut(t *testing.T) {
	f := newAppCore(t)
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostApp, Method: "GET"}); a.Error == nil || a.Error.Kind != hostgate.APIToken || !a.Clear {
		t.Fatalf("no cookie: %+v", a)
	}
	cookie, csrf := f.signIn(t, hostgate.HostApp, "vera")
	a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostApp, Session: cookie, Method: "GET"})
	var st SessionState
	if a.Error != nil || json.Unmarshal(a.Result, &st) != nil || st.User.Name != "vera" || st.User.ID != f.ids["vera"] || st.User.ID == 0 || st.IdleFor != 1800 {
		t.Fatalf("its state: %s %+v", a.Result, a.Error)
	}
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionCSRF, Host: hostgate.HostApp, Session: cookie, Authority: webHost, Origin: "https://evil.example.net"}); a.Error == nil {
		t.Fatal("the token, to another origin")
	}
	a = f.session(t, hostgate.SessionAsk{Op: hostgate.SessionCSRF, Host: hostgate.HostApp, Session: cookie, Authority: webHost, Origin: webOrigin})
	var again SessionOpened
	if a.Error == nil && (json.Unmarshal(a.Result, &again) != nil || again.User != st.User || again.ExpiresAt != st.ExpiresAt || again.IdleFor != st.IdleFor || again.Apps == nil) {
		t.Fatalf("the token again comes with %s; want whose it is, as the session's state has it: %+v", a.Result, st)
	}
	if a.Error != nil || !strings.Contains(string(a.Result), `"csrf":"`+csrf+`"`) {
		t.Fatalf("the token again: %s %+v; want the same in every tab", a.Result, a.Error)
	}
	end := hostgate.SessionAsk{Op: hostgate.SessionEnd, Host: hostgate.HostApp, Session: cookie, Authority: webHost, Origin: webOrigin, Method: "DELETE"}
	for name, mod := range map[string]func(*hostgate.SessionAsk){
		"without the token": func(a *hostgate.SessionAsk) {},
		"a wrong token":     func(a *hostgate.SessionAsk) { a.CSRF = csrf[:len(csrf)-1] + "x" },
		"another origin":    func(a *hostgate.SessionAsk) { a.CSRF, a.Origin = csrf, "https://evil.example.net" },
	} {
		ask := end
		mod(&ask)
		if a := f.session(t, ask); a.Error == nil || a.Clear {
			t.Fatalf("signing out %s: %+v", name, a)
		}
	}
	end.CSRF = csrf
	if a := f.session(t, end); a.Error != nil || !a.Clear || len(a.Result) != 0 {
		t.Fatalf("signing out: %+v", a)
	}
	if _, err := f.m.sessions.Resolve(context.Background(), cookie, hostgate.HostApp); err == nil {
		t.Fatal("the session outlived its sign-out")
	}
	if a := f.session(t, end); a.Error != nil || !a.Clear {
		t.Fatalf("signing out again: %+v", a)
	}
}

// TestACallNeedsTheSessionTheOriginAndTheToken: the cookie alone runs
// nothing; each missing part is refused and changes nothing.
func TestACallNeedsTheSessionTheOriginAndTheToken(t *testing.T) {
	f := newAppCore(t)
	cookie, csrf := f.signIn(t, hostgate.HostApp, "ada")
	good := hostgate.APIAsk{Verb: "mail.s.change", Host: hostgate.HostApp, Authority: webHost, Session: cookie, CSRF: csrf, Origin: webOrigin, FetchSite: "same-origin", Method: "POST"}
	for name, mod := range map[string]func(*hostgate.APIAsk){
		"no token":             func(a *hostgate.APIAsk) { a.CSRF = "" },
		"a wrong token":        func(a *hostgate.APIAsk) { a.CSRF = strings.Repeat("A", len(csrf)) },
		"another origin":       func(a *hostgate.APIAsk) { a.Origin = "https://evil.example.net" },
		"no origin":            func(a *hostgate.APIAsk) { a.Origin = "" },
		"cross-site":           func(a *hostgate.APIAsk) { a.FetchSite = "cross-site" },
		"a read, cross-origin": func(a *hostgate.APIAsk) { a.Verb, a.Origin = "mail.s.read", "https://evil.example.net" },
		"a token's read too":   func(a *hostgate.APIAsk) { a.Verb, a.CSRF = "mail.s.both", "" },
	} {
		ask := good
		mod(&ask)
		if a := f.ask(t, ask); kindOf(a) != hostgate.APIForbidden || a.Error.Name != "app.cross_origin" {
			t.Errorf("%s: %+v", name, a.Error)
		}
	}
	if r := f.ran(); len(r) != 0 {
		t.Fatalf("a refused call ran: %v", r)
	}
	for name, mod := range map[string]func(*hostgate.APIAsk){
		"no cookie":        func(a *hostgate.APIAsk) { a.Session = "" },
		"an unknown one":   func(a *hostgate.APIAsk) { a.Session = strings.Repeat("A", 43) },
		"the admin host's": func(a *hostgate.APIAsk) { a.Host = hostgate.HostAdmin },
	} {
		ask := good
		mod(&ask)
		if a := f.ask(t, ask); kindOf(a) != hostgate.APIToken {
			t.Errorf("%s: %+v", name, a.Error)
		}
	}
	ask := good
	ask.Token = "apt_1_" + strings.Repeat("a", 43)
	if a := f.ask(t, ask); kindOf(a) != hostgate.APIBadParam || a.Error.Name != "app.two_credentials" {
		t.Fatalf("a token and a session: %+v", a.Error)
	}
	if a := f.ask(t, good); a.Error != nil || string(a.Result) != `"done"` {
		t.Fatalf("a good change: %s %+v", a.Result, a.Error)
	}
	got := f.aud.all()
	if !strings.Contains(strings.Join(got, "\n"), "ada (app 203.0.113.9, session ") {
		t.Fatalf("the change's actor: %v", got)
	}
}

// TestWhatASessionMayCall: session verbs only, none of the admin host's on
// the app host, a token's verbs not at all unless they are a session's too;
// a user who must change the passphrase may do only that; a disabled user
// has no session.
func TestWhatASessionMayCall(t *testing.T) {
	f := newAppCore(t)
	cookie, csrf := f.signIn(t, hostgate.HostApp, "ada")
	for _, verb := range []string{"sys.s.admin", "mail.s.admin", "sys.app.set", "sys.api.get", "t.read", "auth.login"} {
		if a := f.callAs(t, cookie, csrf, verb); kindOf(a) != hostgate.APINotFound {
			t.Errorf("%s from the app host: %+v", verb, a.Error)
		}
	}
	if a := f.callAs(t, cookie, csrf, "mail.s.both"); a.Error != nil {
		t.Fatalf("a verb of both sets: %+v", a.Error)
	}
	a := f.callAs(t, cookie, csrf, apiContracts)
	var cs []module.Contract
	if a.Error != nil || json.Unmarshal(a.Result, &cs) != nil {
		t.Fatalf("the contracts: %+v", a.Error)
	}
	var names []string
	for _, c := range cs {
		names = append(names, c.Verb)
	}
	if strings.Join(names, " ") != "auth.passphrase.change mail.s.both mail.s.change mail.s.read" {
		t.Fatalf("the app host's contracts: %v", names)
	}
	op, opCSRF := f.signIn(t, hostgate.HostAdmin, "ada")
	if a := f.ask(t, hostgate.APIAsk{Verb: "sys.s.admin", Host: hostgate.HostAdmin, Authority: adminHost, Session: op, CSRF: opCSRF, Origin: "https://" + adminHost, Method: "POST"}); a.Error != nil {
		t.Fatalf("an admin's verb on the admin host: %+v", a.Error)
	}
	// a viewer's role is checked as everywhere
	vc, vcsrf := f.signIn(t, hostgate.HostApp, "vera")
	if a := f.callAs(t, vc, vcsrf, "mail.s.change"); kindOf(a) != hostgate.APIForbidden {
		t.Fatalf("a viewer's change: %+v", a.Error)
	}
	ctx := context.Background()
	if err := f.st.Users().SetLogin(ctx, f.ids["vera"], auth.RoleViewer, nil, "v", true); err != nil {
		t.Fatal(err)
	}
	if a := f.callAs(t, vc, vcsrf, "mail.s.read"); kindOf(a) != hostgate.APIForbidden || a.Error.Name != "auth.must_change" {
		t.Fatalf("a read before the passphrase is changed: %+v", a.Error)
	}
	if a := f.callAs(t, vc, vcsrf, "auth.passphrase.change"); a.Error != nil {
		t.Fatalf("the passphrase change itself: %+v", a.Error)
	}
	if got := f.contracts(t, hostgate.HostApp, vc, vcsrf); got != "auth.passphrase.change" {
		t.Fatalf("the contracts shown before the passphrase is changed: %q", got)
	}
	if err := f.st.Users().SetDisabled(ctx, f.ids["vera"], true); err != nil {
		t.Fatal(err)
	}
	if a := f.callAs(t, vc, vcsrf, "auth.passphrase.change"); kindOf(a) != hostgate.APIToken {
		t.Fatalf("a disabled user's session: %+v", a.Error)
	}
}

// contracts are the verbs a session is shown on a kind of host.
func (f *appFixture) contracts(t *testing.T, kind, cookie, csrf string) string {
	t.Helper()
	host := map[string]string{hostgate.HostApp: webHost, hostgate.HostAdmin: adminHost}[kind]
	a := f.ask(t, hostgate.APIAsk{Verb: apiContracts, Host: kind, Authority: host, Session: cookie, CSRF: csrf, Origin: "https://" + host, Method: "GET"})
	var cs []module.Contract
	if a.Error != nil || json.Unmarshal(a.Result, &cs) != nil {
		t.Fatalf("the contracts: %+v", a.Error)
	}
	var names []string
	for _, c := range cs {
		names = append(names, c.Verb)
	}
	return strings.Join(names, " ")
}

// TestWhichHostServesASessionVerb: the mark says it, not the area or the role.
// A session verb that is not marked App is no verb on the app host, for an
// administrator too; one that is marked is served on both.
func TestWhichHostServesASessionVerb(t *testing.T) {
	f := newAppCore(t)
	for _, name := range []string{"ada", "neo", "vera"} {
		cookie, csrf := f.signIn(t, hostgate.HostApp, name)
		for _, verb := range []string{"mail.s.admin", "sys.s.admin"} {
			if a := f.callAs(t, cookie, csrf, verb); kindOf(a) != hostgate.APINotFound {
				t.Errorf("%s calls %s on the app host: %+v", name, verb, a.Error)
			}
		}
		if a := f.callAs(t, cookie, csrf, "mail.s.read"); a.Error != nil {
			t.Errorf("%s calls a verb of the app host's: %+v", name, a.Error)
		}
		if got := f.contracts(t, hostgate.HostApp, cookie, csrf); strings.Contains(got, "s.admin") {
			t.Errorf("%s is shown on the app host: %s", name, got)
		}
	}
	for name, sys := range map[string]string{"ada": "", "neo": hostgate.APIForbidden} {
		cookie, csrf := f.signIn(t, hostgate.HostAdmin, name)
		for verb, want := range map[string]string{"mail.s.admin": "", "mail.s.read": "", "sys.s.admin": sys} {
			if a := f.onAdminHost(t, cookie, csrf, verb); kindOf(a) != want {
				t.Errorf("%s calls %s on the admin host: %+v, want %q", name, verb, a.Error, want)
			}
		}
	}
	m := &apiModule{}
	if err := m.serve(loneVerb{module.Contract{Verb: "x.y", App: true}}); err == nil {
		t.Error("a verb marked for the app host that is no session's was taken")
	}
}

// TestTheAdminPagesOnlyLook: each verb of the admin host's pages changes
// nothing, is no verb at all on the app host, whoever asks, and is an
// administrator's and, but for the users and the newest release, an
// operator's. No role below them signs in there.
func TestTheAdminPagesOnlyLook(t *testing.T) {
	m := &apiModule{}
	if err := m.serve(contractModules()...); err != nil {
		t.Fatal(err)
	}
	for verb, operator := range map[string]bool{"auth.user.list": false, "certs.list": true, "gate.route.list": true, "mail.account.joins": true, "mail.account.list": true,
		"mail.apppassword.list": true, "mail.queue": true, "mail.status": true, "services.list": true, "sys.audit.list": true, "sys.checks": true, "sys.metrics": true, "sys.status": true, "sys.update.get": false} {
		v, ok := m.sessionSet(hostgate.HostAdmin)[verb]
		if !ok || v.Mutates || v.Privileged {
			t.Errorf("%s on the admin host: there %v, %+v", verb, ok, v.Contract)
		}
		if _, ok := m.sessionSet(hostgate.HostApp)[verb]; ok {
			t.Errorf("%s is a verb of the app host's", verb)
		}
		if !auth.Allows(auth.RoleAdmin, v.Contract) || auth.Allows(auth.RoleOperator, v.Contract) != operator {
			t.Errorf("%s: an operator may call it is %v, want %v", verb, !operator, operator)
		}
	}
}

// mailboxChanges are the changes the admin host's pages make, each with a param
// of its own, as the page sends it.
var mailboxChanges = map[string]string{
	"mail.account.add":        `{"address":"ana@example.com"}`,
	"mail.account.set":        `{"address":"ana@example.com","forward":{"to":["ana@elsewhere.net"],"keep":true}}`,
	"mail.account.join":       `{"address":"ana@example.com","user":"ana"}`,
	"mail.account.unjoin":     `{"id":"j7"}`,
	"mail.apppassword.add":    `{"address":"ana@example.com","description":"phone"}`,
	"mail.apppassword.keep":   `{"address":"ana@example.com","id":"p1"}`,
	"mail.apppassword.revoke": `{"address":"ana@example.com","id":"p1"}`,
}

// shown is a module's contracts with nothing behind them: each call is noted
// and answered with a secret, which no record may hold.
type shown struct {
	module.Module
	ran *[]string
}

const shownSecret = "the-secret-of-an-app-password"

func (s shown) Verbs() []module.Verb {
	vs := s.Module.Verbs()
	for i, v := range vs {
		vs[i].Call = func(context.Context, []any) (any, error) {
			*s.ran = append(*s.ran, v.Verb)
			return map[string]any{"secret": shownSecret}, nil
		}
	}
	return vs
}

// withMail is the fixture with mail's contracts served, and nothing behind them.
func withMail(t *testing.T, ran *[]string) *appFixture {
	t.Helper()
	return withShown(t, "mail", ran)
}

// withShown is the fixture with the contracts of the module name served, and
// nothing behind them.
func withShown(t *testing.T, name string, ran *[]string) *appFixture {
	t.Helper()
	f := newAppCore(t)
	for _, mod := range contractModules() {
		if mod.Name() == name {
			f.m.errs = nil
			if err := f.m.serve(f.verbs, f.m, shown{mod, ran}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// giveCode is a code of name's app given in a session, as auth.session.fresh
// does once it was verified.
func (f *appFixture) giveCode(t *testing.T, name, cookie string) {
	t.Helper()
	if _, ok, err := f.m.sessions.Mark(context.Background(), cookie, f.user(t, name).TOTPGen); !ok || err != nil {
		t.Fatalf("a code of %s: %v, %v", name, ok, err)
	}
}

// TestWhatOpensAPersonsMailAsksForACode: a session makes no app password, sets no
// forwarding and gives no mailbox to a user before a code was given in it, whoever's it is and
// whatever page it has. What else a mailbox has is changed without. These are
// all the verbs that ask for one: another is added here by name.
func TestWhatOpensAPersonsMailAsksForACode(t *testing.T) {
	marked := map[string]string{}
	for _, mod := range contractModules() {
		for _, v := range mod.Verbs() {
			if v.Fresh {
				marked[v.Verb] = strings.Join(v.FreshFor, " ")
			}
		}
	}
	if want := map[string]string{"mail.apppassword.add": "", "mail.account.join": "", "mail.account.set": "forward disabled=false", "auth.token.create": ""}; !maps.Equal(marked, want) {
		t.Fatalf("these ask for a code: %v, want %v", marked, want)
	}
	ran := []string{}
	f := withMail(t, &ran)
	asks := [][2]string{
		{"mail.apppassword.add", mailboxChanges["mail.apppassword.add"]},
		{"mail.account.join", mailboxChanges["mail.account.join"]},
		{"mail.account.set", mailboxChanges["mail.account.set"]},
		{"mail.account.set", `{"address":"ana@example.com","forward":{"to":[],"keep":true}}`},
		{"mail.account.set", `{"address":"ana@example.com","disabled":true,"Forward":{"to":["ana@elsewhere.net"]}}`},
		{"mail.account.set", `{"address":"ana@example.com","disabled":false}`},
		{"mail.account.set", `{"address":"ana@example.com","aliases":[],"Disabled":false}`},
	}
	without := [][2]string{
		{"mail.account.set", `{"address":"ana@example.com","aliases":["hello@example.com"]}`},
		{"mail.account.set", `{"address":"ana@example.com","disabled":true}`},
	}
	for verb, param := range mailboxChanges {
		if _, is := marked[verb]; !is {
			without = append(without, [2]string{verb, param})
		}
	}
	for _, name := range []string{"ada", "neo"} {
		cookie, csrf := f.signIn(t, hostgate.HostAdmin, name)
		call := func(c [2]string) hostgate.APIAnswer {
			t.Helper()
			ran = nil
			return f.ask(t, hostgate.APIAsk{Verb: c[0], Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf, Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST", Param: []byte(c[1])})
		}
		for _, c := range asks {
			if a := call(c); kindOf(a) != hostgate.APIForbidden || a.Error.Name != "app.fresh_code" || len(ran) != 0 {
				t.Errorf("%s, %s with %s and no code: %+v, ran %v", name, c[0], c[1], a.Error, ran)
			}
			if got := f.aud.all(); !strings.HasSuffix(got[len(got)-1], " | app.fresh_code") {
				t.Errorf("%s with %s is on record as %q", c[0], c[1], got[len(got)-1])
			}
		}
		for _, c := range without {
			if a := call(c); a.Error != nil || len(ran) != 1 {
				t.Errorf("%s, %s with %s: %+v, ran %v", name, c[0], c[1], a.Error, ran)
			}
		}
		f.giveCode(t, name, cookie)
		for _, c := range asks {
			if a := call(c); a.Error != nil || len(ran) != 1 {
				t.Errorf("%s, %s with %s and a code: %+v, ran %v", name, c[0], c[1], a.Error, ran)
			}
		}
	}
}

// TestATokenIsMadeOnTheAdminHostWithACode: a browser's token is made on the
// admin host, by a session in which a code was given. On the members' host it
// is no verb at all, whoever asks: a code can't be given there, and a session
// there isn't a way round it. Showing and revoking tokens stay on both.
func TestATokenIsMadeOnTheAdminHostWithACode(t *testing.T) {
	ran := []string{}
	f := withShown(t, "auth", &ran)
	for name, role := range map[string]auth.Role{"mia": auth.RoleMail, "max": auth.RoleMember} {
		u, err := f.st.Users().AddUser(context.Background(), name, role, nil, "v", false)
		if err != nil {
			t.Fatal(err)
		}
		f.ids[name] = u.ID
	}
	for name := range f.ids {
		cookie, csrf := f.signIn(t, hostgate.HostApp, name)
		ran = nil
		if a := f.callAs(t, cookie, csrf, "auth.token.create"); kindOf(a) != hostgate.APINotFound || len(ran) != 0 {
			t.Errorf("%s on the members' host: %+v, ran %v", name, a.Error, ran)
		}
	}
	web, webCSRF := f.signIn(t, hostgate.HostApp, "ada")
	for _, verb := range []string{"auth.token.list", "auth.token.revoke"} {
		if a := f.callAs(t, web, webCSRF, verb); a.Error != nil {
			t.Errorf("%s on the members' host: %+v", verb, a.Error)
		}
	}
	for _, name := range []string{"ada", "neo"} {
		cookie, csrf := f.signIn(t, hostgate.HostAdmin, name)
		ran = nil
		if a := f.onAdminHost(t, cookie, csrf, "auth.token.create"); kindOf(a) != hostgate.APIForbidden || a.Error.Name != "app.fresh_code" || len(ran) != 0 {
			t.Errorf("%s without a code: %+v, ran %v", name, a.Error, ran)
		}
		f.giveCode(t, name, cookie)
		if a := f.onAdminHost(t, cookie, csrf, "auth.token.create"); a.Error != nil || len(ran) != 1 {
			t.Errorf("%s with a code: %+v, ran %v", name, a.Error, ran)
		}
	}
}

// TestAMailboxsChangesAreTheAdminHosts: the changes of a mailbox's things are
// called on the admin host, by an administrator and an operator. On the app
// host, whoever asks, each is no verb at all. Each is on record as the same
// change made in the panel is, but for where it came from, and no secret is.
func TestAMailboxsChangesAreTheAdminHosts(t *testing.T) {
	ran := []string{}
	f := withMail(t, &ran)
	var changes []string
	for verb, v := range f.m.sessionSet(hostgate.HostAdmin) {
		if strings.HasPrefix(verb, "mail.") && !strings.HasPrefix(verb, "mail.s.") && v.Mutates {
			changes = append(changes, verb)
			if !v.Privileged || mailboxChanges[verb] == "" {
				t.Errorf("%s: privileged %v, with the param %q", verb, v.Privileged, mailboxChanges[verb])
			}
		}
	}
	if len(changes) != len(mailboxChanges) {
		t.Fatalf("the changes are %v", changes)
	}
	for _, name := range []string{"ada", "neo"} {
		cookie, csrf := f.signIn(t, hostgate.HostAdmin, name)
		f.giveCode(t, name, cookie)
		web, webCSRF := f.signIn(t, hostgate.HostApp, name)
		for verb, param := range mailboxChanges {
			before, had := len(ran), len(f.aud.all())
			a := f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostApp, Authority: webHost, Session: web, CSRF: webCSRF, Origin: webOrigin, FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
			if kindOf(a) != hostgate.APINotFound || len(ran) != before || len(f.aud.all()) != had {
				t.Errorf("%s calls %s on the app host: %+v, and %d ran", name, verb, a.Error, len(ran)-before)
			}
			a = f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf, Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
			if a.Error != nil || len(ran) != before+1 || !strings.Contains(string(a.Result), shownSecret) {
				t.Fatalf("%s calls %s on the admin host: %+v, and %d ran", name, verb, a.Error, len(ran)-before)
			}
			a = f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
			if kindOf(a) != hostgate.APIForbidden || len(ran) != before+1 {
				t.Errorf("%s without the page's token: %+v", verb, a.Error)
			}
			var p any
			if err := json.Unmarshal([]byte(param), &p); err != nil {
				t.Fatal(err)
			}
			if _, err := hostcontrol.Invoke(context.Background(), f.m.sessionVerbs[verb], f.m.errs, f.m.log, f.aud, name, []any{p}); err != nil {
				t.Fatal(err)
			}
			got := f.aud.all()[had:]
			if len(got) != 2 {
				t.Fatalf("%s is on record as %q", verb, got)
			}
			browser, panel := strings.SplitN(got[0], " | ", 2), strings.SplitN(got[1], " | ", 2)
			if browser[1] != panel[1] || !strings.HasPrefix(browser[0], name+" (admin 203.0.113.9, session ") || panel[0] != name || !strings.HasSuffix(browser[1], " | ok") {
				t.Errorf("%s from a browser is %q, and from the panel %q", verb, got[0], got[1])
			}
			if s := strings.Join(got, ""); strings.Contains(s, shownSecret) || strings.Contains(s, "elsewhere") {
				t.Errorf("%s is on record as %s", verb, s)
			} else if verb == "mail.account.set" && !strings.Contains(s, `"ana@example.com" sets forward | ok`) {
				t.Errorf("a forwarding that was set is on record as %s", s)
			}
		}
	}
}

// thisVerb is a module of the verb given.
type thisVerb struct{ v module.Verb }

func (thisVerb) Name() string                 { return "one" }
func (thisVerb) Errors() []module.PublicError { return nil }
func (o thisVerb) Verbs() []module.Verb       { return []module.Verb{o.v} }

// loneVerb is a module of one verb that does nothing.
type loneVerb struct{ c module.Contract }

func (loneVerb) Name() string                 { return "one" }
func (loneVerb) Errors() []module.PublicError { return nil }
func (o loneVerb) Verbs() []module.Verb {
	return []module.Verb{module.Handle(o.c, func(context.Context, struct{}) (string, error) { return "", nil })}
}

// TestAnAdminSessionIsOfItsFactor: a session of the admin host ends with the
// second factor it signed in with. Nothing else ends it here: the store is
// changed beneath it, as when the ending of a user's sessions failed.
func TestAnAdminSessionIsOfItsFactor(t *testing.T) {
	ctx := context.Background()
	for what, change := range map[string]func(f *appFixture, t *testing.T){
		"dropped":                        func(f *appFixture, t *testing.T) { f.drop(t, "neo") },
		"dropped and enrolled again":     func(f *appFixture, t *testing.T) { f.drop(t, "neo"); f.enrol(t, "neo", auth.TOTPTerminal) },
		"dropped and enrolled by a page": func(f *appFixture, t *testing.T) { f.drop(t, "neo"); f.enrol(t, "neo", auth.TOTPApp) },
		"vouched for": func(f *appFixture, t *testing.T) {
			if ok, err := f.st.Users().AttestTOTP(ctx, f.ids["neo"], f.user(t, "neo").TOTPGen); !ok || err != nil {
				t.Fatal(ok, err)
			}
		},
	} {
		f := newAppCore(t)
		cookie, csrf := f.signIn(t, hostgate.HostAdmin, "neo")
		web, webCSRF := f.signIn(t, hostgate.HostApp, "neo")
		if a := f.onAdminHost(t, cookie, csrf, "mail.s.admin"); a.Error != nil {
			t.Fatalf("before the factor is %s: %+v", what, a.Error)
		}
		change(f, t)
		ran := len(f.ran())
		if a := f.onAdminHost(t, cookie, csrf, "mail.s.admin"); kindOf(a) != hostgate.APIToken || len(f.ran()) != ran {
			t.Errorf("after the factor was %s: %+v", what, a.Error)
		}
		if _, err := f.m.sessions.Resolve(ctx, cookie, hostgate.HostAdmin); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("after the factor was %s the session is kept: %v", what, err)
		}
		if a := f.callAs(t, web, webCSRF, "mail.s.read"); a.Error != nil {
			t.Errorf("after the factor was %s, the app host's session: %+v", what, a.Error)
		}
	}
	// One of generation 0 is no proof, of a user whose own is 0 too.
	f := newAppCore(t)
	for _, gen := range []int64{0, f.user(t, "neo").TOTPGen + 1} {
		o, err := f.m.sessions.New(ctx, f.ids["neo"], hostgate.HostAdmin, "203.0.113.9", "", "", gen)
		if err != nil {
			t.Fatal(err)
		}
		if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionGet, Host: hostgate.HostAdmin, Session: o.Cookie, Method: "GET"}); a.Error == nil || !a.Clear {
			t.Errorf("a session of generation %d: %+v", gen, a.Error)
		}
	}
	// A session that can't be removed is refused all the same.
	u := auth.User{Role: auth.RoleAdmin, TOTP: true, TOTPBy: auth.TOTPTerminal}
	if (auth.Session{Host: auth.HostAdmin}).Admits(u) {
		t.Error("a session of generation 0 is one of a factor of generation 0")
	}
}

// freshVerbs ask for a fresh code: one always, one when a call carries a
// forwarding.
type freshVerbs struct{ ran []string }

func (*freshVerbs) Name() string                 { return "f" }
func (*freshVerbs) Errors() []module.PublicError { return nil }
func (v *freshVerbs) Verbs() []module.Verb {
	type set struct {
		Address string    `json:"address"`
		Aliases []string  `json:"aliases"`
		Forward *[]string `json:"forward"`
	}
	always := module.Contract{Verb: "mail.f.always", Area: "mail", Session: true, Fresh: true, Mutates: true, Privileged: true}
	some := always
	some.Verb, some.FreshFor = "mail.f.some", []string{"forward"}
	return []module.Verb{
		module.Handle(always, func(context.Context, struct{}) (string, error) { v.ran = append(v.ran, "always"); return "", nil }),
		module.Handle(some, func(_ context.Context, p set) (string, error) {
			said := "some"
			if p.Forward != nil {
				said += " with a forwarding"
			}
			v.ran = append(v.ran, said)
			return "", nil
		}),
	}
}

// TestAFreshCodeIsAskedByTheCore: a verb that asks for one doesn't run for a
// session in which none was given, whatever the page shows; the refusal says so
// and is on record. A call of it that carries nothing a code is for runs
// without. The code is one session's, and the control socket is asked nothing.
func TestAFreshCodeIsAskedByTheCore(t *testing.T) {
	ctx := context.Background()
	f, verbs := newAppCore(t), &freshVerbs{}
	f.m.errs = nil
	if err := f.m.serve(f.verbs, f.m, verbs); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := f.signIn(t, hostgate.HostAdmin, "neo")
	other, otherCSRF := f.signIn(t, hostgate.HostAdmin, "neo")
	call := func(cookie, csrf, verb, param string) hostgate.APIAnswer {
		t.Helper()
		return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf,
			Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
	}
	asked := func(what string, a hostgate.APIAnswer, verb string) {
		t.Helper()
		got := f.aud.all()
		if kindOf(a) != hostgate.APIForbidden || a.Error.Name != "app.fresh_code" {
			t.Errorf("%s: %+v, want that a fresh code is asked for", what, a.Error)
		}
		if l := got[len(got)-1]; !strings.Contains(l, "neo (admin ") || !strings.Contains(l, " | "+verb+" | ") || !strings.HasSuffix(l, "app.fresh_code") {
			t.Errorf("%s is on record as %q", what, l)
		}
	}
	with := map[string]string{
		"a forwarding":                   `{"address":"a@example.com","forward":["x@elsewhere.net"]}`,
		"one that is turned off":         `{"address":"a@example.com","forward":[]}`,
		"one in another spelling":        `{"address":"a@example.com","Forward":["x@elsewhere.net"]}`,
		"one behind a null":              `{"address":"a@example.com","forward":null,"fOrward":["x@elsewhere.net"]}`,
		"one that is there twice":        `{"address":"a@example.com","forward":null,"forward":["x@elsewhere.net"]}`,
		"one beside another address":     `{"address":"a@example.com","aliases":["b@example.com"],"forward":["x@elsewhere.net"]}`,
		"one beside a key it hasn't got": `{"address":"a@example.com","forward":["x@elsewhere.net"],"other":1}`,
	}
	asked("with no code given", call(cookie, csrf, "mail.f.always", ""), "mail.f.always")
	for what, param := range with {
		asked(what, call(cookie, csrf, "mail.f.some", param), "mail.f.some")
	}
	if len(verbs.ran) != 0 {
		t.Fatalf("it ran: %v", verbs.ran)
	}
	for what, param := range map[string]string{"another address": `{"address":"a@example.com","aliases":["b@example.com"]}`, "a null": `{"address":"a@example.com","forward":null}`} {
		if a := call(cookie, csrf, "mail.f.some", param); a.Error != nil || len(verbs.ran) != 1 || verbs.ran[0] != "some" {
			t.Errorf("%s: %+v, ran %v", what, a.Error, verbs.ran)
		}
		verbs.ran = nil
	}
	for _, param := range []string{`[{"address":"a@example.com","forward":["x@elsewhere.net"]}]`, `"forward"`} {
		if a := call(cookie, csrf, "mail.f.some", param); kindOf(a) != hostgate.APIBadParam || len(verbs.ran) != 0 {
			t.Errorf("%s: %+v, ran %v", param, a.Error, verbs.ran)
		}
	}

	if _, ok, err := f.m.sessions.Mark(ctx, cookie, f.user(t, "neo").TOTPGen); !ok || err != nil {
		t.Fatalf("giving a code: %v, %v", ok, err)
	}
	if a := call(cookie, csrf, "mail.f.always", ""); a.Error != nil {
		t.Errorf("with a code given: %+v", a.Error)
	}
	if a := call(cookie, csrf, "mail.f.some", with["a forwarding"]); a.Error != nil {
		t.Errorf("a forwarding, with a code given: %+v", a.Error)
	}
	if strings.Join(verbs.ran, ", ") != "always, some with a forwarding" {
		t.Errorf("ran %v", verbs.ran)
	}
	asked("in another session of the same person", call(other, otherCSRF, "mail.f.always", ""), "mail.f.always")
	web, webCSRF := f.signIn(t, hostgate.HostApp, "neo")
	if a := f.callAs(t, web, webCSRF, "mail.f.always"); kindOf(a) != hostgate.APINotFound {
		t.Errorf("on the app host: %+v", a.Error)
	}
	if _, err := hostcontrol.Invoke(ctx, f.m.sessionVerbs["mail.f.always"], f.m.errs, f.m.log, f.aud, "root", nil); err != nil {
		t.Errorf("at the control socket: %v", err)
	}

	for what, c := range map[string]module.Contract{
		"no session's":       {Verb: "x.y", Fresh: true},
		"the app host's":     {Verb: "x.y", Fresh: true, Session: true, App: true},
		"a token's":          {Verb: "x.y", Fresh: true, Session: true, Public: true},
		"for keys, unmarked": {Verb: "x.y", Session: true, FreshFor: []string{"a"}},
	} {
		if err := (&apiModule{}).serve(loneVerb{c}); err == nil {
			t.Errorf("the mark was taken on a verb that is %s", what)
		}
	}
	for _, key := range []string{"", "Forward", "forwards", "to", "Forward=false", "to=false", "=false", "forward=true"} { // one that the param hasn't got would never ask
		v := verbs.Verbs()[1]
		v.FreshFor = []string{"forward", key}
		if err := (&apiModule{}).serve(thisVerb{v}); err == nil {
			t.Errorf("a code for the key %q was taken, which the param hasn't got", key)
		}
		v = verbs.Verbs()[1]
		v.Carries = []string{key}
		if err := (&apiModule{}).serve(thisVerb{v}); err == nil {
			t.Errorf("the key %q was to be on record, which the param hasn't got", key)
		}
	}
}

// TestACodeIsGivenAndAVerbRuns goes the whole way by a page's calls: a marked
// verb refused, a code given by auth.session.fresh, the verb run, and refused
// again when the 15 minutes are over.
func TestACodeIsGivenAndAVerbRuns(t *testing.T) {
	ctx := context.Background()
	f, verbs, vault := newAppCore(t), &freshVerbs{}, &keyslot.Vault{}
	mk, _ := keyslot.NewMasterKey()
	if err := vault.Unlock(mk); err != nil {
		t.Fatal(err)
	}
	am, err := auth.New(f.st.Users(), f.st, f.st, vault, nil, keyslot.Params{Time: 1, MemKiB: 64, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	am.SetSessions(f.m.sessions)
	f.m.errs = nil
	if err := f.m.serve(am, f.m, verbs); err != nil {
		t.Fatal(err)
	}
	f.drop(t, "neo") // the fixture's, whose seed only it can open
	u, seed := f.user(t, "neo"), []byte("twenty bytes of seed")
	_, pending := auth.FactorSecrets(u.ID)
	if err := f.st.PutUserSecret(ctx, vault, u.ID, pending, seed); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.st.Users().ConfirmTOTP(ctx, vault, u.ID, u.TOTPGen, auth.TOTPTerminal, 0, seed, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	cookie, csrf := f.signIn(t, hostgate.HostAdmin, "neo")
	call := func(verb, param string) hostgate.APIAnswer {
		t.Helper()
		return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf,
			Origin: "https://" + adminHost, FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
	}
	refused := func(what string, a hostgate.APIAnswer, name string) {
		t.Helper()
		if a.Error == nil || a.Error.Name != name {
			t.Errorf("%s: %s, %+v; want %s", what, a.Result, a.Error, name)
		}
	}
	refused("before a code", call("mail.f.always", ""), "app.fresh_code")
	code := totp.Code(seed, time.Now())
	if a := call("auth.session.fresh", `{"code":"`+code+`"}`); a.Error != nil || !strings.Contains(string(a.Result), `"until":`) {
		t.Fatalf("giving one: %s, %+v", a.Result, a.Error)
	}
	refused("the same again", call("auth.session.fresh", `{"code":"`+code+`"}`), "auth.code_used")
	if a := call("mail.f.always", ""); a.Error != nil || len(verbs.ran) != 1 {
		t.Errorf("after it: %+v, ran %v", a.Error, verbs.ran)
	}
	if got := strings.Join(f.aud.all(), "\n"); strings.Contains(got, code) {
		t.Errorf("the code is on record: %s", got)
	}
	if ok, err := f.st.Sessions().MarkFresh(ctx, auth.SessionHash(cookie), f.user(t, "neo").TOTPGen, time.Now().Add(-auth.FreshTime).Unix()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	refused("15 minutes on", call("mail.f.always", ""), "app.fresh_code")
	refused("a wrong one", call("auth.session.fresh", `{"code":"no"}`), "auth.bad_code")
	refused("a right one at once after it", call("auth.session.fresh", `{"code":"`+totp.Code(seed, time.Now().Add(30*time.Second))+`"}`), "auth.throttled")
	if len(verbs.ran) != 1 {
		t.Errorf("ran %v", verbs.ran)
	}
}

// TestTheSessionVerbsAreExactlyThese: the session's public set, listed, so a
// verb joins it only by a change to this test. A change that adds one says what
// it answers and to whom, what its param can name, and why no reason of the
// page's "What a browser never does" holds for it.
func TestTheSessionVerbsAreExactlyThese(t *testing.T) {
	m := &apiModule{}
	var mods []module.Module
	for _, mod := range contractModules() {
		if _, ok := mod.(*apiModule); ok {
			continue
		}
		mods = append(mods, mod)
	}
	if err := m.serve(append(mods, m)...); err != nil {
		t.Fatal(err)
	}
	want := "auth.passphrase.change auth.session.end auth.session.fresh auth.session.list auth.token.create auth.token.list auth.token.revoke auth.totp.begin auth.totp.confirm auth.totp.disable auth.user.list auth.whoami" +
		" certs.list" +
		" drive.bucket.get drive.device.add drive.device.list drive.device.revoke drive.folder.add drive.get drive.list drive.member.device.revoke drive.member.devices drive.node.move drive.node.previous.list drive.node.previous.restore drive.node.purge drive.node.rename drive.node.restore drive.node.trash drive.quota drive.quota.set drive.remove drive.set drive.share.list drive.share.set drive.sweep.get drive.upload.begin drive.upload.cancel drive.upload.get drive.usage" +
		" gate.route.list mail.account.add mail.account.join mail.account.joins mail.account.list mail.account.set mail.account.unjoin mail.apppassword.add mail.apppassword.keep mail.apppassword.list mail.apppassword.revoke mail.queue mail.status services.list sys.audit.list sys.checks sys.metrics sys.status sys.update.get"
	// Those the members' app host serves too: a person's own account and their
	// own drive. Every other is the admin host's alone.
	app := "auth.passphrase.change auth.session.end auth.session.list auth.token.list auth.token.revoke auth.totp.begin auth.totp.confirm auth.totp.disable auth.whoami" +
		" drive.device.add drive.device.list drive.device.revoke drive.folder.add drive.list drive.node.move drive.node.previous.list drive.node.previous.restore drive.node.purge drive.node.rename drive.node.restore drive.node.trash drive.quota drive.share.list drive.share.set drive.upload.begin drive.upload.cancel drive.upload.get"
	// Those a token may call too.
	both := "certs.list gate.route.list services.list sys.checks sys.status"
	// Those that never are a browser's, and why: docs/decisions/auth.md#what-a-browser-never-does.
	never := []string{
		"auth.login", "auth.token.login", "auth.totp.attest", // the way in at the host itself
		"auth.user.add", "auth.user.role", "auth.user.reset", "auth.user.remove", "auth.user.disable", "auth.user.unlock", // another person's way in
		"services.add", "services.prepare", "services.import", "services.reimport", "services.source.check", "services.browse", "services.preview", // a path of the host
		"sys.firewall.enable", "sys.firewall.disable", "sys.firewall.confirm", "sys.firewall.allow", "sys.firewall.revoke", "mail.ports.open", "mail.setup.apply",
		"gate.forward.add", "gate.forward.update", "gate.forward.remove", "sys.gate.stop", "sys.app.set", // what can shut the administrator out
		"gate.route.add", "gate.route.update", "gate.route.remove", "mail.records.takeover", // no review of their own
		"mail.remove", "mail.domain.remove", "mail.account.remove", "services.remove", "site.remove", // rare, and not undone
		"drive.bucket.set", "site.node.protect", // decided on their own pages
	}
	list := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, v := range strings.Fields(s) {
			out[v] = true
		}
		return out
	}
	onApp, tokens := list(app), list(both)
	var got []string
	for v, c := range m.sessionVerbs {
		got = append(got, v)
		if c.Public != tokens[v] {
			t.Errorf("%s: a token may call it is %v, and the list of both says %v", v, c.Public, tokens[v])
		}
		if c.App != onApp[v] {
			t.Errorf("%s: marked for the app host is %v, and its list says %v", v, c.App, onApp[v])
		}
		if _, served := m.appVerbSet[v]; served != onApp[v] {
			t.Errorf("%s: served on the app host is %v, and its list says %v", v, served, onApp[v])
		}
	}
	sort.Strings(got)
	if strings.Join(got, " ") != want {
		t.Fatalf("the session verbs:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	all := map[string]bool{}
	for _, mod := range contractModules() {
		for _, v := range mod.Verbs() {
			all[v.Verb] = true
		}
	}
	for _, v := range never {
		if !all[v] {
			t.Errorf("%s is never a browser's, and no module has it", v)
		}
		if _, ok := m.sessionVerbs[v]; ok {
			t.Errorf("%s is a browser's, and never may be", v)
		}
	}
}

// TestTheSitesReadersAreTheAppHostsSessions: the site finds a member by the
// app host's session cookie, as the browser login would: a session of the
// admin host, a cookie nobody has and a disabled user are nobody.
func TestTheSitesReadersAreTheAppHostsSessions(t *testing.T) {
	f := newAppCore(t)
	ctx := context.Background()
	sessions, isAppHost := siteReaders(f.m)
	if !isAppHost(webHost) || isAppHost(adminHost) || isAppHost("") || isAppHost("blog.example.com") {
		t.Fatal("which host is the applications'")
	}
	vera, _ := f.signIn(t, hostgate.HostApp, "vera")
	ada, _ := f.signIn(t, hostgate.HostApp, "ada")
	if u := sessions(ctx, webHost, vera); u == nil || u.ID != f.ids["vera"] || u.Admin {
		t.Fatalf("a member's session: %+v", u)
	}
	if u := sessions(ctx, webHost, ada); u == nil || u.ID != f.ids["ada"] || !u.Admin {
		t.Fatalf("an administrator's session: %+v", u)
	}
	onAdmin, _ := f.signIn(t, hostgate.HostAdmin, "ada")
	for what, cookie := range map[string]string{"no cookie": "", "a cookie nobody has": "nobodys-cookie", "a session of the admin host": onAdmin} {
		if u := sessions(ctx, webHost, cookie); u != nil {
			t.Errorf("%s is a reader: %+v", what, u)
		}
	}
	if err := f.st.Users().SetDisabled(ctx, f.ids["vera"], true); err != nil {
		t.Fatal(err)
	}
	if u := sessions(ctx, webHost, vera); u != nil {
		t.Errorf("a disabled user's session is a reader: %+v", u)
	}
	if s, _ := siteReaders(&apiModule{}); s(ctx, webHost, ada) != nil {
		t.Error("a core with no sessions found a reader")
	}
}
