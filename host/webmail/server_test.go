package webmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	coremail "github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// fakeCore knows sessions by their cookie, and keeps what it was asked.
type fakeCore struct {
	mu    sync.Mutex
	asked []Ask
	by    map[string]Answer
}

func (c *fakeCore) MailBox(_ context.Context, q Ask) Answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, q)
	if a, ok := c.by[q.Session]; ok {
		return a
	}
	return Answer{Status: Unauthorised}
}

// fakeBox is a mailbox of one message, "m1".
type fakeBox struct {
	Answer
	html string
	file func() io.ReadCloser
	size int64
	err  error
	*wrote
}

// wrote is what a mailbox was asked to write.
type wrote struct {
	mu      sync.Mutex
	drafts  []provider.Draft
	sent    []string
	changes []string
	up      string
	hold    chan struct{}     // when set, a send waits for it
	outcome *provider.Outcome // when set, what becomes of a send
}

func (b fakeBox) did(what string, a ...any) error {
	b.wrote.mu.Lock()
	defer b.wrote.mu.Unlock()
	b.changes = append(b.changes, strings.TrimSpace(what+" "+fmt.Sprintln(a...)))
	return b.err
}

func (b fakeBox) Upload(_ context.Context, r io.Reader, size int64) (string, error) {
	got, err := io.ReadAll(r)
	if err != nil || int64(len(got)) != size {
		return "", errors.Join(err, errors.New("cut"))
	}
	b.up = string(got)
	return "blob", b.err
}
func (b fakeBox) SaveDraft(_ context.Context, d provider.Draft) (string, error) {
	b.drafts = append(b.drafts, d)
	return "d1", b.err
}
func (b fakeBox) Send(ctx context.Context, id string) (provider.Outcome, error) {
	if b.hold != nil {
		<-b.hold
	}
	if ctx.Err() != nil {
		return provider.Outcome{}, ctx.Err()
	}
	b.wrote.mu.Lock()
	defer b.wrote.mu.Unlock()
	if b.err == nil {
		b.sent = append(b.sent, b.Answer.Address+" "+id)
	}
	if b.outcome != nil {
		return *b.outcome, b.err
	}
	return provider.Outcome{Sent: b.err == nil, Filed: b.err == nil}, b.err
}
func (b fakeBox) Move(_ context.Context, ids []string, folder string) error {
	return b.did("move", ids, folder)
}
func (b fakeBox) Mark(_ context.Context, ids []string, seen, flagged *bool) error {
	return b.did("mark", ids, seen != nil && *seen, flagged != nil)
}
func (b fakeBox) Delete(_ context.Context, ids []string) error { return b.did("delete", ids) }

func (b fakeBox) Address() string { return b.Answer.Address }
func (b fakeBox) Folders(context.Context) ([]provider.Folder, error) {
	return []provider.Folder{{ID: "a", Name: "Inbox", Role: "inbox", Total: 3, Unread: 1}}, b.err
}
func (b fakeBox) List(_ context.Context, folder, query string, from int) (provider.Page, error) {
	return provider.Page{Messages: []provider.Head{{ID: "m1", Subject: folder + "|" + query, Received: time.Unix(5, 0)}}, Total: from}, b.err
}
func (b fakeBox) Message(_ context.Context, id string) (provider.Message, error) {
	if id != "m1" {
		return provider.Message{}, provider.ErrNoMessage
	}
	return provider.Message{Head: provider.Head{ID: id}, Text: b.Answer.Address, HasHTML: true, Files: []provider.Attachment{{Name: "a.pdf", Size: 3}}}, b.err
}
func (b fakeBox) HTML(_ context.Context, id string) (string, error) {
	if id != "m1" {
		return "", provider.ErrNoMessage
	}
	return b.html, b.err
}
func (b fakeBox) File(_ context.Context, id string, n int) (provider.Attachment, io.ReadCloser, error) {
	if id != "m1" || n != 0 || b.err != nil {
		return provider.Attachment{}, nil, errors.Join(b.err, provider.ErrNoMessage)
	}
	return provider.Attachment{Name: "a\"\r\nX: y/é.html", Type: "text/html", Size: b.size}, b.file(), nil
}
func (b fakeBox) Raw(context.Context, string) (int64, io.ReadCloser, error) {
	return b.size, b.file(), nil
}

func text(s string) func() io.ReadCloser {
	return func() io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
}

type bench struct {
	*testing.T
	core *fakeCore
	srv  *Server
	ts   *httptest.Server
	box  fakeBox
	open []Answer
}

