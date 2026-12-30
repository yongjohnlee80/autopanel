package gate

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// driveAt answers as the drive's process on a socket of its own, which the
// gate is told, until the test ends.
func driveAt(t *testing.T, h http.HandlerFunc) (sock string) {
	t.Helper()
	sock = filepath.Join(t.TempDir(), "drive.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	SetDriveSocket(sock)
	t.Cleanup(func() {
		SetDriveSocket("")
		_ = srv.Close()
	})
	return sock
}

// TestTheDrivesPathsGoToItsProcess: on the application's host alone, with
// what the core must check as the browser sent it and the client's address
// as the gate says it; and what the gate refuses never gets there.
func TestTheDrivesPathsGoToItsProcess(t *testing.T) {
	f := newAppFixture(t, &Apps{Host: appTestHost, Allow: []string{"192.0.2.0/24"}, AdminHost: adminTestHost, AdminAllow: []string{"192.0.2.0/24"}})
	f.api.drive = driveFiles(noTrust)
	var got atomic.Pointer[http.Request]
	var body atomic.Pointer[string]
	driveAt(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s := string(b)
		body.Store(&s)
		got.Store(r)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, "the process")
	})
	const up = "/v1/drive/upload/a%2Fticket"
	good := appReq{method: "PUT", path: up, body: "the bytes", cookie: "abc", header: map[string]string{"X-AP-CSRF": "word", "Origin": "https://" + appTestHost,
		"Sec-Fetch-Site": "same-origin", "X-Forwarded-For": "198.51.100.1", "X-Request-Id": "bad id\twith a tab"}}
	rec := f.do(good)
	r := got.Load()
	if rec.Code != http.StatusTeapot || rec.Body.String() != "the process" || r == nil {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if r.Method != "PUT" || r.URL.EscapedPath() != up || r.Host != appTestHost || *body.Load() != "the bytes" {
		t.Errorf("it came as %s %s of %s: %q", r.Method, r.URL.EscapedPath(), r.Host, *body.Load())
	}
	for k, want := range map[string]string{"X-AP-CSRF": "word", "Origin": "https://" + appTestHost, "Sec-Fetch-Site": "same-origin",
		"X-Forwarded-For": "192.0.2.1", "Cookie": SessionCookie + "=abc", "X-Request-Id": rec.Header().Get("X-Request-Id")} {
		if v := r.Header.Values(k); len(v) != 1 || v[0] != want || want == "" {
			t.Errorf("%s came as %q, want %q", k, v, want)
		}
	}
	for _, k := range []string{"Cache-Control", "Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Strict-Transport-Security"} {
		if v := rec.Header().Values(k); len(v) != 1 {
			t.Errorf("%s is answered %d times: %q", k, len(v), v)
		}
	}
	if rec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Error("the policy is not the process's")
	}
	if sessions, calls := f.asked(); len(sessions) != 0 || len(calls) != 0 {
		t.Errorf("the gate asked the core itself: %v %v", sessions, calls)
	}

	refused := func(what string, r appReq, code int, name string) {
		t.Helper()
		got.Store(nil)
		if rec := f.do(r); rec.Code != code || !strings.Contains(rec.Body.String(), `"`+name+`"`) || got.Load() != nil {
			t.Errorf("%s: %d %s, reached the process: %v", what, rec.Code, rec.Body.String(), got.Load() != nil)
		}
	}
	with := func(change func(*appReq)) appReq { r := good; r.header = map[string]string{}; change(&r); return r }
	refused("the admin host", with(func(r *appReq) { r.host = adminTestHost }), http.StatusNotFound, "api.not_found")
	refused("an address not let in", with(func(r *appReq) { r.from = "203.0.113.9:1" }), http.StatusForbidden, "app.not_allowed")
	refused("a token", with(func(r *appReq) { r.cookie = ""; r.header["Authorization"] = "Bearer x" }), http.StatusUnauthorized, "app.unauthorized")
	refused("a token and a session", with(func(r *appReq) { r.header["Authorization"] = "Bearer x" }), http.StatusBadRequest, "app.two_credentials")
	refused("a path that only starts", with(func(r *appReq) { r.path = "/v1/drivel/upload/x" }), http.StatusNotFound, "api.not_found")

	// The rate is the API's, and is the client's.
	limited := false
	for range 2000 {
		if rec := f.do(good); rec.Code == http.StatusTooManyRequests {
			limited = rec.Header().Get("Retry-After") != ""
			break
		}
	}
	if !limited {
		t.Error("no rate holds the drive's paths")
	}
	f.api.drive = nil
	f.api.rate = newRateTable(600, 100, 16, time.Now)
	refused("a gate with no drive", good, http.StatusNotFound, "app.not_found")
}

