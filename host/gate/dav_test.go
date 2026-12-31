package gate

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const davTestHost = "files.example.com"

// davFixture is the devices' host over a process that knows one secret.
type davFixture struct {
	*appFixture
	asked atomic.Int64
	last  atomic.Pointer[http.Request]
	hold  chan struct{} // while it is open, a request to /slow waits
}

func newDavFixture(t *testing.T, allow ...string) *davFixture {
	t.Helper()
	f := &davFixture{appFixture: newAppFixture(t, &Apps{Host: appTestHost, DavHost: davTestHost, DavAllow: allow}), hold: make(chan struct{})}
	f.api.devices = newDavGuard(func() time.Time { return f.now })
	f.api.drive = driveFiles(noTrust)
	driveAt(t, func(w http.ResponseWriter, r *http.Request) {
		f.asked.Add(1)
		f.last.Store(r)
		if r.URL.Path == davPrefix+"/slow" {
			<-f.hold
		}
		_, secret, given := r.BasicAuth()
		switch {
		case !given:
			w.WriteHeader(http.StatusUnauthorized)
		case secret == "good":
			w.Header().Set(davKnown, "yes")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set(davKnown, "no")
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	return f
}

func (f *davFixture) as(secret, from string) *httptest.ResponseRecorder {
	r := appReq{method: "OPTIONS", path: "/", host: davTestHost, from: from + ":4000", header: map[string]string{}}
	if secret != "" {
		q, _ := http.NewRequest("GET", "/", nil)
		q.SetBasicAuth("ana", secret)
		r.header["Authorization"] = q.Header.Get("Authorization")
	}
	return f.do(r)
}

// TestADevicesRequestGoesToTheProcess: under a prefix of the gate's own, with
// its credentials and the client's address, and with no cookie; and what the
// process says of the credentials stays inside.
func TestADevicesRequestGoesToTheProcess(t *testing.T) {
	f := newDavFixture(t)
	q, _ := http.NewRequest("GET", "/", nil)
	q.SetBasicAuth("ana", "good")
	w := f.do(appReq{method: "PROPFIND", path: "/v1/drive/upload/a%2Fb%20c", host: davTestHost, cookie: "abc", body: "<x/>",
		header: map[string]string{"Authorization": q.Header.Get("Authorization"), "Depth": "1", "X-Forwarded-For": "198.51.100.1"}})
	r := f.last.Load()
	if w.Code != http.StatusNoContent || r == nil {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	if r.Method != "PROPFIND" || r.URL.EscapedPath() != davPrefix+"/v1/drive/upload/a%2Fb%20c" || r.Host != davTestHost || r.Header.Get("Depth") != "1" ||
		r.Header.Get("Authorization") != q.Header.Get("Authorization") || r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "192.0.2.1" {
		t.Errorf("it came as %s %s of %s, %v", r.Method, r.URL.EscapedPath(), r.Host, r.Header)
	}
	if _, there := w.Header()[http.CanonicalHeaderKey(davKnown)]; there {
		t.Error("the answer says whether the device was known")
	}
	if w := f.as("bad", "192.0.2.1"); w.Code != http.StatusUnauthorized || w.Header().Get(davKnown) != "" {
		t.Errorf("a refusal: %d, %v", w.Code, w.Header())
	}
}

// TestWhatNeverReachesTheProcess: a browser, an address that is not named, a
// request without TLS, and the application's host by the gate's own prefix.
func TestWhatNeverReachesTheProcess(t *testing.T) {
	f := newDavFixture(t, "192.0.2.0/24")
	for what, r := range map[string]appReq{
		"a page's call":       {method: "GET", path: "/", host: davTestHost, header: map[string]string{"Origin": "https://" + davTestHost}},
		"a browser's address": {method: "GET", path: "/", host: davTestHost, header: map[string]string{"Sec-Fetch-Mode": "navigate"}},
		"another address":     {method: "GET", path: "/", host: davTestHost, from: "203.0.113.5:9"},
	} {
		if w := f.do(r); w.Code != http.StatusForbidden || w.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: %d, %v", what, w.Code, w.Header())
		}
	}
	w := httptest.NewRecorder()
	sentOn := false
	f.api.notPlain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sentOn = true })).ServeHTTP(w, httptest.NewRequest("GET", "http://"+davTestHost+"/", nil))
	if w.Code != http.StatusBadRequest || sentOn {
		t.Errorf("without TLS: %d, sent on %v", w.Code, sentOn)
	}
	f.do(appReq{method: "GET", path: davPrefix + "/", cookie: "abc"})
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d requests reached the process", n)
	}
	if err := f.api.setApps(&Apps{DavHost: davTestHost}); err != nil || !f.api.isHost(davTestHost) || f.api.isHost(appTestHost) {
		t.Errorf("the devices' host alone: %v", err)
	}
}