func newBench(t *testing.T, l Limits) *bench {
	b := &bench{T: t, core: &fakeCore{by: map[string]Answer{
		"ana": {Status: coremail.WayOK, Account: "A", Address: "ana@example.net", Secret: "app_a"},
		"ben": {Status: coremail.WayOK, Account: "B", Address: "ben@example.net", Secret: "app_b"}}},
		box: fakeBox{wrote: &wrote{}, html: "<p>x</p>", file: text("<script>x</script>")}}
	var mu sync.Mutex
	b.srv = NewServer(b.core, func(a Answer) provider.Mailbox {
		mu.Lock()
		defer mu.Unlock()
		b.open = append(b.open, a)
		box := b.box
		box.Answer = a
		return box
	}, l, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.ts = httptest.NewServer(b.srv)
	t.Cleanup(b.ts.Close)
	return b
}

func (b *bench) do(method, path, session, body string, head ...string) (*http.Response, string) {
	b.Helper()
	r, _ := http.NewRequest(method, b.ts.URL+Prefix+path, strings.NewReader(body))
	if session != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	}
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	return resp, string(got)
}

func errorName(body string) string {
	var e struct{ Error struct{ Name string } }
	_ = json.Unmarshal([]byte(body), &e)
	return e.Error.Name
}

// TestARequestIsAnsweredFromItsOwnSessionsMailbox: each request asks the core
// anew, with what the browser sent, and is answered from the mailbox the core
// named. A request that names an account is refused.
func TestARequestIsAnsweredFromItsOwnSessionsMailbox(t *testing.T) {
	b := newBench(t, DefaultLimits())
	for _, who := range []string{"ana", "ben", "ana"} {
		resp, body := b.do("POST", "message", who, `{"id":"m1"}`, "X-AP-CSRF", "tok", "Origin", "https://app.example.net", "Sec-Fetch-Site", "same-origin")
		if resp.StatusCode != 200 || !strings.Contains(body, `"text":"`+who+`@example.net"`) || resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %s", who, resp.StatusCode, body)
		}
		if strings.Contains(body, "app_") {
			t.Errorf("%s: the answer holds the app password: %s", who, body)
		}
	}
	if len(b.core.asked) != 3 || b.core.asked[0].CSRF != "tok" || b.core.asked[0].Origin != "https://app.example.net" || !b.core.asked[0].Call || b.core.asked[0].Authority == "" || b.core.asked[0].FetchSite != "same-origin" {
		t.Errorf("the core was asked %+v", b.core.asked)
	}
	if resp, body := b.do("POST", "message", "ana", `{"id":"m1","account":"B"}`); resp.StatusCode != 400 || errorName(body) != "mail.bad_request" {
		t.Errorf("a request that names an account: %d %s", resp.StatusCode, body)
	}
	if resp, body := b.do("POST", "list", "ana", `{"folder":"a","query":" words ","from":7}`); resp.StatusCode != 200 || !strings.Contains(body, `"subject":"a|words"`) || !strings.Contains(body, `"total":7`) {
		t.Errorf("a list: %d %s", resp.StatusCode, body)
	}
	if resp, body := b.do("POST", "box", "ana", ""); resp.StatusCode != 200 || !strings.Contains(body, `"address":"ana@example.net"`) || !strings.Contains(body, `"role":"inbox"`) {
		t.Errorf("the box: %d %s", resp.StatusCode, body)
	}
}

// TestWhatTheCoreRefusesIsRefused: every status but ok is an error of its own,
// and no mailbox is opened. Without a cookie the core is not asked.
func TestWhatTheCoreRefusesIsRefused(t *testing.T) {
	for status, want := range map[string]struct {
		code int
		name string
	}{
		Unauthorised: {401, "app.unauthorized"}, Forbidden: {403, "app.forbidden"}, CrossOrigin: {403, "app.cross_origin"}, MustChange: {403, "app.must_change"}, Busy: {503, "mail.busy"},
		coremail.WayNoMailbox: {404, "mail.no_mailbox"}, coremail.WayBroken: {404, "mail.broken"}, coremail.WayDisabled: {403, "mail.disabled"},
		coremail.WayUnavailable: {503, "mail.unavailable"}, "": {503, "mail.unavailable"}, "a new one": {503, "mail.unavailable"},
	} {
		b := newBench(t, DefaultLimits())
		b.core.by["ana"] = Answer{Status: status, Account: "A", Address: "a", Secret: "s"}
		for _, req := range [][2]string{{"POST", "box"}, {"POST", "list"}, {"POST", "message"}, {"GET", "message/m1/html"}, {"GET", "message/m1/raw"}, {"GET", "message/m1/file/0"}} {
			if resp, body := b.do(req[0], req[1], "ana", "{}"); resp.StatusCode != want.code || errorName(body) != want.name {
				t.Errorf("%q, %v: %d %s", status, req, resp.StatusCode, body)
			}
		}
		if len(b.open) != 0 {
			t.Errorf("%q: a mailbox was opened", status)
		}
	}
	b := newBench(t, DefaultLimits())
	if resp, _ := b.do("POST", "box", "", "{}"); resp.StatusCode != 401 || len(b.core.asked) != 0 {
		t.Errorf("no cookie: %d, the core asked %d times", resp.StatusCode, len(b.core.asked))
	}
}