// TestADriveThatIsNotThere: with no socket named, or nobody at it, the page
// has an error it can read, and the gate names nothing of the host.
func TestADriveThatIsNotThere(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone.sock")
	defer SetDriveSocket("")
	for _, sock := range []string{"", gone} {
		SetDriveSocket(sock)
		rec := httptest.NewRecorder()
		driveFiles(noTrust).ServeHTTP(rec, httptest.NewRequest("GET", "https://"+appTestHost+"/v1/drive/file/1", nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"drive.unavailable"`) || rec.Header().Get("Retry-After") == "" ||
			rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "sock") {
			t.Errorf("at %q: %d %s %v", sock, rec.Code, rec.Body.String(), rec.Header())
		}
	}
}

// TestTheDrivesConnectionsAreBounded: as an upstream's, with an idle pool the
// ledger counts, given up before the process gives them up; and no time on
// the answer but the request's own clock.
func TestTheDrivesConnectionsAreBounded(t *testing.T) {
	driveAt(t, func(http.ResponseWriter, *http.Request) {})
	c, err := driveTransport.DialContext(context.Background(), "tcp", driveTransport.host+":80")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	recv, send, err := socketBuffersOf(raw)
	if err != nil {
		t.Fatal(err)
	}
	if recv > 2*upstreamRecvBuffer || send > 2*upstreamSendBuffer {
		t.Errorf("its buffers: %d and %d bytes", recv, send)
	}
	if driveTransport.MaxIdleConns != driveIdleConns || driveTransport.MaxIdleConnsPerHost != driveIdleConns ||
		driveTransport.IdleConnTimeout >= time.Minute || driveTransport.ResponseHeaderTimeout != 0 {
		t.Errorf("the transport: %+v", driveTransport)
	}
}

// moving is a body of size bytes, never held whole: a piece every so often,
// and then, after stop bytes, nothing until it is closed.
type moving struct {
	left, piece int64
	every       time.Duration
	stop        int64
	ended       chan struct{}
}

func (m *moving) Read(p []byte) (int, error) {
	if m.left == 0 {
		return 0, io.EOF
	}
	if m.stop > 0 && m.left <= m.stop {
		<-m.ended
		return 0, errors.New("the body was closed")
	}
	time.Sleep(m.every)
	n := min(int64(len(p)), m.left, m.piece)
	clear(p[:n])
	m.left -= n
	return int(n), nil
}

// uploadsThrough serves the drive's route over TLS under a clock of stall, as
// the gate does, and answers a sender of uploads over HTTP/1.1 or HTTP/2.
func uploadsThrough(t *testing.T, stall time.Duration, h2 bool) func(io.Reader, int64) (int, string, error) {
	t.Helper()
	srv := httptest.NewUnstartedServer(proxied(newInFlight(proxyInFlight, proxyPerClient), noTrust, stall, stall, driveFiles(noTrust)))
	srv.EnableHTTP2 = h2
	srv.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: h2Streams, MaxReceiveBufferPerStream: h2StreamWindow, MaxReceiveBufferPerConnection: h2ConnWindow, MaxReadFrameSize: h2FrameBytes}
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return func(body io.Reader, size int64) (int, string, error) {
		r, err := http.NewRequest(http.MethodPut, srv.URL+"/v1/drive/upload/x", body)
		if err != nil {
			return 0, "", err
		}
		r.ContentLength = size
		res, err := srv.Client().Do(r)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		if (res.ProtoMajor == 2) != h2 {
			return 0, "", errors.New("spoken over " + res.Proto)
		}
		b, err := io.ReadAll(res.Body)
		return res.StatusCode, string(b), err
	}
}

// TestAnUploadTheDriveRefusesIsNotWaitedFor: the drive's process refuses many
// uploads before it reads a byte of them (no session, no room, a name it will
// not take). Over HTTP/1.1 the sender is then still sending, or has stopped
// with the file half sent. The drive's route is a proxy as a route's is
// (forward), so it reads and answers at once.
//
//   - A sender that goes on sending has the refusal whole, long before its
//     file is sent, and is not made to send the rest.
//   - Whether it goes on or has stopped, the gate does not wait for the rest
//     of the upload: the connection is ended and its place given back.
//
// A sender that has stopped is ended at the request's limit without the
// refusal: the answer leaves with what the gate next reads of the upload
// (docs/decisions/limits.md, "Known and left").
func TestAnUploadTheDriveRefusesIsNotWaitedFor(t *testing.T) {
	const stall = 400 * time.Millisecond
	const said = "the drive has no room for this file"
	driveAt(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(said)))
		w.WriteHeader(http.StatusInsufficientStorage)
		_, _ = io.WriteString(w, said) // and not one byte of the upload read
	})
	ln, err := listenBounded(context.Background(), "127.0.0.1:0", 16, 16, noTrust)
	if err != nil {
		t.Fatal(err)
	}
	f := newInFlight(8, 8)
	srv := &http.Server{ConnContext: connContext, Handler: proxied(f, noTrust, stall, time.Minute, driveFiles(noTrust))}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	const file = 64 << 20
	for name, goesOn := range map[string]bool{"a sender that goes on sending": true, "a sender that has stopped": false} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			var sent atomic.Int64
			go func() { // the file named, a little of it, and then a little more every so often, or nothing
				piece := strings.Repeat("u", 1<<10)
				n, err := io.WriteString(conn, "PUT /v1/drive/upload/x HTTP/1.1\r\nHost: app.test\r\nContent-Length: "+strconv.Itoa(file)+"\r\n\r\n"+piece)
				sent.Add(int64(n))
				for goesOn && err == nil {
					time.Sleep(50 * time.Millisecond)
					n, err = io.WriteString(conn, piece)
					sent.Add(int64(n))
				}
			}()
			start := time.Now()
			_ = conn.SetReadDeadline(start.Add(5 * time.Second))
			got, err := io.ReadAll(conn) // until the gate ends the connection
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatalf("the connection was still open %s after the drive refused: the gate waits for the rest of the upload. It had answered %q", time.Since(start).Round(time.Millisecond), got)
			}
			if goesOn {
				if !strings.HasPrefix(string(got), "HTTP/1.1 507 ") || !strings.HasSuffix(string(got), said) {
					t.Fatalf("the drive's refusal did not reach the sender whole: %q (%v)", got, err)
				}
				if n := sent.Load(); n > 1<<20 {
					t.Fatalf("the sender sent %d KiB of a file that was refused before its first byte was read", n>>10)
				}
			}
			until(t, "the upload kept its place", func() bool { return f.now() == 0 })
		})
	}
}

// TestALargeUploadIsNotHeld: a file many times the heap the gate may use for
// one request goes through while the heap stays where it was.
func TestALargeUploadIsNotHeld(t *testing.T) {
	const size = 256 << 20
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			var most atomic.Uint64
			var before runtime.MemStats
			driveAt(t, func(w http.ResponseWriter, r *http.Request) {
				buf := make([]byte, 64<<10)
				var n, looked int64
				for {
					k, err := r.Body.Read(buf)
					n += int64(k)
					if n-looked >= 16<<20 {
						looked = n
						var now runtime.MemStats
						runtime.GC()
						runtime.ReadMemStats(&now)
						most.Store(max(most.Load(), now.HeapAlloc))
					}
					if err != nil {
						break
					}
				}
				if n != size {
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			send := uploadsThrough(t, 10*time.Second, h2)
			runtime.GC()
			runtime.ReadMemStats(&before)
			if code, _, err := send(&moving{left: size, piece: 1 << 20}, size); code != http.StatusOK || err != nil {
				t.Fatalf("%d %v", code, err)
			}
			if most.Load() == 0 || most.Load() > before.HeapAlloc+4<<20 { // the test's own ends of it are in this too
				t.Errorf("the heap went from %d KiB to %d KiB", before.HeapAlloc>>10, most.Load()>>10)
			}
		})
	}
}

// TestASlowUploadThatMovesIsNotEnded: one that takes many times the clock's
// limit, a little at a time, arrives whole; the control stops moving, and is
// ended within the limit and some.
func TestASlowUploadThatMovesIsNotEnded(t *testing.T) {
	const stall = 400 * time.Millisecond
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			ended := make(chan int64, 2)
			driveAt(t, func(w http.ResponseWriter, r *http.Request) {
				b, err := io.Copy(io.Discard, r.Body)
				ended <- b
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			send := uploadsThrough(t, stall, h2)
			began := time.Now()
			code, _, err := send(&moving{left: 40 << 10, piece: 1 << 10, every: 50 * time.Millisecond}, 40<<10)
			if took := time.Since(began); code != http.StatusOK || err != nil || took < 4*stall {
				t.Fatalf("slow but moving: %d %v in %v", code, err, took)
			}
			if n := <-ended; n != 40<<10 {
				t.Errorf("%d bytes arrived", n)
			}

			stuck := &moving{left: 40 << 10, piece: 1 << 10, stop: 20 << 10, ended: make(chan struct{})}
			done := make(chan int, 1)
			go func() { code, _, _ := send(stuck, 40<<10); done <- code }()
			select {
			case <-ended:
			case <-time.After(20 * stall):
				t.Error("one that stopped was not ended")
			}
			close(stuck.ended)
			select {
			case code := <-done:
				if code == http.StatusOK {
					t.Error("one that stopped was answered as whole")
				}
			case <-time.After(10 * time.Second):
				t.Error("its sender was never let go")
			}
		})
	}
}

// TestADownloadPassesAsItIs: a range's answer, its headers and its bytes.
func TestADownloadPassesAsItIs(t *testing.T) {
	want := bytes.Repeat([]byte("0123456789abcdef"), 64<<10)
	driveAt(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", r.Header.Get("Range"))
		w.Header().Set("ETag", `"7"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(want)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "https://"+appTestHost+"/v1/drive/file/7", nil)
	req.Header.Set("Range", "bytes=1-2")
	driveFiles(noTrust).ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Range") != "bytes=1-2" || rec.Header().Get("ETag") != `"7"` || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Errorf("%d %v, %d bytes", rec.Code, rec.Header(), rec.Body.Len())
	}
}

// TestASocketThatWasReplacedIsNotUsed: a connection kept warm to the socket
// the core named before serves no new request once the core names another, or
// none; nor does one that was in use as the word came, and which goes on to
// its end. For the drive and for the sites, whose transport is the same.
func TestASocketThatWasReplacedIsNotUsed(t *testing.T) {
	for name, tr := range map[string]*socketTransport{"the drive's": driveTransport, "the sites'": siteTransport} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { tr.set("") })
			hold, held := make(chan struct{}), make(chan struct{}, 1)
			closed := make(chan string, 64)
			serve := func(says string) string {
				sock := filepath.Join(t.TempDir(), "a.sock")
				l, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/slow" {
						held <- struct{}{}
						<-hold
					}
					_, _ = io.WriteString(w, says)
				}), ConnState: func(_ net.Conn, st http.ConnState) {
					if st == http.StateClosed {
						closed <- says
					}
				}}
				go func() { _ = srv.Serve(l) }()
				t.Cleanup(func() { _ = srv.Close() })
				return sock
			}
			ask := func(path string) (string, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://any.local"+path, nil)
				if err != nil {
					return "", err
				}
				res, err := tr.RoundTrip(r)
				if err != nil {
					return "", err
				}
				defer res.Body.Close()
				b, err := io.ReadAll(res.Body)
				if r.URL.Host != "any.local" {
					t.Error("the caller's request was changed")
				}
				return string(b), err
			}
			is := func(what, want string) {
				t.Helper()
				if got, err := ask("/"); got != want || err != nil {
					t.Errorf("%s: %q, %v; want %q", what, got, err, want)
				}
			}
			first, second := serve("first"), serve("second")
			tr.set(first)
			is("the first", "first") // and its connection stays, warm
			tr.set(filepath.Join(t.TempDir(), "nobody.sock"))
			select {
			case <-closed:
			case <-time.After(10 * time.Second):
				t.Error("the idle connection to it was not let go")
			}
			if got, err := ask("/"); err == nil {
				t.Errorf("a socket nobody is at answered %q", got)
			}
			tr.set(first)
			is("the first again", "first")
			tr.set("")
			if got, err := ask("/"); !errors.Is(err, tr.none) {
				t.Errorf("with no socket: %q, %v", got, err)
			}

			tr.set(first)
			slow := make(chan string, 1)
			go func() { got, err := ask("/slow"); slow <- fmt.Sprint(got, err) }()
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("the slow request never came")
			}
			tr.set(second)
			is("the second", "second")
			close(hold)
			if got := <-slow; got != "first<nil>" {
				t.Errorf("the one under way: %q", got)
			}
			for range 5 { // its connection is idle now, and the first's
				is("after the first was let go", "second")
			}
		})
	}
}

