package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/yongjohnlee80/golib/server/rpc"

	"github.com/yongjohnlee80/autopanel/core/gate"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// THE APPLICATIONS' HOSTS, THE CORE'S SIDE — the app host (mail and drive)
// and the admin host (the admin application), each off until sys.app.set
// names it. The gate serves them and decides nothing about who may do what:
// a sign-in, a session's questions and each call come back over the link,
// with the cookie's value, the second token and what the request says of
// where it came from. Here the session is found, the request's origin and
// second token are checked, the role is checked, and the verb is run.
//
// Decision: docs/decisions/auth.md#browser-sessions

// The applications' settings, kept as panel settings.
const (
	appHostSetting    = "app.host"
	appAllowSetting   = "app.allow"
	adminHostSetting  = "app.admin_host"
	adminAllowSetting = "app.admin_allow"
	davHostSetting    = "app.dav_host"
	davAllowSetting   = "app.dav_allow"
)

var (
	errAppHostTaken = errors.New("app: a route, a site, the mail server or the API uses that host")
	errFreshCode    = errors.New("app: the verb asks for a fresh code")
	errAppSameHost  = errors.New("app: the app host, the admin host and the devices' host are names of their own")
)

// AppSettings is sys.app.get's answer.
type AppSettings struct {
	Host       string   `json:"host"`        // "": the app host is off
	Allow      []string `json:"allow"`       // none: any address
	AdminHost  string   `json:"admin_host"`  // "": the admin host is off
	AdminAllow []string `json:"admin_allow"` // none: no address at all
	DavHost    string   `json:"dav_host"`    // "": no device opens the drive
	DavAllow   []string `json:"dav_allow"`   // none: any address
}

// AppAsk is sys.app.set's param. The app host's and the admin host's fields
// are the whole of what is to be: one left out is empty. The devices' host came
// later, and a caller that doesn't know of it must not turn it off: each of its
// fields left out stays as it is.
type AppAsk struct {
	Host       string    `json:"host"`
	Allow      []string  `json:"allow"`
	AdminHost  string    `json:"admin_host"`
	AdminAllow []string  `json:"admin_allow"`
	DavHost    *string   `json:"dav_host"`
	DavAllow   *[]string `json:"dav_allow"`
}

// appLogins is what the applications need of the users' module.
type appLogins interface {
	BrowserLogin(ctx context.Context, p auth.Login, host, client string) (auth.User, error)
	UserByID(ctx context.Context, id int64) (auth.User, error)
}

func (m *apiModule) appVerbs() []module.Verb {
	return []module.Verb{
		module.Handle(module.Contract{Verb: "sys.app.get", Area: "sys.admin", Discloses: module.Plain, Since: 11, Result: "{host, allow, admin_host, admin_allow, dav_host, dav_allow}",
			Doc: "The browser applications' hosts, the devices' host, and the source ranges that may reach each. An empty host is off; an empty allow lets anyone reach the app host and the devices' host, and nobody the admin host."}, m.appGet),
		module.Handle(module.Contract{Verb: "sys.app.set", Area: "sys.admin", Mutates: true, Privileged: true, Since: 11, Param: "{host, allow?, admin_host?, admin_allow?, dav_host?, dav_allow?}", Result: "{host, allow, admin_host, admin_allow, dav_host, dav_allow}",
			Doc: "Serves the browser applications: mail and drive on host, the admin application on admin_host; and dav_host, where members' devices open the drive (WebDAV). Each is a name of its own under a registered domain; an empty name turns one off. host and admin_host left out are empty; dav_host and dav_allow left out stay as they are. allow limits who may reach the app host; admin_allow names who may reach the admin host, and while it is empty nobody may; dav_allow limits who may reach the devices' host."}, m.appAsk),
	}
}