// TestAGetIsThisPagesOwn: what carries no token is refused when a browser says
// that another site, or another part of the page than a frame, asks for it. An
// operation is a POST and what is read is a GET, and nothing else is there.
func TestAGetIsThisPagesOwn(t *testing.T) {
	b := newBench(t, DefaultLimits())
	for _, c := range []struct {
		method, path string
		head         []string
		want         int
	}{
		{"GET", "message/m1/html", []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "iframe"}, 200},
		{"GET", "message/m1/html", nil, 200},
		{"GET", "message/m1/html", []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "document"}, 403},
		{"GET", "message/m1/html", []string{"Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "iframe"}, 403},
		{"GET", "message/m1/raw", []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Dest", "document"}, 200},
		{"GET", "message/m1/raw", []string{"Sec-Fetch-Site", "same-site"}, 403},
		{"GET", "message/m1/file/0", []string{"Sec-Fetch-Site", "cross-site"}, 403},
		{"POST", "message/m1/raw", nil, 405}, {"GET", "box", nil, 405}, {"GET", "message", nil, 405},
		{"GET", "message/m1/file/00", nil, 404}, {"GET", "message/m1/file/-1", nil, 404}, {"GET", "message/m1/file/1", nil, 404}, {"GET", "message/m2/html", nil, 404},
		{"GET", "message/m1", nil, 404}, {"POST", "jmap", nil, 404}, {"GET", "send", nil, 405}, {"GET", "upload", nil, 405}, {"POST", "sends", nil, 404}, {"GET", "message/m1/raw/x", nil, 404}, {"GET", "", nil, 404},
	} {
		if resp, body := b.do(c.method, c.path, "ana", "", c.head...); resp.StatusCode != c.want {
			t.Errorf("%s %s %v: %d %s; want %d", c.method, c.path, c.head, resp.StatusCode, body, c.want)
		}
	}
	for _, q := range b.core.asked {
		if q.Call {
			t.Errorf("a GET is asked of the core as a call: %+v", q)
		}
	}
}

// TestWhatAStrangerSentIsNeverThisHostsPage: the HTML is the cleaned copy
// under a policy that runs and loads nothing; a file is a download, whatever
// its sender calls it.
func TestWhatAStrangerSentIsNeverThisHostsPage(t *testing.T) {
	b := newBench(t, DefaultLimits())
	b.box.html = `<p onclick="x()">Hi</p><script>x()</script><img src="https://evil.example/t.gif">`
	resp, body := b.do("GET", "message/m1/html", "ana", "")
	csp := resp.Header.Get("Content-Security-Policy")
	if resp.StatusCode != 200 || !strings.Contains(body, "<p>Hi</p>") || strings.Contains(body, "script") || strings.Contains(body, "evil") ||
		!strings.HasPrefix(csp, "sandbox allow-popups ") || strings.Contains(csp, "allow-scripts") || strings.Contains(csp, "allow-same-origin") || !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("the HTML: %d %q\n%s", resp.StatusCode, csp, body)
	}
	b.box.html = strings.Repeat(`"`, provider.MaxHTML)
	if resp, body := b.do("GET", "message/m1/html", "ana", ""); resp.StatusCode != 422 || errorName(body) != "mail.unreadable" || strings.Contains(resp.Header.Get("Content-Security-Policy"), "allow-popups") {
		t.Errorf("HTML too large once it is clean: %d %s", resp.StatusCode, body)
	}
	resp, body = b.do("GET", "message/m1/file/0", "ana", "")
	d := resp.Header.Get("Content-Disposition")
	if resp.StatusCode != 200 || body != "<script>x</script>" || resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		d != `attachment; filename="a___X_ y___.html"; filename*=UTF-8''a%22%0D%0AX%3A%20y%2F%C3%A9.html` || resp.Header.Get("X") != "" {
		t.Errorf("the file: %d, %q, %q", resp.StatusCode, d, body)
	}
}