// TestAPathNamedAgainIsAnotherSocket: the core takes a socket away while a
// request is under way there, and names the same path again when another
// process listens at it. The old request ends where it began, and its
// connection, idle after the new one's, serves nothing.
func TestAPathNamedAgainIsAnotherSocket(t *testing.T) {
	for name, tr := range map[string]*socketTransport{"the drive's": driveTransport, "the sites'": siteTransport} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { tr.set("") })
			sock := filepath.Join(t.TempDir(), "a.sock")
			hold, held := make(chan struct{}), make(chan struct{}, 1)
			serve := func(says string) {
				l, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				l.(*net.UnixListener).SetUnlinkOnClose(false)
				srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/slow" {
						held <- struct{}{}
						<-hold
					}
					_, _ = io.WriteString(w, says)
				})}
				go func() { _ = srv.Serve(l) }()
				t.Cleanup(func() { _ = srv.Close() })
			}
			ask := func(path string) string {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://any.local"+path, nil)
				if err != nil {
					return err.Error()
				}
				res, err := tr.RoundTrip(r)
				if err != nil {
					return err.Error()
				}
				defer res.Body.Close()
				b, _ := io.ReadAll(res.Body)
				return string(b)
			}
			serve("old")
			tr.set(sock)
			slow := make(chan string, 1)
			go func() { slow <- ask("/slow") }()
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("the slow request never came")
			}
			tr.set("")
			if err := os.Remove(sock); err != nil {
				t.Fatal(err)
			}
			serve("new")
			tr.set(sock)
			if got := ask("/"); got != "new" {
				t.Fatalf("the path named again: %q", got)
			}
			close(hold)
			if got := <-slow; got != "old" {
				t.Errorf("the request under way: %q", got)
			}
			for range 10 { // the old connection was the last to become idle
				if got := ask("/"); got != "new" {
					t.Fatalf("a new request after it: %q", got)
				}
			}
			before := tr.host
			tr.set(sock)
			if tr.host != before {
				t.Error("the same path said again let its connections go")
			}
		})
	}
}