func (m *apiModule) loadApps(ctx context.Context) error {
	var vals [6]string
	for i, key := range []string{appHostSetting, appAllowSetting, adminHostSetting, adminAllowSetting, davHostSetting, davAllowSetting} {
		v, _, err := m.st.Setting(ctx, key)
		if err != nil {
			return err
		}
		vals[i] = v
	}
	m.mu.Lock()
	m.app = AppSettings{Host: vals[0], Allow: strings.Fields(vals[1]), AdminHost: vals[2], AdminAllow: strings.Fields(vals[3]), DavHost: vals[4], DavAllow: strings.Fields(vals[5])}
	m.mu.Unlock()
	return nil
}

func (m *apiModule) appGet(context.Context, struct{}) (AppSettings, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return copyApps(m.app), nil
}

func copyApps(a AppSettings) AppSettings {
	return AppSettings{Host: a.Host, Allow: append([]string{}, a.Allow...), AdminHost: a.AdminHost, AdminAllow: append([]string{}, a.AdminAllow...),
		DavHost: a.DavHost, DavAllow: append([]string{}, a.DavAllow...)}
}

// appName is a name an application may be served on: "" for off.
func (m *apiModule) appName(ctx context.Context, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	h, err := gate.CanonicalHost(name)
	if err != nil {
		return "", err
	}
	ok, err := m.covered(ctx, h)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", gate.ErrNoDomain
	case m.taken(h) || h == m.Host():
		return "", errAppHostTaken
	}
	return h, nil
}

func prefixes(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, a := range in {
		p, err := netip.ParsePrefix(strings.TrimSpace(a))
		if err != nil {
			return nil, errAPIAllow
		}
		out = append(out, p.Masked().String())
	}
	sort.Strings(out)
	return out, nil
}

// appAsk is sys.app.set. Two at once are run one after the other: what the
// second leaves as it is, is what the first made of it.
func (m *apiModule) appAsk(ctx context.Context, p AppAsk) (AppSettings, error) {
	m.appMu.Lock()
	defer m.appMu.Unlock()
	now, _ := m.appGet(ctx, struct{}{})
	next := AppSettings{Host: p.Host, Allow: p.Allow, AdminHost: p.AdminHost, AdminAllow: p.AdminAllow, DavHost: now.DavHost, DavAllow: now.DavAllow}
	if p.DavHost != nil {
		next.DavHost = *p.DavHost
	}
	if p.DavAllow != nil {
		next.DavAllow = *p.DavAllow
	}
	return m.appSet(ctx, next)
}

// appSet makes the hosts what p says, whole.
func (m *apiModule) appSet(ctx context.Context, p AppSettings) (AppSettings, error) {
	host, err := m.appName(ctx, p.Host)
	if err != nil {
		return AppSettings{}, err
	}
	admin, err := m.appName(ctx, p.AdminHost)
	if err != nil {
		return AppSettings{}, err
	}
	dav, err := m.appName(ctx, p.DavHost)
	if err != nil {
		return AppSettings{}, err
	}
	if host != "" && (host == admin || host == dav) || admin != "" && admin == dav {
		return AppSettings{}, errAppSameHost
	}
	allow, err := prefixes(p.Allow)
	if err != nil {
		return AppSettings{}, err
	}
	adminAllow, err := prefixes(p.AdminAllow)
	if err != nil {
		return AppSettings{}, err
	}
	davAllow, err := prefixes(p.DavAllow)
	if err != nil {
		return AppSettings{}, err
	}
	// Together: no host is ever on for other addresses than were asked for,
	// also when a name or its sources replace others.
	if err := m.st.PutSettings(ctx,
		[2]string{appHostSetting, host}, [2]string{appAllowSetting, strings.Join(allow, " ")},
		[2]string{adminHostSetting, admin}, [2]string{adminAllowSetting, strings.Join(adminAllow, " ")},
		[2]string{davHostSetting, dav}, [2]string{davAllowSetting, strings.Join(davAllow, " ")}); err != nil {
		return AppSettings{}, err
	}
	next := AppSettings{Host: host, Allow: allow, AdminHost: admin, AdminAllow: adminAllow, DavHost: dav, DavAllow: davAllow}
	m.mu.Lock()
	m.app = next
	m.mu.Unlock()
	m.changed() // after the commit only
	if m.hosted != nil {
		m.hosted(ctx)
	}
	return copyApps(next), nil
}