// TestABadDeviceIsShutOut: five refusals in a minute with nothing proven, and
// the address waits a minute; another address feels nothing of it, and
// neither does one where a device was proven.
func TestABadDeviceIsShutOut(t *testing.T) {
	f := newDavFixture(t)
	for i := range davRefusals {
		if w := f.as("bad", "192.0.2.1"); w.Code != http.StatusUnauthorized {
			t.Fatalf("refusal %d: %d", i, w.Code)
		}
	}
	n := f.asked.Load()
	w := f.as("good", "192.0.2.1")
	if wait, _ := strconv.Atoi(w.Header().Get("Retry-After")); w.Code != http.StatusTooManyRequests || wait < 1 || wait > 61 || f.asked.Load() != n {
		t.Fatalf("after five: %d, wait %q, %d asked", w.Code, w.Header().Get("Retry-After"), f.asked.Load()-n)
	}
	if w := f.as("good", "192.0.2.2"); w.Code != http.StatusNoContent {
		t.Errorf("another address: %d", w.Code)
	}
	for i := range 3 * davUnproven { // more than an address with nothing proven may ask
		if w := f.as("bad", "192.0.2.2"); w.Code != http.StatusUnauthorized {
			t.Fatalf("beside a proven device, refusal %d: %d", i, w.Code)
		}
	}
	if w := f.as("good", "192.0.2.2"); w.Code != http.StatusNoContent {
		t.Errorf("the good device beside a bad one: %d", w.Code)
	}
	f.now = f.now.Add(davRefusedWait)
	if w := f.as("good", "192.0.2.1"); w.Code != http.StatusNoContent {
		t.Errorf("after the wait: %d", w.Code)
	}
	// what was proven is forgotten after its time
	f.now = f.now.Add(davProvenFor)
	for range davRefusals {
		f.as("bad", "192.0.2.2")
	}
	if w := f.as("bad", "192.0.2.2"); w.Code != http.StatusTooManyRequests {
		t.Errorf("five refusals long after a device was proven: %d", w.Code)
	}
}

// TestAnAddressWithNothingProvenIsSlow: requests with no credentials are held
// to twenty a minute, and are no refusals; a proven one's are not held to it.
func TestAnAddressWithNothingProvenIsSlow(t *testing.T) {
	f := newDavFixture(t)
	for i := range davUnproven {
		if w := f.as("", "192.0.2.1"); w.Code != http.StatusUnauthorized {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	if w := f.as("", "192.0.2.1"); w.Code != http.StatusTooManyRequests {
		t.Errorf("one more: %d", w.Code)
	}
	for i := range davBurst {
		if w := f.as("good", "192.0.2.2"); w.Code != http.StatusNoContent {
			t.Fatalf("a device's request %d: %d", i, w.Code)
		}
	}
	if w := f.as("good", "192.0.2.2"); w.Code != http.StatusTooManyRequests {
		t.Errorf("past the address's burst: %d", w.Code)
	}
	f.now = f.now.Add(time.Second)
	if w := f.as("good", "192.0.2.2"); w.Code != http.StatusNoContent {
		t.Errorf("a second later: %d", w.Code)
	}
}

// TestADevicesRequestsAtOnce: sixteen an address, and the places come back.
func TestADevicesRequestsAtOnce(t *testing.T) {
	f := newDavFixture(t)
	f.as("good", "192.0.2.1")
	q, _ := http.NewRequest("GET", "/", nil)
	q.SetBasicAuth("ana", "good")
	auth := map[string]string{"Authorization": q.Header.Get("Authorization")}
	var wg sync.WaitGroup
	was := f.asked.Load()
	for range davAddressAtOnce {
		wg.Go(func() { f.do(appReq{method: "GET", path: "/slow", host: davTestHost, header: auth}) })
	}
	for deadline := time.Now().Add(5 * time.Second); f.asked.Load() < was+davAddressAtOnce; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the slow requests never all began")
		}
	}
	if w := f.as("good", "192.0.2.1"); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "2" {
		t.Errorf("a seventeenth: %d", w.Code)
	}
	if w := f.as("good", "192.0.2.2"); w.Code != http.StatusNoContent {
		t.Errorf("another address beside them: %d", w.Code)
	}
	close(f.hold)
	wg.Wait()
	if w := f.as("good", "192.0.2.1"); w.Code != http.StatusNoContent {
		t.Errorf("after they ended: %d", w.Code)
	}
}

