package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/host/webmail"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// boxes is mail's module as the mail page's question reaches it: each user's
// mailbox, and who was asked for.
type boxes struct {
	of    map[int64]string
	asked []int64
}

func (b *boxes) WayIn(_ context.Context, user int64) mail.BoxAnswer {
	b.asked = append(b.asked, user)
	a, ok := b.of[user]
	if !ok {
		return mail.BoxAnswer{Status: mail.WayNoMailbox}
	}
	return mail.BoxAnswer{Status: mail.WayOK, Account: "acc-" + a, Address: a, Secret: "app_" + a}
}

// onlyFolders is a mailbox that says whose it is.
type onlyFolders struct {
	provider.Mailbox
	webmail.Answer
}

func (o onlyFolders) Address() string { return o.Answer.Address }
func (o onlyFolders) Folders(context.Context) ([]provider.Folder, error) {
	return []provider.Folder{{ID: "a", Name: "of " + o.Account}}, nil
}
func (o onlyFolders) HTML(context.Context, string) (string, error) {
	return "<p>of " + o.Account + "</p>", nil
}

// TestAMailboxIsItsSessionsUsers wires the mail page's process, its socket and
// the core's sessions together: only the mail server is faked. A request gets
// the mailbox of its own session's user, and one that a session's call would
// be refused for gets none, and asks mail for none.
func TestAMailboxIsItsSessionsUsers(t *testing.T) {
	f := newAppCore(t)
	ctx := context.Background()
	b := &boxes{of: map[int64]string{f.ids["vera"]: "vera@example.com", f.ids["neo"]: "neo@example.com"}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() { _ = webmail.ServeCore(l, mailCore{api: f.m, mail: b, log: quiet}) }()
	page := webmail.NewServer(webmail.NewClient(sock), func(a webmail.Answer) provider.Mailbox { return onlyFolders{Answer: a} }, webmail.DefaultLimits(), quiet)

	type req struct {
		method, path, cookie, csrf, origin, site, host, client string
	}
	ask := func(q req) (int, string) {
		r := httptest.NewRequest(q.method, "https://"+q.host+webmail.Prefix+q.path, strings.NewReader("{}"))
		r.Header.Set("X-Forwarded-For", q.client)
		for k, v := range map[string]string{"X-AP-CSRF": q.csrf, "Origin": q.origin, "Sec-Fetch-Site": q.site} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if q.cookie != "" {
			r.AddCookie(&http.Cookie{Name: hostgate.SessionCookie, Value: q.cookie})
		}
		w := httptest.NewRecorder()
		page.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	good := func(name string) req {
		cookie, csrf := f.signIn(t, hostgate.HostApp, name)
		return req{method: "POST", path: "box", cookie: cookie, csrf: csrf, origin: "https://" + webHost, site: "same-origin", host: webHost, client: "192.0.2.1"}
	}
	vera, neo, ada := good("vera"), good("neo"), good("ada")
	for q, want := range map[*req]string{&vera: "of acc-vera@example.com", &neo: "of acc-neo@example.com"} {
		if code, body := ask(*q); code != 200 || !strings.Contains(body, want) || strings.Contains(body, "app_") {
			t.Errorf("want %q: %d %s", want, code, body)
		}
	}
	if code, body := ask(ada); code != 404 || !strings.Contains(body, "mail.no_mailbox") {
		t.Errorf("a user with no mailbox: %d %s", code, body)
	}
	html := vera
	html.method, html.path, html.csrf, html.origin = "GET", "message/m/html", "", ""
	if code, body := ask(html); code != 200 || !strings.Contains(body, "of acc-vera") {
		t.Errorf("a frame's GET, with the cookie alone: %d %s", code, body)
	}

	b.asked = nil
	with := func(q req, change func(*req)) req { change(&q); return q }
	admin, _ := f.signIn(t, hostgate.HostAdmin, "neo")
	for what, c := range map[string]struct {
		q    req
		code int
	}{
		"no session":                   {with(vera, func(q *req) { q.cookie = "nobody" }), 401},
		"the admin host's session":     {with(neo, func(q *req) { q.cookie = admin }), 401},
		"no second token":              {with(vera, func(q *req) { q.csrf = "" }), 403},
		"another session's token":      {with(vera, func(q *req) { q.csrf = neo.csrf }), 403},
		"no origin":                    {with(vera, func(q *req) { q.origin = "" }), 403},
		"another origin":               {with(vera, func(q *req) { q.origin = "https://evil.example" }), 403},
		"another site":                 {with(vera, func(q *req) { q.site = "same-site" }), 403},
		"the admin host's address":     {with(vera, func(q *req) { q.host = adminHost }), 403},
		"a GET of another host":        {with(html, func(q *req) { q.host = "blog.example.com" }), 403},
		"a GET from another site":      {with(html, func(q *req) { q.site = "cross-site" }), 403},
		"a GET with no session at all": {with(html, func(q *req) { q.cookie = "" }), 401},
	} {
		if code, body := ask(c.q); code != c.code {
			t.Errorf("%s: %d %s; want %d", what, code, body, c.code)
		}
	}
	f.m.mu.Lock()
	f.m.app.Allow = []string{"198.51.100.0/24"} // not the requests' address
	f.m.mu.Unlock()
	if code, _ := ask(vera); code != 403 {
		t.Errorf("an address the host does not admit: %d", code)
	}
	if code, _ := ask(html); code != 403 {
		t.Errorf("its GET: %d", code)
	}
	f.m.mu.Lock()
	f.m.app.Allow = nil
	f.m.mu.Unlock()

	// One who must change a passphrase first, and a session that was ended.
	u, err := f.st.Users().AddUser(ctx, "newt", auth.RoleMember, nil, "v", true)
	if err != nil {
		t.Fatal(err)
	}
	f.ids["newt"], b.of[u.ID] = u.ID, "newt@example.com"
	if code, body := ask(good("newt")); code != 403 || !strings.Contains(body, "app.must_change") {
		t.Errorf("one who must change: %d %s", code, body)
	}
	if a := f.session(t, hostgate.SessionAsk{Op: hostgate.SessionEnd, Host: hostgate.HostApp, Authority: webHost, Session: vera.cookie, CSRF: vera.csrf,
		Origin: vera.origin, FetchSite: vera.site, Method: "DELETE", Client: vera.client}); a.Error != nil {
		t.Fatalf("signing out: %+v", a)
	}
	for _, q := range []req{vera, html} {
		if code, body := ask(q); code != 401 {
			t.Errorf("after signing out: %d %s", code, body)
		}
	}
	if len(b.asked) != 0 {
		t.Errorf("a refused request asked mail for the mailbox of %v", b.asked)
	}
}

// TestWhenTheMailPageRuns: once mail is set up and while the applications have
// a host; and the keeper is woken by a change of that and by nothing else.
func TestWhenTheMailPageRuns(t *testing.T) {
	f := newAppCore(t)
	ctx := context.Background()
	st, ok, fails := mail.State{}, false, error(nil)
	wanted := func(ctx context.Context) (bool, error) {
		return mailPageWanted(ctx, func(context.Context) (mail.State, bool, error) { return st, ok, fails }, f.m)
	}
	k := newKeeper(wanted, nil, nil)
	p := &mailPage{wanted: wanted, keeper: k}
	step := func(what string, want, woken bool) {
		t.Helper()
		for range 2 { // the second look finds nothing new
			p.look(ctx)
		}
		got := len(k.wake) == 1
		if got {
			<-k.wake
		}
		if on, _ := wanted(ctx); on != want || got != woken {
			t.Errorf("%s: wanted %v, woken %v; want %v, %v", what, on, got, want, woken)
		}
	}
	step("no mail", false, true) // the first look: what the last core left may run
	ok = true
	step("mail not set up yet", false, false)
	st.Bootstrapped = 1
	step("mail set up", true, true)
	fails = errors.New("the store")
	step("the store does not answer", false, false)
	fails = nil
	step("it answers again", true, false)
	f.m.mu.Lock()
	f.m.app.Host = ""
	f.m.mu.Unlock()
	step("the applications' host turned off", false, true)
	(&mailPage{wanted: wanted}).look(ctx) // a host with no unit
}