// appHosts are the applications' hosts that are on, and the devices'.
func (m *apiModule) appHosts() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for _, h := range []string{m.app.Host, m.app.AdminHost, m.app.DavHost} {
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

// appHostOf is the name of a kind of application host, "" while it is off.
func (m *apiModule) appHostOf(kind string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch kind {
	case hostgate.HostApp:
		return m.app.Host
	case hostgate.HostAdmin:
		return m.app.AdminHost
	case hostgate.HostDevices:
		return m.app.DavHost
	}
	return ""
}

// forApps is what the gate is sent: nil while all are off.
func (m *apiModule) forApps() *hostgate.Apps {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.app.Host == "" && m.app.AdminHost == "" && m.app.DavHost == "" {
		return nil
	}
	a := copyApps(m.app)
	return &hostgate.Apps{Host: a.Host, Allow: a.Allow, AdminHost: a.AdminHost, AdminAllow: a.AdminAllow, DavHost: a.DavHost, DavAllow: a.DavAllow}
}

// sameOrigin is a request the browser itself says comes from this host's own
// page: Origin names the host the request was sent to (its port with it, if
// it was sent to one), and Sec-Fetch-Site, when the browser sends it, is
// same-origin. A request with no Origin is not.
func (m *apiModule) sameOrigin(kind, authority, origin, fetchSite string) bool {
	name, port, ours := m.sentTo(kind, authority)
	if !ours || origin == "" {
		return false
	}
	want := "https://" + name
	if port != "" && port != "443" {
		want += ":" + port
	}
	return origin == want && (fetchSite == "" || fetchSite == "same-origin")
}

// sentTo reports whether authority, the host a request was sent to, is the
// application host of that kind, and answers the host's name and the port it
// named, if any.
func (m *apiModule) sentTo(kind, authority string) (name, port string, ours bool) {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		host, port = authority, ""
	}
	h, err := gate.CanonicalHost(host)
	return h, port, err == nil && h != "" && h == m.appHostOf(kind)
}

// resolve is the live session a cookie names on a kind of host, and its user,
// read from the store now. A disabled user has no session, nor has one the admin
// host no longer takes: another role, or a second factor that is not the one
// the session signed in with (auth.Session.Admits). Such a session ends here,
// whether or not it was ended when that changed.
func (m *apiModule) resolve(ctx context.Context, cookie, kind string) (auth.Session, auth.User, error) {
	s, err := m.sessions.Resolve(ctx, cookie, kind)
	if err != nil {
		return auth.Session{}, auth.User{}, err
	}
	u, err := m.logins.UserByID(ctx, s.UserID)
	switch {
	case errors.Is(err, auth.ErrNoUser):
		return auth.Session{}, auth.User{}, auth.ErrNoSession
	case err != nil:
		return auth.Session{}, auth.User{}, err
	case !s.Admits(u):
		if err := m.sessions.End(ctx, cookie); err != nil {
			m.log.Warn("app: a session that is over could not be removed", "err", err) // refused all the same
		}
		return auth.Session{}, auth.User{}, auth.ErrNoSession
	}
	return s, u, nil
}

