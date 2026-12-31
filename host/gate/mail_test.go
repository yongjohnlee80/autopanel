package gate

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestTheMailboxsPathsGoToTheMailPage: on the application's host alone, with
// what the core must check as the browser sent it and the client's address as
// the gate says it. What the gate refuses never gets there, and the process's
// own policy is the answer's: a message's HTML has one that lets its links
// open.
func TestTheMailboxsPathsGoToTheMailPage(t *testing.T) {
	f := newAppFixture(t, &Apps{Host: appTestHost, Allow: []string{"192.0.2.0/24"}, AdminHost: adminTestHost, AdminAllow: []string{"192.0.2.0/24"}, DavHost: "dav.example.com"})
	f.api.mail = mailBox(noTrust)
	var got atomic.Pointer[http.Request]
	sock := filepath.Join(t.TempDir(), "mail.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r)
		w.Header().Set("Content-Security-Policy", "sandbox allow-popups")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "the page")
	})}
	go func() { _ = srv.Serve(l) }()
	SetMailSocket(sock)
	t.Cleanup(func() { SetMailSocket(""); _ = srv.Close() })

	good := appReq{method: "POST", path: "/v1/mail/list", body: "{}", cookie: "abc", header: map[string]string{"X-AP-CSRF": "word",
		"Origin": "https://" + appTestHost, "Sec-Fetch-Site": "same-origin", "X-Forwarded-For": "198.51.100.1"}}
	rec := f.do(good)
	r := got.Load()
	if rec.Code != 200 || rec.Body.String() != "the page" || r == nil || r.Host != appTestHost || r.URL.Path != "/v1/mail/list" {
		t.Fatalf("%d %q, %+v", rec.Code, rec.Body.String(), r)
	}
	for k, want := range map[string]string{"X-AP-CSRF": "word", "Origin": "https://" + appTestHost, "Sec-Fetch-Site": "same-origin", "X-Forwarded-For": "192.0.2.1", "Cookie": SessionCookie + "=abc"} {
		if v := r.Header.Values(k); len(v) != 1 || v[0] != want {
			t.Errorf("%s came as %q, want %q", k, v, want)
		}
	}
	if v := rec.Header().Values("Content-Security-Policy"); len(v) != 1 || v[0] != "sandbox allow-popups" {
		t.Errorf("the policy: %q", v)
	}
	if sessions, calls := f.asked(); len(sessions) != 0 || len(calls) != 0 {
		t.Errorf("the gate asked the core itself: %v %v", sessions, calls)
	}

	refused := func(what string, change func(*appReq), code int, name string) {
		t.Helper()
		q := good
		q.header = map[string]string{}
		change(&q)
		got.Store(nil)
		if rec := f.do(q); rec.Code != code || !strings.Contains(rec.Body.String(), `"`+name+`"`) || got.Load() != nil {
			t.Errorf("%s: %d %s, reached the process: %v", what, rec.Code, rec.Body.String(), got.Load() != nil)
		}
	}
	refused("the admin host", func(q *appReq) { q.host = adminTestHost }, 404, "api.not_found")
	refused("an address not let in", func(q *appReq) { q.from = "203.0.113.9:1" }, 403, "app.not_allowed")
	refused("a token", func(q *appReq) { q.cookie = ""; q.header["Authorization"] = "Bearer x" }, 401, "app.unauthorized")
	refused("a path that only starts", func(q *appReq) { q.path = "/v1/mailbox/list" }, 404, "api.not_found")
	refused("a request too large", func(q *appReq) { q.body = strings.Repeat("a", mailBody+1) }, 413, "mail.too_large")
	refused("a file too large", func(q *appReq) { q.path = mailUploadPath; q.body = strings.Repeat("a", mailUpload+1) }, 413, "mail.too_large")
	if rec := f.do(appReq{method: "POST", path: mailUploadPath, body: strings.Repeat("a", mailBody+1), cookie: "abc"}); rec.Code != 200 {
		t.Errorf("a file larger than an operation: %d", rec.Code)
	}
	// A mailbox's requests have a rate of their own, and leave the API's alone.
	f.api.rate = newRateTable(1, 1, 16, time.Now)
	taken := 0
	for ; taken < 2000 && f.do(good).Code == 200; taken++ {
	}
	if rec := f.do(good); taken < apiBurst+1 || rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("%d requests for a mailbox were taken, then %d", taken, rec.Code)
	}
	if _, ok := f.api.rate.take("192.0.2.1"); !ok {
		t.Error("they are counted as the API's")
	}
	f.api.mails = newRateTable(600, 100, 16, time.Now)
	f.api.mail = nil
	refused("a gate with no mail page", func(*appReq) {}, 404, "app.not_found")

	for _, sock := range []string{"", filepath.Join(t.TempDir(), "gone.sock")} {
		SetMailSocket(sock)
		rec := httptest.NewRecorder()
		mailBox(noTrust).ServeHTTP(rec, httptest.NewRequest("GET", "https://"+appTestHost+"/v1/mail/message/a/raw", nil))
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"mail.unavailable"`) || strings.Contains(rec.Body.String(), "sock") {
			t.Errorf("nobody at %q: %d %s", sock, rec.Code, rec.Body.String())
		}
	}
	if mailTransport.MaxIdleConns != mailIdleConns || mailTransport.IdleConnTimeout >= time.Minute {
		t.Errorf("the transport: %+v", mailTransport)
	}
}