// TestTheGuardIsBounded: what it remembers of addresses never grows past its
// bound, one that must wait is the last to be forgotten, and one with a
// request under way never is.
func TestTheGuardIsBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := newDavGuard(func() time.Time { return now })
	g.max = 3
	refuse := func(key string) {
		for range davRefusals {
			if st, _ := g.admit(key); st != 0 {
				t.Fatalf("%s: %d", key, st)
			}
			g.tell(key, "no")
			g.done(key)
		}
	}
	refuse("bad")
	if st, _ := g.admit("busy"); st != 0 {
		t.Fatal(st)
	}
	for i := range 50 {
		now = now.Add(time.Second / 10)
		key := "k" + strconv.Itoa(i)
		if st, _ := g.admit(key); st != 0 {
			t.Fatalf("%s: %d", key, st)
		}
		g.tell(key, "yes")
		g.done(key)
	}
	if len(g.seen) > g.max || g.seen["busy"] == nil || g.seen["bad"] == nil {
		t.Errorf("%d remembered, the busy one %v, the one that must wait %v", len(g.seen), g.seen["busy"] != nil, g.seen["bad"] != nil)
	}
	if st, _ := g.admit("bad"); st != http.StatusTooManyRequests {
		t.Errorf("the one that must wait: %d", st)
	}
}

// TestARefusedDeviceIsNotWaitedFor: over a real listener, a request that is
// refused before it has a place, whose body never comes, ends within the
// refusal's time, and its connection with it.
func TestARefusedDeviceIsNotWaitedFor(t *testing.T) {
	defer func(d int64) { refusalWriteFor.Store(d) }(refusalWriteFor.Load())
	refusalWriteFor.Store(int64(300 * time.Millisecond))
	f := newDavFixture(t, "127.0.0.0/8")
	f.api.devices.rate = newRateTable(1, 1, 8, func() time.Time { return f.now })
	f.api.devices.rate.take("127.0.0.1") // the address's one request
	ln, err := listenBounded(context.Background(), "127.0.0.1:0", 8, 8, noTrust)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ConnContext: connContext, Handler: f.h}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	for what, c := range map[string]struct {
		header string
		code   string
	}{
		"a browser":         {"Origin: https://" + davTestHost + "\r\n", "403"},
		"too many requests": {"", "429"},
	} {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// More than the server reads by itself, announced and never sent whole.
		_, _ = io.WriteString(conn, "PUT /x HTTP/1.1\r\nHost: "+davTestHost+"\r\n"+c.header+"Content-Length: 1000\r\n\r\npart")
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		began := time.Now()
		got, err := io.ReadAll(conn)
		_ = conn.Close()
		if err != nil || !strings.HasPrefix(string(got), "HTTP/1.1 "+c.code) || !strings.Contains(string(got), "Connection: close") {
			t.Errorf("%s: %q, %v after %s", what, got, err, time.Since(began).Round(time.Millisecond))
		}
	}
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d requests reached the process", n)
	}
}

// TestAPlaceComesBackWhateverHappens: the process gone, the client gone, and
// a panic on the way.
func TestAPlaceComesBackWhateverHappens(t *testing.T) {
	f := newDavFixture(t)
	free := func(what string) {
		t.Helper()
		f.api.devices.mu.Lock()
		defer f.api.devices.mu.Unlock()
		for key, s := range f.api.devices.seen {
			if s.atOnce != 0 {
				t.Errorf("%s: %s holds %d", what, key, s.atOnce)
			}
		}
		if f.api.devices.atOnce != 0 {
			t.Errorf("%s: %d held in all", what, f.api.devices.atOnce)
		}
	}
	SetDriveSocket(t.TempDir() + "/none.sock")
	for range davRefusals + 1 { // no answer is no refusal: none of these shuts it out
		if w := f.as("good", "192.0.2.1"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("with no process: %d", w.Code)
		}
	}
	free("the process gone")
	f.api.drive = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	func() {
		defer func() { _ = recover() }()
		f.as("good", "192.0.2.1")
	}()
	free("a panic")
	f.api.drive = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "https://"+davTestHost+"/", nil).WithContext(ctx)
	req.RemoteAddr = "192.0.2.1:4000"
	time.AfterFunc(20*time.Millisecond, cancel)
	f.h.ServeHTTP(httptest.NewRecorder(), req)
	free("the client gone")
}

// TestAnIPv6HomeIsOneAddress: devices of one /64 share its limits, and a
// neighbour's have their own.
func TestAnIPv6HomeIsOneAddress(t *testing.T) {
	f := newDavFixture(t)
	for i := range davRefusals {
		f.as("bad", "[2001:db8:0:1::"+strconv.Itoa(i+1)+"]")
	}
	if w := f.as("good", "[2001:db8:0:1::ff]"); w.Code != http.StatusTooManyRequests {
		t.Errorf("the same /64: %d", w.Code)
	}
	if w := f.as("good", "[2001:db8:0:2::1]"); w.Code != http.StatusNoContent {
		t.Errorf("another /64: %d", w.Code)
	}
}