// reachable reports whether client may use a kind of host. The gate refuses
// any other address before it reads a body; the core checks again, taking
// the gate's word only for the address itself. An empty list lets anyone
// reach the app host and nobody the admin host.
func (m *apiModule) reachable(kind, client string) bool {
	m.mu.RLock()
	allow := m.app.Allow
	switch kind {
	case hostgate.HostAdmin:
		allow = m.app.AdminAllow
	case hostgate.HostDevices:
		allow = m.app.DavAllow
	}
	m.mu.RUnlock()
	if len(allow) == 0 {
		return kind != hostgate.HostAdmin
	}
	ip, err := netip.ParseAddr(client)
	if err != nil {
		return false
	}
	for _, a := range allow {
		if p, err := netip.ParsePrefix(a); err == nil && p.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

// SessionUser is a signed-in person, as the applications see them. The ID is who
// they are: a name can be another account's later, an ID never is.
type SessionUser struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Role       auth.Role `json:"role"`
	MustChange bool      `json:"must_change"`
}

func sessionUser(u auth.User) SessionUser {
	return SessionUser{ID: u.ID, Name: u.Name, Role: u.Role, MustChange: u.MustChange}
}

// SessionOpened is POST /v1/session's answer, and that of its token asked for
// again; SessionState is GET's. IdleFor is how long it lasts without a call, in
// seconds, for a page to cover itself by.
type SessionOpened struct {
	CSRF      string      `json:"csrf"`
	User      SessionUser `json:"user"`
	Apps      []string    `json:"apps"`
	ExpiresAt int64       `json:"expires_at"`
	IdleFor   int64       `json:"idle_for"`
}

// SessionState says who is signed in and which applications they have here, by
// name. It is for the page's menu: each verb checks for itself.
type SessionState struct {
	User      SessionUser `json:"user"`
	Apps      []string    `json:"apps"`
	ExpiresAt int64       `json:"expires_at"`
	IdleFor   int64       `json:"idle_for"`
}

// appsOf is the applications u has on this kind of host, never nil. One whose
// state can't be read is left out.
func (m *apiModule) appsOf(ctx context.Context, kind string, u auth.User) []string {
	out := []string{}
	if kind != hostgate.HostApp {
		return out
	}
	for _, a := range m.apps {
		has, err := a.has(ctx, u)
		if err != nil {
			m.log.Warn("app: whether an application is on could not be read", "app", a.name, "err", err)
		}
		if err == nil && has {
			out = append(out, a.name)
		}
	}
	return out
}

// webApp is an application with a page on the app host.
type webApp struct {
	name string
	has  func(ctx context.Context, u auth.User) (bool, error)
}

// signIn is POST /v1/session's body.
type signIn struct {
	Name       string `json:"name"`
	Passphrase string `json:"passphrase"`
	Code       string `json:"code"`
}

func sessionRefusal(kind string, code int64, name, message string) hostgate.SessionAnswer {
	return hostgate.SessionAnswer{Error: &hostgate.APIError{Kind: kind, Code: code, Name: name, Message: message}}
}

var (
	noSession   = sessionRefusal(hostgate.APIToken, rpc.CodeAccessDenied, "app.unauthorized", "sign in first")
	badSignIn   = sessionRefusal(hostgate.APIToken, -32160, "auth.bad_login", "wrong user, passphrase or code")
	crossOrigin = sessionRefusal(hostgate.APIForbidden, rpc.CodeAccessDenied, "app.cross_origin", "a change must come from this host's own page, with its token")
	sessionGone = sessionRefusal(hostgate.APIInternal, rpc.CodeInternal, "", "internal error")
)

// session is link.session: a sign-in, a session's state, its second token
// again, or a sign-out.
func (m *apiModule) session(ctx context.Context, ask hostgate.SessionAsk) (ans hostgate.SessionAnswer, _ error) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("app: a session call panicked", "op", ask.Op, "panic", r)
			ans = sessionGone
		}
	}()
	if m.appHostOf(ask.Host) == "" || m.sessions == nil {
		return sessionRefusal(hostgate.APINotFound, rpc.CodeMethodNotFound, "app.not_found", "not found"), nil
	}
	if !m.reachable(ask.Host, ask.Client) {
		return sessionRefusal(hostgate.APIForbidden, rpc.CodeAccessDenied, "app.not_allowed", "this address may not use this host"), nil
	}
	client := printable(ask.Client, 64)
	same := m.sameOrigin(ask.Host, ask.Authority, ask.Origin, ask.FetchSite)
	switch ask.Op {
	case hostgate.SessionOpen:
		// A sign-in from another site's page is refused before it costs a
		// derivation, or signs the browser in to an attacker's account.
		if !same {
			return crossOrigin, nil
		}
		var p signIn
		if err := json.Unmarshal(ask.Param, &p); err != nil {
			return sessionRefusal(hostgate.APIBadParam, rpc.CodeInvalidParams, "", "the body is not {name, passphrase, code}"), nil
		}
		u, err := m.logins.BrowserLogin(ctx, auth.Login{User: p.Name, Passphrase: p.Passphrase, Code: p.Code}, ask.Host, client)
		switch {
		case errors.Is(err, auth.ErrBusy):
			return sessionRefusal(hostgate.APIBusy, -32119, "auth.busy", "too many sign-ins are waiting; try again shortly"), nil
		case errors.Is(err, auth.ErrBadLogin), errors.Is(err, auth.ErrThrottled):
			return badSignIn, nil // one answer for every failure, a wait and a lock included
		case err != nil:
			m.log.Error("app: a sign-in failed", "err", err)
			return sessionGone, nil
		}
		o, err := m.sessions.New(ctx, u.ID, ask.Host, client, printable(ask.Agent, 120), ask.Session, u.VerifiedGen())
		if err != nil {
			m.log.Error("app: a session could not be made", "err", err)
			return sessionGone, nil
		}
		m.note(ctx, u.Name+" (browser "+client+")", "auth.session.open", ask.Host, "session "+o.ShortID)
		b, _ := json.Marshal(SessionOpened{CSRF: o.CSRF, User: sessionUser(u), Apps: m.appsOf(ctx, ask.Host, u), ExpiresAt: o.ExpiresAt, IdleFor: auth.IdleFor(ask.Host)})
		return hostgate.SessionAnswer{Result: b, Cookie: o.Cookie}, nil
	case hostgate.SessionGet:
		s, u, err := m.resolve(ctx, ask.Session, ask.Host)
		if err != nil {
			return m.lost(err), nil
		}
		b, _ := json.Marshal(SessionState{User: sessionUser(u), Apps: m.appsOf(ctx, ask.Host, u), ExpiresAt: m.sessions.ExpiresAt(s), IdleFor: auth.IdleFor(ask.Host)})
		return hostgate.SessionAnswer{Result: b}, nil
	case hostgate.SessionCSRF:
		s, u, err := m.resolve(ctx, ask.Session, ask.Host)
		if err != nil {
			return m.lost(err), nil
		}
		if !same {
			return crossOrigin, nil
		}
		// The token and whose it is, in one answer: asked for apart, another tab
		// could sign another person in between the two.
		b, _ := json.Marshal(SessionOpened{CSRF: m.sessions.Token(s, ask.Session), User: sessionUser(u), Apps: m.appsOf(ctx, ask.Host, u), ExpiresAt: m.sessions.ExpiresAt(s), IdleFor: auth.IdleFor(ask.Host)})
		return hostgate.SessionAnswer{Result: b}, nil
	case hostgate.SessionEnd:
		s, u, err := m.resolve(ctx, ask.Session, ask.Host)
		if errors.Is(err, auth.ErrNoSession) {
			return hostgate.SessionAnswer{Clear: true}, nil // nothing to end: the cookie goes all the same
		}
		if err != nil {
			return sessionGone, nil
		}
		if !same || !m.sessions.CSRF(s, ask.Session, ask.CSRF) {
			return crossOrigin, nil
		}
		if err := m.sessions.End(ctx, ask.Session); err != nil {
			return sessionGone, nil
		}
		m.note(ctx, u.Name+" (browser "+client+")", "auth.session.end", ask.Host, "session "+auth.ShortID(s)+": signed out")
		return hostgate.SessionAnswer{Clear: true}, nil
	}
	return sessionRefusal(hostgate.APINotFound, rpc.CodeMethodNotFound, "app.not_found", "not found"), nil
}