// TestTheBoundsOfASession: requests a minute, transfers at once, a request's
// size, a file's size, and a file whose bytes stop coming.
func TestTheBoundsOfASession(t *testing.T) {
	b := newBench(t, Limits{Minute: 3, Each: 1, All: 1, Calls: 1, Waiting: 4 << 20, WaitingAll: 12 << 20, Stall: time.Second})
	at := time.Unix(1_000_000, 0)
	b.srv.now = func() time.Time { return at }
	for i := range 5 {
		if resp, _ := b.do("POST", "box", "ana", ""); (resp.StatusCode == 200) != (i < 3) || i >= 3 && resp.StatusCode != 429 {
			t.Errorf("request %d of the minute: %d", i+1, resp.StatusCode)
		}
	}
	if resp, _ := b.do("POST", "box", "ben", ""); resp.StatusCode != 200 {
		t.Errorf("another session is held to the first's: %d", resp.StatusCode)
	}
	at = at.Add(time.Minute)
	if resp, _ := b.do("POST", "box", "ana", ""); resp.StatusCode != 200 {
		t.Errorf("the next minute: %d", resp.StatusCode)
	}

	b = newBench(t, Limits{Minute: 100, Each: 1, All: 2, Calls: 1, Waiting: 4 << 20, WaitingAll: 12 << 20, Stall: 300 * time.Millisecond})
	if resp, body := b.do("POST", "list", "ana", `{"query":"`+strings.Repeat("a", maxBody)+`"}`); resp.StatusCode != 413 {
		t.Errorf("a request too large: %d %s", resp.StatusCode, body)
	}
	if resp, _ := b.do("POST", "list", "ana", `{"query":"`+strings.Repeat("a", maxQuery+1)+`"}`); resp.StatusCode != 400 {
		t.Errorf("a search too long: %d", resp.StatusCode)
	}
	b.box.size = maxFile + 1
	if resp, _ := b.do("GET", "message/m1/raw", "ana", ""); resp.StatusCode != 413 {
		t.Errorf("a file too large: %d", resp.StatusCode)
	}

	// A file that gives some bytes and then none: one place is held until the
	// stall ends it, and it ends as broken.
	pr, pw := io.Pipe()
	some := strings.Repeat("some", piece/4)
	b.box.size, b.box.file = 2*piece, func() io.ReadCloser { return pr }
	r, _ := http.NewRequest("GET", b.ts.URL+Prefix+"message/m1/raw", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "ana"})
	go func() { _, _ = pw.Write([]byte(some)) }()
	// The reader ends with its context, as the provider's does.
	real := b.srv.open
	b.srv.open = func(a Answer) provider.Mailbox { return ending{real(a), pr} }
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	if again, body := b.do("GET", "message/m1/raw", "ana", ""); again.StatusCode != 503 || errorName(body) != "mail.busy" {
		t.Errorf("a second transfer of one session: %d %s", again.StatusCode, body)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil || !strings.HasPrefix(some, string(got)) {
		t.Errorf("a file whose bytes stopped: %d bytes, %v; want it broken", len(got), err)
	}
	time.Sleep(50 * time.Millisecond)
	b.srv.mu.Lock()
	defer b.srv.mu.Unlock()
	if b.srv.all != 0 || len(b.srv.moving) != 0 {
		t.Errorf("places still held: %d, %v", b.srv.all, b.srv.moving)
	}
}

// ending closes a file when the request's context ends.
type ending struct {
	provider.Mailbox
	pr *io.PipeReader
}

func (e ending) Raw(ctx context.Context, id string) (int64, io.ReadCloser, error) {
	context.AfterFunc(ctx, func() { _ = e.pr.CloseWithError(ctx.Err()) })
	return e.Mailbox.Raw(ctx, id)
}