// lost is the answer for a session that is not one: 401 and the cookie
// cleared; or, when the store failed, 500.
func (m *apiModule) lost(err error) hostgate.SessionAnswer {
	if errors.Is(err, auth.ErrNoSession) {
		a := noSession
		a.Clear = true
		return a
	}
	m.log.Error("app: a session could not be read", "err", err)
	return sessionGone
}

// note writes one finished entry to the audit log.
func (m *apiModule) note(ctx context.Context, actor, action, subject, outcome string) {
	id, err := m.aud.AuditAttempt(ctx, actor, action, subject)
	if err == nil {
		_ = m.aud.AuditResult(ctx, id, outcome)
	}
}

// sessionCall is one call of a browser session: link.api on an application's
// host.
func (m *apiModule) sessionCall(ctx context.Context, ask hostgate.APIAsk) hostgate.APIAnswer {
	if ask.Token != "" { // the gate never sends both; the core takes its word for nothing
		return refusal(hostgate.APIBadParam, rpc.CodeInvalidParams, "app.two_credentials", "a request carries a session or a token, not both")
	}
	if m.appHostOf(ask.Host) == "" || m.sessions == nil {
		return refusal(hostgate.APINotFound, rpc.CodeMethodNotFound, "api.not_found", "no such verb")
	}
	if !m.reachable(ask.Host, ask.Client) {
		return refusal(hostgate.APIForbidden, rpc.CodeAccessDenied, "app.not_allowed", "this address may not use this host")
	}
	s, u, err := m.resolve(ctx, ask.Session, ask.Host)
	switch {
	case errors.Is(err, auth.ErrNoSession):
		return refusal(hostgate.APIToken, rpc.CodeAccessDenied, "app.unauthorized", "sign in first")
	case err != nil:
		m.log.Error("app: a session could not be read", "err", err)
		return refusal(hostgate.APIInternal, rpc.CodeInternal, "", "internal error")
	}
	principal := "user:" + strconv.FormatInt(u.ID, 10)
	client := printable(ask.Client, 64)
	ctx = auth.WithSession(ctx, auth.SessionCall{Host: ask.Host, Cookie: ask.Session})
	signIn := refusal(hostgate.APIToken, rpc.CodeAccessDenied, "app.unauthorized", "sign in first")
	set := m.sessionSet(ask.Host)
	if ask.Verb == apiContracts {
		if u.MustChange { // what it may call, as below
			set = map[string]module.Verb{changePassphrase: set[changePassphrase]}
		}
		return m.listContracts(ctx, principal, set, signIn)
	}
	v, ok := set[ask.Verb]
	if !ok {
		return refusal(hostgate.APINotFound, rpc.CodeMethodNotFound, "api.not_found", "no such verb")
	}
	// The cookie alone runs nothing: every call is a POST, and each needs the
	// page's own origin and the second token it holds, reads included, so no
	// verb a session may call is ever reached from another site's page.
	if !m.sameOrigin(ask.Host, ask.Authority, ask.Origin, ask.FetchSite) || !m.sessions.CSRF(s, ask.Session, ask.CSRF) {
		return refusal(hostgate.APIForbidden, rpc.CodeAccessDenied, "app.cross_origin", "a change must come from this host's own page, with its token")
	}
	if u.MustChange && v.Verb != changePassphrase {
		return m.declared(hostgate.APIForbidden, auth.ErrMustChange)
	}
	// What asks for a fresh code: the last look before the verb runs, at the
	// session and the user as resolve read them for this call.
	asks := func(params []any) error {
		if v.NeedsFresh(params) && !m.sessions.Fresh(s, u) {
			return errFreshCode
		}
		return nil
	}
	return m.run(ctx, v, principal, asks, func(name string) string {
		return name + " (" + ask.Host + " " + client + ", session " + auth.ShortID(s) + ", request " + printable(ask.RequestID, 64) + ")"
	}, ask.Param, signIn)
}

// changePassphrase is the one verb of a user who must change the passphrase.
const changePassphrase = "auth.passphrase.change"

// sessionSet is the verbs a session of a kind of host may call: the session
// verbs, and on the app host, where every role signs in, those alone that are
// marked App, whatever their area.
func (m *apiModule) sessionSet(kind string) map[string]module.Verb {
	if kind == hostgate.HostAdmin {
		return m.sessionVerbs
	}
	return m.appVerbSet
}