// TestTheSocketToTheCore: a question and its answer cross it whole; a core
// that is not there, says nothing, or answers less than its status promises
// opens no mailbox.
func TestTheSocketToTheCore(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	k := NewClient(sock)
	ctx := context.Background()
	if a := k.MailBox(ctx, Ask{Session: "ana"}); a != (Answer{Status: coremail.WayUnavailable}) {
		t.Errorf("no core: %+v", a)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	whole := Answer{Status: coremail.WayOK, Account: "A", Address: "ana@example.net", Secret: "app_a"}
	core := &fakeCore{by: map[string]Answer{"ana": whole, "half": {Status: coremail.WayOK, Account: "A", Address: "x"}, "none": {}, "gone": {Status: coremail.WayBroken}}}
	go func() { _ = ServeCore(l, core) }()
	q := Ask{Session: "ana", CSRF: "c", Origin: "o", FetchSite: "f", Authority: "h", Call: true}
	if a := k.MailBox(ctx, q); a != whole || core.asked[0] != q {
		t.Errorf("asked %+v, answered %+v", core.asked, a)
	}
	for session, want := range map[string]string{"half": coremail.WayUnavailable, "none": coremail.WayUnavailable, "gone": coremail.WayBroken, "who": Unauthorised, strings.Repeat("x", AskMessage): Unauthorised} {
		if a := k.MailBox(ctx, Ask{Session: session}); a != (Answer{Status: want}) {
			t.Errorf("%.10s: %+v; want %s", session, a, want)
		}
	}
}

// TestASlowBrowserHoldsNoPlace: an answer that nobody takes is given up, and
// its place among the calls is free while it waits.
func TestASlowBrowserHoldsNoPlace(t *testing.T) {
	b := newBench(t, Limits{Minute: 100, Each: 1, All: 1, Calls: 1, Waiting: 4 << 20, WaitingAll: 12 << 20, Stall: 2 * time.Second})
	b.box.html = "<p>" + strings.Repeat("words ", 100_000) + "</p>"
	c, err := net.Dial("tcp", b.ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.(*net.TCPConn).SetReadBuffer(4096)
	if _, err := io.WriteString(c, "GET "+Prefix+"message/m1/html HTTP/1.1\r\nHost: x\r\nCookie: "+sessionCookie+"=ana\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // its answer is ready, and is not read
	at := time.Now()
	if resp, _ := b.do("POST", "box", "ben", ""); resp.StatusCode != 200 || time.Since(at) > time.Second {
		t.Errorf("another's call meanwhile: %d after %s", resp.StatusCode, time.Since(at))
	}
}

// TestWhoAsksIsKnownBeforeTheBodyIsRead: a request with no live session is
// answered while its body has not come.
func TestWhoAsksIsKnownBeforeTheBodyIsRead(t *testing.T) {
	b := newBench(t, DefaultLimits())
	c, err := net.Dial("tcp", b.ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "POST "+Prefix+"list HTTP/1.1\r\nHost: x\r\nCookie: "+sessionCookie+"=nobody\r\nContent-Length: 9000\r\n\r\n{")
	got := make([]byte, 12)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "HTTP/1.1 401" {
		t.Errorf("answered %q, %v", got, err)
	}
}

// TestAnswersThatWaitAreCounted: slow browsers of one session hold its share of
// bytes and no more, others are answered meanwhile, and all is given back when
// they leave.
func TestAnswersThatWaitAreCounted(t *testing.T) {
	l := DefaultLimits()
	l.Minute, l.Stall = 1000, 3*time.Second
	b := newBench(t, l)
	b.box.html = strings.Repeat("words ", 170_000) // 1 MB
	ts := httptest.NewUnstartedServer(b.srv)
	ts.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		_ = c.(*net.TCPConn).SetWriteBuffer(16 << 10) // or the kernel would take a whole answer at once
		return ctx
	}
	ts.Start()
	defer ts.Close()
	var slow []net.Conn
	for range 12 {
		c, err := net.Dial("tcp", ts.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.(*net.TCPConn).SetReadBuffer(4096)
		_, _ = io.WriteString(c, "GET "+Prefix+"message/m1/html HTTP/1.1\r\nHost: x\r\nCookie: "+sessionCookie+"=ana\r\n\r\n")
		slow = append(slow, c)
	}
	held := func() (int, int) {
		b.srv.mu.Lock()
		defer b.srv.mu.Unlock()
		return b.srv.heldBy, len(b.srv.held)
	}
	most := 0
	look := func() {
		n, _ := held()
		most = max(most, n)
		time.Sleep(5 * time.Millisecond)
	}
	// The first answer is there when it is there: a busy machine takes its time.
	for deadline := time.Now().Add(10 * time.Second); most < 1<<20 && time.Now().Before(deadline); {
		look()
	}
	for range 100 { // then none of the others goes past the session's share
		look()
	}
	if most > l.Waiting || most < 1<<20 {
		t.Errorf("one session's answers held %d bytes; want some, and %d at most", most, l.Waiting)
	}
	if resp, _ := b.do("GET", "message/m1/html", "ben", ""); resp.StatusCode != 200 {
		t.Errorf("another session meanwhile: %d", resp.StatusCode)
	}
	for _, c := range slow {
		_ = c.Close()
	}
	for range 200 {
		if n, _ := held(); n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, who := held(); n != 0 || who != 0 {
		t.Errorf("after they left %d bytes are still counted, of %d sessions", n, who)
	}
}
