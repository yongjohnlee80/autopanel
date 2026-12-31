package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/drive/format"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// chunk is the tests' chunk: a part is two of them.
const chunk = 1 << 10

// wire is the core as the process reaches it, with the line between them the
// test's to cut.
type wire struct {
	hostdrive.Client
	mu      sync.Mutex
	down    bool          // no question is answered
	lost    int           // the commits still to be made whose answer is lost
	commits int           // how many were asked
	late    time.Duration // how long the core's answer to a commit is on its way
	before  func()        // runs before the next commit is asked
	mute    bool          // renewals alone are not answered
	renews  int           // how many were
	unsaid  bool          // whose an upload is, is not answered
}

func (l *wire) Unsent(ctx context.Context, objects []string) ([]string, hostdrive.Status, error) {
	l.mu.Lock()
	unsaid := l.unsaid
	l.mu.Unlock()
	if unsaid {
		return nil, "", hostdrive.ErrCoreDown
	}
	return l.Client.Unsent(ctx, objects)
}

func (l *wire) cut(down bool) { l.mu.Lock(); l.down = down; l.mu.Unlock() }
func (l *wire) isDown() bool  { l.mu.Lock(); defer l.mu.Unlock(); return l.down }

func (l *wire) Settings(ctx context.Context) (hostdrive.Settings, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Settings{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Settings(ctx)
}

func (l *wire) Claim(ctx context.Context, q hostdrive.ClaimAsk) (hostdrive.Claimed, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Claimed{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Claim(ctx, q)
}

func (l *wire) Renew(ctx context.Context, q hostdrive.AttemptAsk) (int64, hostdrive.Status, error) {
	l.mu.Lock()
	deaf := l.down || l.mute
	if !deaf {
		l.renews++
	}
	l.mu.Unlock()
	if deaf {
		return 0, "", hostdrive.ErrCoreDown
	}
	return l.Client.Renew(ctx, q)
}

func (l *wire) Commit(ctx context.Context, q hostdrive.CommitAsk) (hostdrive.File, hostdrive.Status, error) {
	l.mu.Lock()
	l.commits++
	before, lost, late := l.before, l.lost > 0, l.late
	l.before = nil
	if lost {
		l.lost--
	}
	l.mu.Unlock()
	if before != nil {
		before()
	}
	if l.isDown() {
		return hostdrive.File{}, "", hostdrive.ErrCoreDown
	}
	f, st, err := l.Client.Commit(ctx, q)
	select {
	case <-time.After(late):
	case <-ctx.Done(): // the process waits for it no more
		return hostdrive.File{}, "", hostdrive.ErrCoreDown
	}
	if lost {
		return hostdrive.File{}, "", hostdrive.ErrCoreDown
	}
	return f, st, err
}

func (l *wire) Read(ctx context.Context, q hostdrive.ReadAsk) (hostdrive.Source, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Source{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Read(ctx, q)
}

func (l *wire) Device(ctx context.Context, q hostdrive.DeviceAsk) (hostdrive.Device, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Device{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Device(ctx, q)
}

func (l *wire) Look(ctx context.Context, q hostdrive.LookAsk) (hostdrive.Look, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Look{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Look(ctx, q)
}

func (l *wire) Get(ctx context.Context, q hostdrive.GetAsk) (hostdrive.Source, hostdrive.Status, error) {
	if l.isDown() {
		return hostdrive.Source{}, "", hostdrive.ErrCoreDown
	}
	return l.Client.Get(ctx, q)
}

// process is the drive's process over the real core and a bucket in memory.
type process struct {
	*driveAsks
	t      *testing.T
	line   *wire
	bucket *memory.Store
	client *http.Client
	logs   *lockedBuffer
	stop   func()
	srv    *hostdrive.Server
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// quick are times a test can wait for.
func quick() hostdrive.Times {
	return hostdrive.Times{Renew: 60 * time.Millisecond, Lease: 700 * time.Millisecond, Margin: 100 * time.Millisecond, Upload: 20 * time.Second,
		Part: 5 * time.Second, Finish: 5 * time.Second, Check: 2 * time.Second, Again: 50 * time.Millisecond, Stall: 2 * time.Second}
}

func newProcess(t *testing.T, times hostdrive.Times, open func(storage.Store) storage.Store) *process {
	t.Helper()
	limits := coredrive.DefaultLimits()
	limits.Chunk = chunk
	return newProcessWith(t, limits, times, open)
}

func newProcessWith(t *testing.T, limits coredrive.Limits, times hostdrive.Times, open func(storage.Store) storage.Store) *process {
	t.Helper()
	return startProcess(t, newDriveAsksWith(t, limits), memory.New(), times, open)
}

// again is the process started once more, over the same core and bucket.
func (p *process) again() *process {
	p.t.Helper()
	return startProcess(p.t, p.driveAsks, p.bucket, quick(), nil)
}

func startProcess(t *testing.T, core *driveAsks, bucket *memory.Store, times hostdrive.Times, open func(storage.Store) storage.Store) *process {
	t.Helper()
	p := &process{driveAsks: core, t: t, bucket: bucket, logs: &lockedBuffer{}}
	p.line = &wire{Client: p.ask}
	srv := hostdrive.NewServer(p.line, func(s hostdrive.Settings) (storage.Store, error) {
		if s.Bucket != "files" || s.Secret != "S3cr3t-value" || len(s.Key) != format.KeySize {
			return nil, errors.New("not the settings that were kept")
		}
		if open != nil {
			return open(p.bucket), nil
		}
		return p.bucket, nil
	}, times, hostdrive.DefaultCounts(), slog.New(slog.NewTextHandler(p.logs, nil)))
	p.srv = srv
	sock := filepath.Join(t.TempDir(), "drive.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	p.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("the process ended with %v", err)
		}
	})
	t.Cleanup(p.stop)
	p.client = &http.Client{Transport: &http.Transport{DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
	t.Cleanup(p.client.CloseIdleConnections)
	return p
}

// member is someone signed in on the application host.
type member struct{ name, cookie, csrf string }

func (p *process) member(name string) member {
	p.t.Helper()
	c, x := p.signIn(p.t, hostgate.HostApp, name)
	return member{name, c, x}
}

func (p *process) ticket(m member, ask coredrive.Upload) string {
	p.t.Helper()
	h := auth.SessionHash(m.cookie)
	ticket, err := p.drive.Begin(context.Background(), p.ids[m.name], h[:], ask)
	if err != nil {
		p.t.Fatal(err)
	}
	return ticket
}

// put is an upload's request, as the page sends it and the gate passes it.
func (p *process) put(ctx context.Context, m member, ticket string, body io.Reader, length int64) *http.Request {
	r, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+webHost+hostdrive.UploadPath+ticket, body)
	if err != nil {
		p.t.Fatal(err)
	}
	r.ContentLength = length
	r.Header.Set("Cookie", hostgate.SessionCookie+"="+m.cookie)
	r.Header.Set("X-AP-CSRF", m.csrf)
	r.Header.Set("Origin", webOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	return r
}

type answered struct {
	status int
	body   []byte
	header http.Header
	err    error // the body's
}

func (a answered) name() string {
	var e struct {
		Error struct{ Name string }
	}
	_ = json.Unmarshal(a.body, &e)
	return e.Error.Name
}

func (p *process) do(r *http.Request) answered {
	p.t.Helper()
	res, err := p.client.Do(r)
	if err != nil {
		p.t.Fatalf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return answered{res.StatusCode, b, res.Header, err}
}

func (p *process) send(m member, ask coredrive.Upload, body []byte) answered {
	p.t.Helper()
	ask.Size = int64(len(body))
	return p.do(p.put(context.Background(), m, p.ticket(m, ask), bytes.NewReader(body), ask.Size))
}

// kept uploads a file and answers its number.
func (p *process) kept(m member, name string, body []byte) int64 {
	p.t.Helper()
	a := p.send(m, coredrive.Upload{Name: name}, body)
	var f hostdrive.File
	if a.status != http.StatusOK || json.Unmarshal(a.body, &f) != nil || f.ID == 0 || f.Name != name || f.Size != int64(len(body)) {
		p.t.Fatalf("the upload of %q: %d %s\n%s", name, a.status, a.body, p.logs)
	}
	return f.ID
}

func (p *process) get(m member, id int64, header ...string) *http.Request {
	r, err := http.NewRequest(http.MethodGet, "http://"+webHost+hostdrive.DownloadPath+strconv.FormatInt(id, 10), nil)
	if err != nil {
		p.t.Fatal(err)
	}
	r.Header.Set("Cookie", hostgate.SessionCookie+"="+m.cookie)
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	return r
}

// holds checks what is left of everything: how many objects and unfinished
// uploads the bucket has, and a member's figures.
func (p *process) holds(name string, objects, unfinished int, used, reserved int64) {
	p.t.Helper()
	ctx := context.Background()
	var o []string
	var u []storage.Unfinished
	var q, sums coredrive.Quota
	p.until("what is left of it", func() bool {
		o, _, _ = p.bucket.Objects(ctx, "")
		u, _, _ = p.bucket.Unfinished(ctx, "")
		q, sums, _ = p.drive.Figures(ctx, p.ids[name])
		return len(o) == objects && len(u) == unfinished && q.Used == used && q.Reserved == reserved && sums.Used == used && sums.Reserved == reserved
	}, func() string {
		return fmt.Sprintf("%d objects, %d unfinished, %+v, counted %+v; want %d, %d, used %d, reserved %d\n%s", len(o), len(u), q, sums, objects, unfinished, used, reserved, p.logs)
	})
}

func (p *process) until(what string, is func() bool, say func() string) {
	p.t.Helper()
	for end := time.Now().Add(10 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("%s never came: %s", what, say())
		}
	}
}

func (p *process) share(owner member, node int64, with, access string) {
	p.t.Helper()
	if err := p.drive.SetShare(context.Background(), p.ids[owner.name], node, with, access); err != nil {
		p.t.Fatal(err)
	}
}

func noise(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// TestFilesGoUpAndComeDown: every size about a chunk's and a part's edge,
// whole and by ranges, with the headers of a file that is saved and never
// shown; and the bucket holds none of the plaintext.
func TestFilesGoUpAndComeDown(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera, used := p.member("vera"), int64(0)
	for i, size := range []int{0, 1, chunk - 1, chunk, chunk + 1, 2 * chunk, 2*chunk + 1, 4 * chunk, 5*chunk + 7} {
		body := noise(size)
		id := p.kept(vera, fmt.Sprintf("f%d", i), body)
		used += int64(size)
		p.holds("vera", i+1, 0, used, 0)
		a := p.do(p.get(vera, id))
		if a.status != http.StatusOK || a.err != nil || !bytes.Equal(a.body, body) || a.header.Get("Content-Length") != strconv.Itoa(size) {
			t.Fatalf("%d bytes came down as %d of %d, %v", size, a.status, len(a.body), a.err)
		}
		for k, want := range map[string]string{"Content-Type": "application/octet-stream", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store",
			"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'; sandbox", "Cross-Origin-Resource-Policy": "same-origin", "Referrer-Policy": "no-referrer",
			"Content-Disposition": fmt.Sprintf(`attachment; filename="f%d"; filename*=UTF-8''f%d`, i, i), "Accept-Ranges": "bytes"} {
			if got := a.header.Get(k); got != want {
				t.Errorf("%s: %q, want %q", k, got, want)
			}
		}
		for _, span := range [][2]int{{0, 1}, {size - 1, size}, {chunk - 1, chunk + 1}, {chunk, size}, {1, size - 1}} {
			from, to := span[0], min(span[1], size)
			if from < 0 || from >= to {
				continue
			}
			a := p.do(p.get(vera, id, "Range", fmt.Sprintf("bytes=%d-%d", from, to-1)))
			if a.status != http.StatusPartialContent || !bytes.Equal(a.body, body[from:to]) || a.header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", from, to-1, size) ||
				a.header.Get("Content-Security-Policy") == "" || !strings.HasPrefix(a.header.Get("Content-Disposition"), "attachment;") {
				t.Errorf("%d bytes, from %d to %d: %d, %d bytes, %q", size, from, to, a.status, len(a.body), a.header.Get("Content-Range"))
			}
		}
		head := p.get(vera, id)
		head.Method = http.MethodHead
		if a := p.do(head); a.status != http.StatusOK || a.header.Get("Content-Length") != strconv.Itoa(size) || len(a.body) != 0 {
			t.Errorf("HEAD of %d bytes: %d, %v", size, a.status, a.header)
		}
	}
	secret := bytes.Repeat([]byte("the plaintext of a member "), 100)
	p.kept(vera, "secret", secret)
	names, _, _ := p.bucket.Objects(context.Background(), "")
	for _, n := range names {
		length, _ := p.bucket.Length(context.Background(), n)
		body, _, err := p.bucket.Read(context.Background(), n, 0, length)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(body); bytes.Contains(b, []byte("plaintext")) || strings.Contains(n, "secret") {
			t.Fatal("the bucket holds a file's bytes or its name in the clear")
		}
	}
}

// TestARangeOfAFile: what is one range, what is none, and what is past the
// end; and a browser that goes on with a content that was replaced gets the
// new file whole, never one file's end on another's beginning.
func TestARangeOfAFile(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera, body := p.member("vera"), noise(3000)
	id := p.kept(vera, "f", body)
	whole := func(h string) (string, int, []byte) { return h, http.StatusOK, body }
	for _, c := range []func() (string, int, []byte){
		func() (string, int, []byte) { return "bytes=2990-", 206, body[2990:] },
		func() (string, int, []byte) { return "bytes=-10", 206, body[2990:] },
		func() (string, int, []byte) { return "bytes=-9999", 206, body },
		func() (string, int, []byte) { return "bytes=10-99999999999999999999999", 206, body[10:] },
		func() (string, int, []byte) { return "bytes=3000-", 416, nil },
		func() (string, int, []byte) { return "bytes=99999999999999999999999-", 416, nil },
		func() (string, int, []byte) { return "bytes=-0", 416, nil },
		func() (string, int, []byte) { return whole("bytes=0-1,5-6") },
		func() (string, int, []byte) { return whole("bytes=9-3") },
		func() (string, int, []byte) { return whole("bytes=a-b") },
		func() (string, int, []byte) { return whole("lines=1-2") },
		func() (string, int, []byte) { return whole("bytes=-") },
		func() (string, int, []byte) { return whole("bytes=+1-2") },
	} {
		h, status, want := c()
		a := p.do(p.get(vera, id, "Range", h))
		if a.status != status || status != 416 && !bytes.Equal(a.body, want) {
			t.Errorf("%q: %d and %d bytes, want %d and %d", h, a.status, len(a.body), status, len(want))
		}
		if status == 416 && (a.header.Get("Content-Range") != "bytes */3000" || a.name() != "drive.no_range" || a.header.Get("Content-Disposition") != "" || a.header.Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("%q: %v, %s", h, a.header, a.body)
		}
	}
	mark := p.do(p.get(vera, id)).header.Get("ETag")
	if a := p.do(p.get(vera, id, "Range", "bytes=5-9", "If-Range", mark)); a.status != 206 || !bytes.Equal(a.body, body[5:10]) {
		t.Errorf("going on with the same content: %d", a.status)
	}
	next := noise(3000)
	if a := p.send(vera, coredrive.Upload{File: id}, next); a.status != 200 {
		t.Fatalf("the replacement: %d %s", a.status, a.body)
	}
	if a := p.do(p.get(vera, id, "Range", "bytes=5-9", "If-Range", mark)); a.status != 200 || !bytes.Equal(a.body, next) {
		t.Errorf("going on with a content that was replaced: %d, %d bytes", a.status, len(a.body))
	}
}

// TestANameNeverEndsTheHeader: each kind of name, and that no header but the
// expected ones appears.
func TestANameNeverEndsTheHeader(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera := p.member("vera")
	for name, want := range map[string]string{
		`a"b.txt`:              `attachment; filename="a_b.txt"; filename*=UTF-8''a%22b.txt`,
		`c:\x;y`:               `attachment; filename="c__x_y"; filename*=UTF-8''c%3A%5Cx%3By`,
		"보고서.pdf":              `attachment; filename="_________.pdf"; filename*=UTF-8''%EB%B3%B4%EA%B3%A0%EC%84%9C.pdf`,
		"100% (it's).html":     `attachment; filename="100_ (it's).html"; filename*=UTF-8''100%25%20%28it%27s%29.html`,
		`x"; filename="y.html`: `attachment; filename="x__ filename=_y.html"; filename*=UTF-8''x%22%3B%20filename%3D%22y.html`,
	} {
		a := p.do(p.get(vera, p.kept(vera, name, []byte("x"))))
		if got := a.header.Values("Content-Disposition"); len(got) != 1 || got[0] != want {
			t.Errorf("%q is sent as %q, want %q", name, got, want)
		}
	}
}

// TestABodyIsTheSizeThatWasAskedFor: one that is shorter or longer, with its
// length said or not, makes no file and leaves nothing.
func TestABodyIsTheSizeThatWasAskedFor(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera := p.member("vera")
	for _, size := range []int64{0, 10, 2 * chunk, 5 * chunk} {
		for _, got := range []int64{size - 1, size + 1, size + 3*chunk} {
			for _, said := range []bool{true, false} {
				if got < 0 {
					continue
				}
				length := int64(-1)
				if said {
					length = got
				}
				a := p.do(p.put(context.Background(), vera, p.ticket(vera, coredrive.Upload{Name: "f", Size: size}), io.LimitReader(rand.Reader, got), length))
				if a.status != http.StatusBadRequest || a.name() != "drive.bad_size" {
					t.Errorf("%d bytes for %d (said: %v): %d %s", got, size, said, a.status, a.body)
				}
				p.holds("vera", 0, 0, 0, 0)
			}
		}
	}
}

// TestATicketGoesUpOnce: of two uploads with one ticket at once, one makes
// the file.
func TestATicketGoesUpOnce(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera, body := p.member("vera"), noise(5*chunk)
	ticket := p.ticket(vera, coredrive.Upload{Name: "f", Size: int64(len(body))})
	got := make(chan answered, 2)
	for range 2 {
		r := p.put(context.Background(), vera, ticket, bytes.NewReader(body), int64(len(body)))
		go func() {
			res, err := p.client.Do(r)
			if err != nil { // refused while its body was still being sent
				got <- answered{err: err}
				return
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			got <- answered{status: res.StatusCode, body: b}
		}()
	}
	made := 0
	for range 2 {
		if a := <-got; a.status == http.StatusOK {
			made++
		} else if a.err == nil && a.name() != "drive.no_upload" {
			t.Errorf("the other: %d %s", a.status, a.body)
		}
	}
	if made != 1 {
		t.Fatalf("%d uploads of one ticket were kept", made)
	}
	p.holds("vera", 1, 0, int64(len(body)), 0)
}

// slowBody gives its first bytes, says so, and waits.
type slowBody struct {
	first []byte
	sent  chan struct{}
	more  chan struct{}
	once  sync.Once
}

func (b *slowBody) Read(p []byte) (int, error) {
	if len(b.first) > 0 {
		n := copy(p, b.first)
		b.first = b.first[n:]
		return n, nil
	}
	b.once.Do(func() { close(b.sent) })
	<-b.more
	return 0, io.ErrUnexpectedEOF
}

// TestABrowserThatGoes: before the last byte, the upload is given up; once
// the whole body is there, while the bucket finishes, the file is kept.
func TestABrowserThatGoes(t *testing.T) {
	for name, size := range map[string]int{"a small file": 100, "a file in parts": 5 * chunk} {
		t.Run(name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera, body := p.member("vera"), noise(size)
			ticket := p.ticket(vera, coredrive.Upload{Name: "f", Size: int64(size)})
			ctx, gone := context.WithCancel(context.Background())
			slow := &slowBody{first: bytes.Clone(body[:size-1]), sent: make(chan struct{}), more: make(chan struct{})}
			ended := make(chan error, 1)
			go func() { _, err := p.client.Do(p.put(ctx, vera, ticket, slow, int64(size))); ended <- err }()
			<-slow.sent
			p.holdsReserved("vera", int64(size)) // the control: it was there
			gone()
			close(slow.more) // Go's client waits for a read of the body it has begun
			if err := <-ended; err == nil {
				t.Fatal("the browser was not gone")
			}
			p.holds("vera", 0, 0, 0, 0)

			arrived, release := p.bucket.Hold()
			ctx, gone = context.WithCancel(context.Background())
			ticket = p.ticket(vera, coredrive.Upload{Name: "f", Size: int64(size)})
			go func() {
				_, err := p.client.Do(p.put(ctx, vera, ticket, bytes.NewReader(body), int64(size)))
				ended <- err
			}()
			<-arrived
			gone()
			if err := <-ended; err == nil {
				t.Fatal("the browser was not gone")
			}
			time.Sleep(50 * time.Millisecond) // the process has heard of it by now
			release()
			p.holds("vera", 1, 0, int64(size), 0)
		})
	}
}

func (p *process) holdsReserved(name string, want int64) {
	p.t.Helper()
	q, _, err := p.drive.Figures(context.Background(), p.ids[name])
	if err != nil || q.Reserved != want {
		p.t.Fatalf("reserved: %+v, %v; want %d", q, err, want)
	}
}

// TestABucketThatFails: a part cut off is sent again; a finish whose answer
// was lost is settled by the object; one that was refused, and a bucket out
// of reach, make no file and leave nothing the bucket can still be asked to
// remove.
func TestABucketThatFails(t *testing.T) {
	body := noise(5 * chunk)
	size := int64(len(body))
	for name, c := range map[string]struct {
		arm  func(*memory.Store)
		kept bool
	}{
		"a part cut off":          {(*memory.Store).PartCut, true},
		"a finish answered never": {(*memory.Store).FinishLost, true},
		"a finish refused":        {(*memory.Store).FinishRefused, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera := p.member("vera")
			c.arm(p.bucket)
			a := p.send(vera, coredrive.Upload{Name: "f"}, body)
			if c.kept {
				if a.status != 200 {
					t.Fatalf("%d %s\n%s", a.status, a.body, p.logs)
				}
				p.holds("vera", 1, 0, size, 0)
				return
			}
			if a.status != 503 || a.name() != "drive.failed" {
				t.Fatalf("%d %s", a.status, a.body)
			}
			p.holds("vera", 0, 0, 0, 0)
			p.kept(vera, "f", body) // and the next upload is made
		})
	}
	t.Run("out of reach", func(t *testing.T) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		id := p.kept(vera, "there", body)
		p.bucket.Down(errors.New("no route"))
		for _, b := range [][]byte{body, body[:10]} {
			if a := p.send(vera, coredrive.Upload{Name: "f"}, b); a.status != 503 {
				t.Errorf("an upload: %d %s", a.status, a.body)
			}
		}
		if a := p.do(p.get(vera, id)); a.status != 503 || a.name() != "drive.unavailable" || a.header.Get("Content-Disposition") != "" {
			t.Errorf("a download: %d %s", a.status, a.body)
		}
		p.bucket.Down(nil)
		p.holds("vera", 1, 0, size, 0)
	})
}

// TestACommitWithNoAnswer: said again with the same attempt, it is one file,
// counted once. When no answer ever comes, nothing is removed on a guess.
func TestACommitWithNoAnswer(t *testing.T) {
	steady := quick()
	steady.Lease = 20 * time.Second // the lease is not what this part is about
	p := newProcess(t, steady, nil)
	vera, body := p.member("vera"), noise(5*chunk)
	p.line.lost = 2
	id := p.kept(vera, "f", body)
	if p.line.commits != 3 {
		t.Errorf("%d commits were asked, want 3", p.line.commits)
	}
	p.holds("vera", 1, 0, int64(len(body)), 0)
	if a := p.do(p.get(vera, id)); !bytes.Equal(a.body, body) {
		t.Error("the file is not what was sent")
	}
	p = p.again() // with the short lease, which is what ends it
	p.line.mu.Lock()
	p.line.before = func() { p.line.cut(true) }
	p.line.mu.Unlock()
	a := p.send(vera, coredrive.Upload{Name: "g"}, body)
	if a.status != 503 || a.name() != "drive.unsure" {
		t.Fatalf("a commit never answered: %d %s", a.status, a.body)
	}
	p.line.cut(false)
	p.holds("vera", 2, 0, int64(len(body)), int64(len(body))) // the object stays, for the core to settle
}

// TestACommitWhoseAnswerIsLate: longer on its way than several renewals are
// apart, for a file of one part and of several. It is waited for: no renewal
// comes between, which the core would refuse, since the content is whole.
func TestACommitWhoseAnswerIsLate(t *testing.T) {
	for name, size := range map[string]int{"whole": 10, "in parts": 5 * chunk} {
		t.Run(name, func(t *testing.T) {
			times := quick()
			times.Lease, times.Renew = 20*time.Second, 5*time.Millisecond
			p := newProcess(t, times, nil)
			vera, body := p.member("vera"), noise(size)
			p.line.late = 20 * times.Renew
			for i := range 5 {
				if a := p.send(vera, coredrive.Upload{Name: fmt.Sprint("f", i)}, body); a.status != 200 {
					t.Fatalf("upload %d: %d %s", i, a.status, a.body)
				}
			}
			if p.line.commits != 5 {
				t.Errorf("%d commits were asked for 5 files", p.line.commits)
			}
		})
	}
}

// TestARightThatEndsBeforeTheCommit: the object is made, the commit refused,
// and the object removed again.
func TestARightThatEndsBeforeTheCommit(t *testing.T) {
	for name, size := range map[string]int{"whole": 10, "in parts": 5 * chunk} {
		t.Run(name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera, neo := p.member("vera"), p.member("neo")
			dir, err := p.drive.AddFolder(context.Background(), p.ids["vera"], 0, "ours")
			if err != nil {
				t.Fatal(err)
			}
			p.share(vera, dir.ID, "neo", "write")
			p.line.before = func() {
				if o, _, _ := p.bucket.Objects(context.Background(), ""); len(o) != 1 { // the control
					t.Errorf("%d objects before the commit", len(o))
				}
				p.share(vera, dir.ID, "neo", "none")
			}
			a := p.send(neo, coredrive.Upload{Folder: dir.ID, Name: "f"}, noise(size))
			if a.status != http.StatusConflict || a.name() != "drive.stopped" {
				t.Fatalf("%d %s", a.status, a.body)
			}
			p.holds("vera", 0, 0, 0, 0)
		})
	}
}

// TestALeaseIsKeptWhileSomethingMoves: a finish held past the lease is
// renewed and commits; a body that stops is not, and ends with it; a core
// that is gone extends nothing; and one the core has ended stops at its next
// word.
func TestALeaseIsKeptWhileSomethingMoves(t *testing.T) {
	size := int64(5 * chunk)
	begin := func(p *process, m member, body io.Reader) chan answered {
		got, r := make(chan answered, 1), p.put(context.Background(), m, p.ticket(m, coredrive.Upload{Name: "f", Size: size}), body, size)
		go func() {
			res, err := p.client.Do(r)
			if err != nil {
				got <- answered{err: err}
				return
			}
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			got <- answered{status: res.StatusCode, body: b, err: err}
		}()
		return got
	}
	t.Run("a long finish", func(t *testing.T) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		arrived, release := p.bucket.Hold()
		got := begin(p, vera, bytes.NewReader(noise(int(size))))
		<-arrived
		time.Sleep(quick().Lease * 2)
		release()
		if a := <-got; a.status != 200 {
			t.Fatalf("%d %s %v\n%s", a.status, a.body, a.err, p.logs)
		}
		p.holds("vera", 1, 0, size, 0)
	})
	t.Run("a finish past its own time", func(t *testing.T) {
		times := quick()
		times.Finish = 100 * time.Millisecond
		p := newProcess(t, times, nil)
		vera := p.member("vera")
		arrived, release := p.bucket.Hold()
		got := begin(p, vera, bytes.NewReader(noise(int(size))))
		<-arrived
		if a := <-got; a.status != 503 || a.name() != "drive.failed" {
			t.Fatalf("%d %s %v", a.status, a.body, a.err)
		}
		release()
		p.holds("vera", 0, 0, 0, 0)
	})
	stalled := func(t *testing.T, during func(p *process), want string) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		slow := &slowBody{first: noise(3 * chunk), sent: make(chan struct{}), more: make(chan struct{})}
		defer close(slow.more)
		began := time.Now()
		got := begin(p, vera, slow)
		<-slow.sent
		during(p)
		a := <-got
		if a.err == nil && a.name() != want { // an answer may meet a body still being sent
			t.Errorf("%d %s", a.status, a.body)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("it ended after %s", took)
		}
		p.line.cut(false)
		if want == "drive.stalled" {
			p.holds("vera", 0, 0, 0, 0)
		}
	}
	t.Run("a body that stops", func(t *testing.T) { stalled(t, func(*process) {}, "drive.stalled") })
	t.Run("ended by the core", func(t *testing.T) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		arrived, release := p.bucket.Hold()
		got := begin(p, vera, bytes.NewReader(noise(int(size))))
		<-arrived
		if err := p.drive.RemoveDrive(context.Background(), p.ids["ada"], "vera"); err != nil {
			t.Fatal(err)
		}
		if a := <-got; a.status != 409 || a.name() != "drive.stopped" {
			t.Errorf("%d %s %v", a.status, a.body, a.err)
		}
		release()
		p.holds("vera", 0, 0, 0, 0)
	})
	for name, n := range map[string]int{"a small file": 100, "a file in parts": int(size)} {
		t.Run("no renewal answered before the object is made, "+name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera, body := p.member("vera"), noise(n)
			mute := func(on bool) { p.line.mu.Lock(); p.line.mute = on; p.line.mu.Unlock() }
			mute(true)
			a := p.send(vera, coredrive.Upload{Name: "f"}, body)
			if a.status != http.StatusRequestTimeout {
				t.Errorf("%d %s", a.status, a.body)
			}
			if o, _, _ := p.bucket.Objects(context.Background(), ""); len(o) != 0 {
				t.Errorf("an object was made with no word of the core's: %v", o)
			}
			if p.line.commits != 0 {
				t.Errorf("%d commits were asked", p.line.commits)
			}
			p.holds("vera", 0, 0, 0, 0)
			// The control: answered in time, late or not, the file is made.
			got := begin(p, vera, bytes.NewReader(noise(int(size))))
			time.Sleep(150 * time.Millisecond)
			mute(false)
			if a := <-got; a.status != 200 {
				t.Errorf("answered at last: %d %s %v\nthe core: %s\nthe process: %s", a.status, a.body, a.err, p.log, p.logs)
			}
		})
	}
	t.Run("a core that is gone", func(t *testing.T) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		arrived, release := p.bucket.Hold()
		defer release()
		got := begin(p, vera, bytes.NewReader(noise(int(size))))
		<-arrived
		began := time.Now()
		p.line.cut(true)
		if a := <-got; a.status != http.StatusRequestTimeout {
			t.Errorf("%d %s %v", a.status, a.body, a.err)
		}
		if took := time.Since(began); took > quick().Lease+time.Second {
			t.Errorf("it went on for %s after the core was gone", took)
		}
	})
}

// slowly gives a browser's answer a little at a time.
func (p *process) slowly(r *http.Request, during func(read int)) (got []byte, err error) {
	p.t.Helper()
	res, err := p.client.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	b := make([]byte, 16<<10)
	for {
		n, err := res.Body.Read(b)
		got = append(got, b[:n]...)
		during(len(got))
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return got, err
		}
	}
}

// TestADownloadEndsWhenItMust: the right gone, the content replaced, the
// core gone, the bucket still: each ends a download that runs, short, so that
// the browser sees a transfer that broke. The control runs to its end under
// the same slow reading.
func TestADownloadEndsWhenItMust(t *testing.T) {
	body := noise(6 << 20) // more than the sockets hold
	for name, c := range map[string]struct {
		during func(p *process, vera member, id int64)
		whole  bool
	}{
		"nothing changes":      {func(*process, member, int64) {}, true},
		"the share ends":       {func(p *process, vera member, id int64) { p.share(vera, id, "neo", "none") }, false},
		"the content replaced": {func(p *process, vera member, id int64) { p.send(vera, coredrive.Upload{File: id}, []byte("new")) }, false},
		"the core is gone":     {func(p *process, _ member, _ int64) { p.line.cut(true) }, false},
		"the drive turned off": {func(p *process, _ member, _ int64) { _ = p.sw.Set(context.Background(), false) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera, neo := p.member("vera"), p.member("neo")
			id := p.kept(vera, "f", body)
			p.share(vera, id, "neo", "read")
			var once sync.Once
			got, err := p.slowly(p.get(neo, id), func(read int) {
				once.Do(func() { c.during(p, vera, id); time.Sleep(6 * quick().Again) })
			})
			if whole := err == nil && bytes.Equal(got, body); whole != c.whole {
				t.Errorf("%d of %d bytes, %v", len(got), len(body), err)
			}
			if !c.whole && (len(got) >= len(body) || !bytes.HasPrefix(body, got)) {
				t.Errorf("cut short it gave %d bytes, or not the file's", len(got))
			}
		})
	}
}

// broken is a bucket that hands back something else, or nothing.
type broken struct {
	storage.Store
	mu   sync.Mutex
	at   int64 // the byte of the object that is changed; -1: none
	hang bool  // a read gives its first bytes and stops
	mute bool  // a read gives nothing
}

type changed struct {
	io.ReadCloser
	b  *broken
	at int64
	c  context.Context
}

func (b *broken) Read(ctx context.Context, object string, from, to int64) (io.ReadCloser, int64, error) {
	body, n, err := b.Store.Read(ctx, object, from, to)
	if err != nil {
		return nil, 0, err
	}
	return &changed{body, b, from, ctx}, n, nil
}

func (c *changed) Read(p []byte) (int, error) {
	c.b.mu.Lock()
	hang, mute, at := c.b.hang, c.b.mute, c.b.at
	c.b.mu.Unlock()
	if mute || hang && c.at > chunk {
		<-c.c.Done()
		return 0, c.c.Err()
	}
	n, err := c.ReadCloser.Read(p)
	if at >= c.at && at < c.at+int64(n) {
		p[at-c.at] ^= 1
	}
	c.at += int64(n)
	return n, err
}

// TestAFileThatIsDamaged: a chunk that fails before any byte was sent is a
// status; one after is a response cut short with every byte before it right;
// both are recorded, by the content's number and never the file's name. A
// bucket that stops giving is ended by the stall's time.
func TestAFileThatIsDamaged(t *testing.T) {
	b := &broken{at: -1}
	times := quick()
	times.Stall = 300 * time.Millisecond
	p := newProcess(t, times, func(s storage.Store) storage.Store { b.Store = s; return b })
	vera, body := p.member("vera"), noise(3*chunk)
	id := p.kept(vera, "my-diary", body)
	set := func(at int64, hang bool) { b.mu.Lock(); b.at, b.hang = at, hang; b.mu.Unlock() }
	fetch := func(header ...string) (int, []byte, string, error) {
		res, err := p.client.Do(p.get(vera, id, header...))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		return res.StatusCode, got, answered{body: got}.name(), err
	}
	set(5, false)
	if a := p.do(p.get(vera, id, "Range", "bytes=0-9")); a.status != http.StatusBadGateway || a.header.Get("Content-Range") != "" || a.header.Get("ETag") != "" {
		t.Errorf("a range of a damaged chunk: %d %v", a.status, a.header)
	}
	if status, _, name, err := fetch(); status != http.StatusBadGateway || name != "drive.damaged" || err != nil {
		t.Errorf("the first chunk damaged: %d %q %v", status, name, err)
	}
	set(2*(chunk+format.Tag)+5, false)
	if status, got, _, err := fetch(); status != 200 || err == nil || !bytes.Equal(got, body[:2*chunk]) {
		t.Errorf("the third chunk damaged: %d, %d bytes, %v", status, len(got), err)
	}
	if status, got, _, err := fetch("Range", "bytes=0-99"); status != 206 || err != nil || !bytes.Equal(got, body[:100]) {
		t.Errorf("a range that does not touch it: %d, %d bytes, %v", status, len(got), err)
	}
	if n := strings.Count(p.logs.String(), "damaged or gone"); n != 3 || strings.Contains(p.logs.String(), "diary") {
		t.Errorf("recorded %d times:\n%s", n, p.logs)
	}
	set(-1, true)
	began := time.Now()
	if _, _, _, err := fetch(); err == nil || time.Since(began) > 3*time.Second {
		t.Errorf("a bucket that stopped: %v after %s", err, time.Since(began))
	}
	set(-1, false)
	names, _, _ := p.bucket.Objects(context.Background(), "")
	if err := p.bucket.Remove(context.Background(), names[0]); err != nil {
		t.Fatal(err)
	}
	if status, _, name, _ := fetch(); status != http.StatusBadGateway || name != "drive.damaged" {
		t.Errorf("the object gone: %d %q", status, name)
	}
}

// TestWhatTheProcessRefuses: before anything is asked of the bucket. A file
// that is hidden and one that is not there are the same bytes and headers.
func TestWhatTheProcessRefuses(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera, neo, ada := p.member("vera"), p.member("neo"), p.member("ada")
	id := p.kept(vera, "f", []byte("hidden"))
	for _, m := range []member{neo, ada} { // an administrator too
		hidden, none := p.do(p.get(m, id)), p.do(p.get(m, 1<<40))
		hidden.header.Del("Date")
		none.header.Del("Date")
		if hidden.status != 404 || none.status != 404 || !bytes.Equal(hidden.body, none.body) || fmt.Sprint(hidden.header) != fmt.Sprint(none.header) {
			t.Errorf("%s: hidden %d %s %v; none %d %s %v", m.name, hidden.status, hidden.body, hidden.header, none.status, none.body, none.header)
		}
	}
	if a := p.do(p.get(member{}, id)); a.status != 401 {
		t.Errorf("nobody: %d %s", a.status, a.body)
	}
	bare := p.put(context.Background(), vera, p.ticket(vera, coredrive.Upload{Name: "g", Size: 1}), strings.NewReader("x"), 1)
	bare.Header.Del("X-AP-CSRF")
	if a := p.do(bare); a.status != 403 {
		t.Errorf("an upload with no second token: %d %s", a.status, a.body)
	}
	for path, want := range map[string]int{"/v1/drive/": 404, "/v1/drive/file/": 404, "/v1/drive/file/x": 404, "/v1/drive/file/-1": 404, "/v1/drive/file/0": 404,
		"/v1/drive/file/01": 404, "/v1/drive/file/1/2": 404, "/v1/drive/upload/": 404, "/v1/drive/upload/a/b": 404, "/v1/drive/upload/abc": 405, "/": 404} {
		r := p.get(vera, 1)
		r.URL.Path = path
		if a := p.do(r); a.status != want || a.header.Get("X-Content-Type-Options") != "nosniff" || strings.Contains(string(a.body), "abc") {
			t.Errorf("GET %s: %d %s, want %d", path, a.status, a.body, want)
		}
	}
	del := p.get(vera, id)
	del.Method = http.MethodDelete
	if a := p.do(del); a.status != 405 || a.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("DELETE: %d", a.status)
	}
	if err := p.drive.Trash(context.Background(), p.ids["vera"], id); err != nil {
		t.Fatal(err)
	}
	if a := p.do(p.get(vera, id)); a.status != 409 || a.name() != "drive.trashed" {
		t.Errorf("one's own file in the trash: %d %s", a.status, a.body)
	}
	p.line.cut(true)
	for _, r := range []*http.Request{p.get(vera, id), p.put(context.Background(), vera, "t", strings.NewReader("x"), 1)} {
		if a := p.do(r); a.status != 503 || a.header.Get("Retry-After") == "" {
			t.Errorf("%s with no core: %d %s", r.Method, a.status, a.body)
		}
	}
}

// TestTransfersAtOnce: four downloads a member and eight in all; the next is
// told to come back, and one that ends makes room.
func TestTransfersAtOnce(t *testing.T) {
	times := quick()
	times.Stall = 10 * time.Second
	p := newProcess(t, times, nil)
	vera, neo, ada := p.member("vera"), p.member("neo"), p.member("ada")
	id := p.kept(vera, "f", noise(6<<20))
	p.share(vera, id, "neo", "read")
	p.share(vera, id, "ada", "read")
	var open []*http.Response
	start := func(m member) int {
		res, err := p.client.Do(p.get(m, id))
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != 200 {
			_ = res.Body.Close()
			return res.StatusCode
		}
		open = append(open, res) // its body is not read: it stays
		return 200
	}
	defer func() {
		for _, r := range open {
			_ = r.Body.Close()
		}
	}()
	for _, m := range []member{vera, neo} {
		for i := range 4 {
			if got := start(m); got != 200 {
				t.Fatalf("%s's download %d: %d", m.name, i+1, got)
			}
		}
		if m.name == "vera" {
			if got := start(vera); got != 503 {
				t.Errorf("a member's fifth: %d", got)
			}
		}
	}
	if got := start(ada); got != 503 {
		t.Errorf("the ninth in all: %d", got)
	}
	_ = open[0].Body.Close()
	open = open[1:]
	p.until("a place", func() bool { return start(ada) == 200 }, func() string { return "still busy" })
}

// TestAProcessThatStops: an upload under way is given up, and what it owes
// is done before the process ends.
func TestAProcessThatStops(t *testing.T) {
	p := newProcess(t, quick(), nil)
	vera := p.member("vera")
	slow := &slowBody{first: noise(3 * chunk), sent: make(chan struct{}), more: make(chan struct{})}
	defer close(slow.more)
	r := p.put(context.Background(), vera, p.ticket(vera, coredrive.Upload{Name: "f", Size: 5 * chunk}), slow, 5*chunk)
	go func() {
		if res, err := p.client.Do(r); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-slow.sent
	p.until("its first part", func() bool { u, _, _ := p.bucket.Unfinished(context.Background(), ""); return len(u) == 1 }, func() string { return "no upload" })
	began := time.Now()
	p.stop()
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("it took %s to stop", took)
	}
	// At once, with no wait: what it owed was done before it ended.
	uploads, _, _ := p.bucket.Unfinished(context.Background(), "")
	if q, _, err := p.drive.Figures(context.Background(), p.ids["vera"]); err != nil || q.Reserved != 0 || len(uploads) != 0 {
		t.Errorf("as it ended: %+v, %d unfinished, %v", q, len(uploads), err)
	}
	p.holds("vera", 0, 0, 0, 0)
}

// TestANewKeyOfTheBuckets: the process asks for the settings again when the
// core names a newer generation, and not at every request.
func TestANewKeyOfTheBuckets(t *testing.T) {
	opened := 0
	p := newProcess(t, quick(), func(s storage.Store) storage.Store { opened++; return s })
	vera := p.member("vera")
	id := p.kept(vera, "f", []byte("x"))
	p.kept(vera, "g", []byte("y"))
	if opened != 1 {
		t.Fatalf("the bucket was opened %d times", opened)
	}
	if _, err := p.keep.Set(context.Background(), coredrive.Bucket{Endpoint: "https://s3.example.com", Region: "auto", Name: "files", KeyID: "id2"}, "S3cr3t-value"); err != nil {
		t.Fatal(err)
	}
	if a := p.do(p.get(vera, id)); a.status != 200 || string(a.body) != "x" || opened != 2 {
		t.Errorf("after a new key: %d %q, opened %d times", a.status, a.body, opened)
	}
}

// TestUploadsAtOnceInTheProcess: with a core that lets more begin, the
// process still holds two a member and four in all. One too many is told so,
// its content is given up, and a place is free again only once an upload is
// wholly over.
func TestUploadsAtOnceInTheProcess(t *testing.T) {
	limits := coredrive.DefaultLimits()
	limits.Chunk, limits.UploadsMember, limits.UploadsAll = chunk, 20, 20
	times := quick()
	times.Lease, times.Stall = 20*time.Second, 20*time.Second // what is held stays held, however slow the machine
	p := newProcessWith(t, limits, times, nil)
	vera, neo, ada := p.member("vera"), p.member("neo"), p.member("ada")
	var bodies []*slowBody
	hold := func(m member) {
		slow := &slowBody{first: noise(3 * chunk), sent: make(chan struct{}), more: make(chan struct{})}
		r := p.put(context.Background(), m, p.ticket(m, coredrive.Upload{Name: fmt.Sprint("f", len(bodies)), Size: 5 * chunk}), slow, 5*chunk)
		go func() {
			if res, err := p.client.Do(r); err == nil {
				_ = res.Body.Close()
			}
		}()
		<-slow.sent
		bodies = append(bodies, slow)
		// Its place is taken before the bucket hears of it.
		p.until("the upload begun", func() bool { return len(p.uploads()) == len(bodies) }, func() string { return fmt.Sprint(len(p.uploads())) })
	}
	one := func(m member) answered { return p.send(m, coredrive.Upload{Name: "one"}, []byte("x")) }
	hold(vera)
	hold(vera)
	if a := one(vera); a.status != 503 || a.name() != "drive.busy" {
		t.Errorf("a member's third: %d %s", a.status, a.body)
	}
	p.holdsReserved("vera", 10*chunk) // the third gave back what it had reserved
	hold(neo)
	hold(neo)
	if a := one(ada); a.status != 503 {
		t.Errorf("the fifth in all: %d %s", a.status, a.body)
	}
	for _, b := range bodies {
		close(b.more)
	}
	p.holds("vera", 0, 0, 0, 0)
	p.until("a place", func() bool { return one(ada).status == 200 }, func() string { return "still busy" })
}

// TestAnObjectIsRemovedOnlyOnTheCoresWord: an upload that failed with the
// core out of reach leaves its object, which may be a file's for all the
// process knows; its parts, which no file is, are removed.
func TestAnObjectIsRemovedOnlyOnTheCoresWord(t *testing.T) {
	for name, size := range map[string]int{"whole": 10, "in parts": 5 * chunk} {
		t.Run(name, func(t *testing.T) {
			p := newProcess(t, quick(), nil)
			vera := p.member("vera")
			p.line.before = func() { p.line.cut(true) }
			if a := p.send(vera, coredrive.Upload{Name: "f"}, noise(size)); a.name() != "drive.unsure" {
				t.Fatalf("%d %s", a.status, a.body)
			}
			if o, _, _ := p.bucket.Objects(context.Background(), ""); len(o) != 1 {
				t.Errorf("%d objects are left", len(o))
			}
		})
	}
	t.Run("parts", func(t *testing.T) {
		p := newProcess(t, quick(), nil)
		vera := p.member("vera")
		slow := &slowBody{first: noise(3 * chunk), sent: make(chan struct{}), more: make(chan struct{})}
		r := p.put(context.Background(), vera, p.ticket(vera, coredrive.Upload{Name: "f", Size: 5 * chunk}), slow, 5*chunk)
		go func() {
			if res, err := p.client.Do(r); err == nil {
				_ = res.Body.Close()
			}
		}()
		<-slow.sent
		p.until("its first part", func() bool { u, _, _ := p.bucket.Unfinished(context.Background(), ""); return len(u) == 1 }, func() string { return "no upload" })
		p.line.cut(true)
		close(slow.more)
		p.until("no parts", func() bool { u, _, _ := p.bucket.Unfinished(context.Background(), ""); return len(u) == 0 }, func() string { return "parts are left" })
	})
}

// TestADownloadThatNeverBeganIsAnswered: a bucket that says nothing, and a
// core that takes its word back before a byte was sent, end the download, and
// the browser is told so. A connection that only closes would tell it
// nothing, and it may ask again by itself.
func TestADownloadThatNeverBeganIsAnswered(t *testing.T) {
	b := &broken{at: -1}
	times := quick()
	times.Stall = 100 * time.Millisecond
	p := newProcess(t, times, func(s storage.Store) storage.Store { b.Store = s; return b })
	vera := p.member("vera")
	id := p.kept(vera, "f", noise(3*chunk))
	b.mu.Lock()
	b.mute = true
	b.mu.Unlock()
	for range 10 {
		if a := p.do(p.get(vera, id)); a.status != http.StatusServiceUnavailable || a.name() != "drive.unavailable" || a.err != nil {
			t.Fatalf("a bucket that says nothing: %d %s %v", a.status, a.body, a.err)
		}
	}
	got := make(chan answered, 1)
	go func() { got <- p.do(p.get(vera, id)) }()
	time.Sleep(20 * time.Millisecond)
	p.line.cut(true)
	if a := <-got; a.status != http.StatusServiceUnavailable || a.err != nil {
		t.Errorf("a core that went: %d %s %v", a.status, a.body, a.err)
	}
}

// dav is a request of a device's, as the gate passes it on.
func (p *process) dav(method, path, user, secret string, header map[string]string) (*http.Response, []byte) {
	p.t.Helper()
	return p.davPut(method, path, user, secret, header, nil)
}

// davPut is dav with a body: its length is said when body is a bytes.Reader.
func (p *process) davPut(method, path, user, secret string, header map[string]string, body io.Reader) (*http.Response, []byte) {
	p.t.Helper()
	r, err := http.NewRequest(method, "http://"+davHost+hostdrive.DevicePath+path, body)
	if err != nil {
		p.t.Fatal(err)
	}
	r.SetBasicAuth(user, secret)
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	resp, err := p.client.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// TestADeviceReadsTheDrive: over the real core, store and bucket: it lists,
// reads a file whole and in part, and is cut off when it is revoked.
func TestADeviceReadsTheDrive(t *testing.T) {
	p := newProcess(t, quick(), nil)
	ctx := context.Background()
	if _, err := p.m.appSet(ctx, AppSettings{Host: webHost, AdminHost: adminHost, AdminAllow: []string{"198.51.100.0/24"}, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	vera := p.member("vera")
	body := bytes.Repeat([]byte("0123456789"), 5000)
	p.kept(vera, "Tax & more.txt", body)
	v, user, secret, err := p.drive.AddDevice(ctx, p.ids["vera"], coredrive.NewDevice{Name: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	resp, list := p.dav("PROPFIND", "/My%20files/", user, secret, map[string]string{"Depth": "1"})
	const at = "/My%20files/Tax%20&%20more.txt"
	if resp.StatusCode != http.StatusMultiStatus || !bytes.Contains(list, []byte("<D:href>/My%20files/Tax%20&amp;%20more.txt</D:href>")) || !bytes.Contains(list, []byte("<D:getcontentlength>50000</D:getcontentlength>")) {
		t.Fatalf("the listing: %d %s", resp.StatusCode, list)
	}
	resp, got := p.dav("GET", at, user, secret, nil)
	mark := resp.Header.Get("ETag")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, body) || mark == "" || resp.Header.Get("Last-Modified") == "" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("the file: %d, %d bytes, %v", resp.StatusCode, len(got), resp.Header)
	}
	for what, c := range map[string]struct {
		method string
		header map[string]string
		code   int
		body   []byte
	}{
		"a range":                 {"GET", map[string]string{"Range": "bytes=49995-"}, http.StatusPartialContent, body[49995:]},
		"a range of another one":  {"GET", map[string]string{"Range": "bytes=1-2", "If-Range": `"1000"`}, http.StatusOK, body},
		"what it has already":     {"GET", map[string]string{"If-None-Match": mark}, http.StatusNotModified, nil},
		"only if it is that one":  {"GET", map[string]string{"If-Match": `"1000"`}, http.StatusPreconditionFailed, nil},
		"and it is":               {"GET", map[string]string{"If-Match": `"1000", ` + mark}, http.StatusOK, body},
		"its head":                {"HEAD", nil, http.StatusOK, nil},
		"the wrong secret's file": {"GET", map[string]string{"Authorization": "Basic dmVyYTp3cm9uZw=="}, http.StatusUnauthorized, nil},
	} {
		resp, got := p.dav(c.method, at, user, secret, c.header)
		if resp.StatusCode != c.code || c.body != nil && !bytes.Equal(got, c.body) || c.code == http.StatusNotModified && len(got) != 0 {
			t.Errorf("%s: %d, %d bytes", what, resp.StatusCode, len(got))
		}
	}
	for _, path := range []string{"/", "/My%20files", "/My%20files/nothing"} {
		if resp, _ := p.dav("GET", path, user, secret, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}

	// Revoked while the bytes move: the transfer breaks.
	r, _ := http.NewRequest("GET", "http://"+davHost+hostdrive.DevicePath+at, nil)
	r.SetBasicAuth(user, secret)
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	big := bytes.Repeat([]byte("x"), 8<<20)
	p.kept(vera, "big", big)
	r.URL.Path, r.URL.RawPath = hostdrive.DevicePath+"/My files/big", ""
	slow, err := p.client.Do(r)
	if err != nil || slow.StatusCode != http.StatusOK {
		t.Fatalf("the big file: %v, %v", slow, err)
	}
	defer slow.Body.Close()
	if _, err := io.ReadFull(slow.Body, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := p.drive.RevokeDevice(ctx, p.ids["vera"], v.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // past the next question
	if n, err := io.Copy(io.Discard, slow.Body); err == nil {
		t.Errorf("a revoked device read the file to its end, %d bytes more", n)
	}
	if resp, _ := p.dav("PROPFIND", "/", user, secret, map[string]string{"Depth": "0"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a revoked device: %d", resp.StatusCode)
	}
}

// TestADeviceChangesTheDrive: over the real core and store: a folder made, a
// file moved into it, over another, and put in the trash; and what is refused.
func TestADeviceChangesTheDrive(t *testing.T) {
	p := newProcess(t, quick(), nil)
	ctx := context.Background()
	if _, err := p.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	vera := p.member("vera")
	p.kept(vera, "a.txt", []byte("one"))
	p.kept(vera, "b.txt", []byte("two"))
	_, user, secret, err := p.drive.AddDevice(ctx, p.ids["vera"], coredrive.NewDevice{Name: "laptop", Write: true})
	if err != nil {
		t.Fatal(err)
	}
	_, reader, readsOnly, err := p.drive.AddDevice(ctx, p.ids["vera"], coredrive.NewDevice{Name: "phone"})
	if err != nil {
		t.Fatal(err)
	}
	mark := func(path string) string {
		t.Helper()
		resp, _ := p.dav("HEAD", path, user, secret, nil)
		return resp.Header.Get("ETag")
	}
	a, b := mark("/My%20files/a.txt"), mark("/My%20files/b.txt")
	for _, c := range []struct {
		method, path string
		head         map[string]string
		code         int
	}{
		{"MKCOL", "/My%20files/Docs/", nil, 201},
		{"MKCOL", "/My%20files/docs", nil, 405},
		{"MKCOL", "/My%20files/none/x", nil, 409},
		{"MKCOL", "/My%20files/a%07b", nil, 400},
		{"MKCOL", "/new", nil, 403},
		{"MOVE", "/My%20files/a.txt", map[string]string{"Destination": "https://" + davHost + "/My%20files/Docs/a.txt", "If-Match": b}, 412},
		{"MOVE", "/My%20files/a.txt", map[string]string{"Destination": "https://" + davHost + "/My%20files/Docs/a.txt", "If-Match": a}, 201},
		{"MOVE", "/My%20files/b.txt", map[string]string{"Destination": "/My%20files/Docs/a.txt", "Overwrite": "F"}, 412},
		{"MOVE", "/My%20files/b.txt", map[string]string{"Destination": "/My%20files/Docs/a.txt", "If": "</My%20files/Docs/a.txt> ([" + b + "])"}, 412},
		{"MOVE", "/My%20files/b.txt", map[string]string{"Destination": "/My%20files/Docs/a.txt", "If": "</My%20files/Docs/a.txt> ([" + a + "])"}, 204},
		{"MOVE", "/My%20files/b.txt", map[string]string{"Destination": "/My%20files/c.txt"}, 404},
		{"MOVE", "/My%20files/Docs", map[string]string{"Destination": "/My%20files/Docs/in"}, 409},
		{"DELETE", "/My%20files", nil, 403},
		{"DELETE", "/My%20files/Docs", nil, 204},
		{"DELETE", "/My%20files/Docs", nil, 404},
	} {
		if resp, body := p.dav(c.method, c.path, user, secret, c.head); resp.StatusCode != c.code {
			t.Errorf("%s %s %v: %d %s, want %d", c.method, c.path, c.head, resp.StatusCode, body, c.code)
		}
	}
	if resp, _ := p.dav("MKCOL", "/My%20files/x", reader, readsOnly, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a device that reads: %d", resp.StatusCode)
	}
	l, err := p.drive.List(ctx, p.ids["vera"], "trash", 0, "")
	if err != nil || len(l.Nodes) != 2 {
		t.Errorf("the trash: %+v, %v", l.Nodes, err)
	}
	c := driveCore{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for err, want := range map[error]hostdrive.Status{coredrive.ErrTooDeep: hostdrive.Full, coredrive.ErrFolderFull: hostdrive.Full, coredrive.ErrTooManyNodes: hostdrive.Full,
		coredrive.ErrOtherDrive: hostdrive.OtherDrive, coredrive.ErrNotMember: hostdrive.SignIn, io.ErrUnexpectedEOF: hostdrive.Unavailable} {
		if st := c.changeStatus("move", err); st != want {
			t.Errorf("%v is answered %q, want %q", err, st, want)
		}
	}
}

// TestADeviceSavesFiles: over the real core, store and bucket: files of every
// size around a chunk and a part, of a length that is said and not, read back
// as they were sent; and the clutter of some systems, taken and not there.
func TestADeviceSavesFiles(t *testing.T) {
	p := newProcess(t, quick(), nil)
	ctx := context.Background()
	if _, err := p.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	p.member("vera")
	_, user, secret, err := p.drive.AddDevice(ctx, p.ids["vera"], coredrive.NewDevice{Name: "laptop", Write: true})
	if err != nil {
		t.Fatal(err)
	}
	used, objects := int64(0), 0
	for _, size := range []int{0, 1, chunk, 2 * chunk, 2*chunk + 1, 5*chunk + 7} {
		for _, said := range []string{"said", "not", "a mac"} {
			body := noise(size)
			var in io.Reader = bytes.NewReader(body)
			head := map[string]string{}
			if said != "said" {
				in = struct{ io.Reader }{in}
			}
			if said == "a mac" {
				head["X-Expected-Entity-Length"] = strconv.Itoa(size)
			}
			at := "/My%20files/" + strconv.Itoa(size) + "-" + strings.ReplaceAll(said, " ", "")
			resp, b := p.davPut("PUT", at, user, secret, head, in)
			if resp.StatusCode != http.StatusCreated || resp.Header.Get("ETag") == "" {
				t.Fatalf("%d bytes, %s: %d %s\n%s", size, said, resp.StatusCode, b, p.logs)
			}
			got, back := p.dav("GET", at, user, secret, nil)
			if got.StatusCode != http.StatusOK || !bytes.Equal(back, body) || got.Header.Get("ETag") != resp.Header.Get("ETag") {
				t.Errorf("%d bytes, %s: read back %d, %d bytes, %s", size, said, got.StatusCode, len(back), got.Header.Get("ETag"))
			}
			used, objects = used+int64(size), objects+1
		}
	}
	p.holds("vera", objects, 0, used, 0)

	put := func(what, path string, head map[string]string, body io.Reader, code int) *http.Response {
		t.Helper()
		resp, b := p.davPut("PUT", path, user, secret, head, body)
		if resp.StatusCode != code {
			t.Errorf("%s: %d %s, want %d", what, resp.StatusCode, b, code)
		}
		return resp
	}
	one := put("a file", "/My%20files/x", nil, strings.NewReader("one"), 201)
	put("over it, asked not to", "/My%20files/x", map[string]string{"If-None-Match": "*"}, strings.NewReader("two"), 412)
	two := put("over it", "/My%20files/x", map[string]string{"If-Match": one.Header.Get("ETag")}, strings.NewReader("two!"), 204)
	put("over what it is no more", "/My%20files/x", map[string]string{"If-Match": one.Header.Get("ETag")}, strings.NewReader("three"), 412)
	if resp, b := p.dav("GET", "/My%20files/x", user, secret, nil); string(b) != "two!" || resp.Header.Get("ETag") != two.Header.Get("ETag") {
		t.Errorf("it holds %q", b)
	}
	put("a folder's path", "/My%20files", nil, strings.NewReader("x"), 405)
	put("no folder", "/My%20files/none/x", nil, strings.NewReader("x"), 409)
	put("a part of a file", "/My%20files/x", map[string]string{"Content-Range": "bytes 0-1/4"}, strings.NewReader("x"), 400)
	put("a length that is none", "/My%20files/x", map[string]string{"X-Expected-Entity-Length": "-4"}, struct{ io.Reader }{strings.NewReader("x")}, 400)
	put("a length that is not its own", "/My%20files/x", map[string]string{"X-Expected-Entity-Length": "9"}, struct{ io.Reader }{strings.NewReader("x")}, 400)
	used, objects = used+7, objects+2
	p.holds("vera", objects, 0, used, 0)

	date := one.Header.Get("Date")
	past := map[string]string{"If-Unmodified-Since": "Thu, 01 Jan 2015 00:00:00 GMT"}
	put("over what is younger", "/My%20files/x", past, strings.NewReader("three"), 412)
	for _, method := range []string{"GET", "DELETE", "MOVE"} {
		head := map[string]string{"If-Unmodified-Since": past["If-Unmodified-Since"], "Destination": "/My%20files/y"}
		if resp, _ := p.dav(method, "/My%20files/x", user, secret, head); resp.StatusCode != http.StatusPreconditionFailed {
			t.Errorf("%s of what is younger: %d", method, resp.StatusCode)
		}
	}
	if resp, _ := p.dav("GET", "/My%20files/x", user, secret, map[string]string{"If-Unmodified-Since": date}); date != "" && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPreconditionFailed {
		t.Errorf("GET by its age: %d", resp.StatusCode)
	}

	codes := func(at, depth string, want map[string]int) {
		t.Helper()
		for _, method := range []string{"GET", "PROPFIND", "MKCOL", "DELETE"} {
			if resp, _ := p.dav(method, at, user, secret, map[string]string{"Depth": depth}); resp.StatusCode != want[method] {
				t.Errorf("%s %s: %d, want %d", method, at, resp.StatusCode, want[method])
			}
		}
	}
	for _, name := range []string{".DS_Store", "._x", "Thumbs.db", "~$letter.docx"} {
		put(name, "/My%20files/"+name, nil, strings.NewReader("clutter"), 201)
		codes("/My%20files/"+name, "0", map[string]int{"GET": 404, "PROPFIND": 404, "MKCOL": 403, "DELETE": 204})
	}
	put("a Mac's own", "/My%20files/.Trashes/501", nil, strings.NewReader("clutter"), 201)
	codes("/My%20files/.Trashes/501", "0", map[string]int{"GET": 404, "PROPFIND": 404, "MKCOL": 201, "DELETE": 204})
	// A folder can have a file's litter name: the page makes one, and what is sent
	// into it is kept. Where there is none it is refused, never thrown away.
	put("into a folder that is not there", "/My%20files/~$old/report", nil, strings.NewReader("kept"), 409)
	if _, err := p.drive.AddFolder(ctx, p.ids["vera"], 0, "~$old"); err != nil {
		t.Fatal(err)
	}
	put("into one that is", "/My%20files/~$old/report", nil, strings.NewReader("kept"), 201)
	if _, b := p.dav("GET", "/My%20files/~$old/report", user, secret, nil); string(b) != "kept" {
		t.Errorf("it holds %q", b)
	}
	used, objects = used+4, objects+1
	if resp, _ := p.dav("DELETE", "/My%20files/~$old", user, secret, map[string]string{"Depth": "0"}); resp.StatusCode != http.StatusPreconditionFailed {
		t.Errorf("a folder without what is in it: %d", resp.StatusCode)
	}
	put("too much clutter", "/My%20files/._big", nil, io.LimitReader(zeros{}, 17<<20), 413)
	if resp, _ := p.dav("MOVE", "/My%20files/x", user, secret, map[string]string{"Destination": "/My%20files/._x"}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a file made clutter: %d", resp.StatusCode)
	}
	if _, err := p.drive.AddFolder(ctx, p.ids["vera"], 0, ".Trashes"); err != nil { // as the page can
		t.Fatal(err)
	}
	if _, list := p.dav("PROPFIND", "/My%20files/", user, secret, map[string]string{"Depth": "1"}); bytes.Contains(list, []byte("Trashes")) || !bytes.Contains(list, []byte("/My%20files/~$old/")) || !bytes.Contains(list, []byte("/My%20files/x<")) {
		t.Errorf("the list: %s", list)
	}
	p.holds("vera", objects, 0, used, 0)
}

// zeros never ends.
type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// TestADevicesUploadThatCantGoOn: one that did not say its size and runs past
// the quota or the largest file, one whose device is revoked while it sends,
// and one whose folder is another by its commit. Nothing is left of any.
func TestADevicesUploadThatCantGoOn(t *testing.T) {
	limits := coredrive.DefaultLimits()
	limits.Chunk, limits.Quota, limits.File, limits.Ahead = chunk, 20*chunk, 15*chunk, 3*chunk
	p := newProcessWith(t, limits, quick(), nil)
	ctx := context.Background()
	if _, err := p.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	vera := p.member("vera")
	id := p.ids["vera"]
	p.kept(vera, "there", noise(8*chunk))
	device := func() (coredrive.Device, string, string) {
		t.Helper()
		v, user, secret, err := p.drive.AddDevice(ctx, id, coredrive.NewDevice{Name: "laptop", Write: true})
		if err != nil {
			t.Fatal(err)
		}
		return v, user, secret
	}
	v, user, secret := device()
	send := func(what string, body io.Reader, code int) {
		t.Helper()
		if resp, b := p.davPut("PUT", "/My%20files/x", user, secret, nil, struct{ io.Reader }{body}); resp.StatusCode != code {
			t.Errorf("%s: %d %s, want %d", what, resp.StatusCode, b, code)
		}
		p.holds("vera", 1, 0, 8*chunk, 0)
	}
	send("past the quota", bytes.NewReader(noise(13*chunk)), 507)
	if err := p.drive.Purge(ctx, id, func() int64 {
		l, err := p.drive.List(ctx, id, "", 0, "")
		if err != nil || len(l.Nodes) != 1 {
			t.Fatal(l, err)
		}
		if err := p.drive.Trash(ctx, id, l.Nodes[0].ID); err != nil {
			t.Fatal(err)
		}
		return l.Nodes[0].ID
	}(), false); err != nil {
		t.Fatal(err)
	}
	if err := p.srv.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	p.holds("vera", 0, 0, 0, 0)
	if resp, b := p.davPut("PUT", "/My%20files/x", user, secret, nil, struct{ io.Reader }{bytes.NewReader(noise(16 * chunk))}); resp.StatusCode != 413 {
		t.Errorf("past the largest file: %d %s", resp.StatusCode, b)
	}
	p.holds("vera", 0, 0, 0, 0)

	// The body stops half way until its device is revoked: the next renewal
	// ends it.
	half := func(do func()) io.Reader {
		begun := func() {
			p.until("the upload's begin", func() bool {
				q, _, err := p.drive.Figures(ctx, id)
				return err == nil && q.Reserved > 0
			}, func() string { return "nothing is reserved" })
			do()
		}
		return io.MultiReader(bytes.NewReader(noise(9*chunk)), &pauses{do: begun}, bytes.NewReader(noise(chunk)))
	}
	resp, b := p.davPut("PUT", "/My%20files/x", user, secret, nil, half(func() {
		if err := p.drive.RevokeDevice(ctx, id, v.ID); err != nil {
			t.Error(err)
		}
		time.Sleep(300 * time.Millisecond)
	}))
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("a device that was revoked: %d %s", resp.StatusCode, b)
	}
	p.holds("vera", 0, 0, 0, 0)

	_, user, secret = device()
	d, err := p.drive.AddFolder(ctx, id, 0, "D")
	if err != nil {
		t.Fatal(err)
	}
	resp, b = p.davPut("PUT", "/My%20files/D/x", user, secret, nil, half(func() {
		if err := p.drive.Trash(ctx, id, d.ID); err != nil {
			t.Error(err)
		}
		if _, err := p.drive.AddFolder(ctx, id, 0, "D"); err != nil {
			t.Error(err)
		}
	}))
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("another folder at its path: %d %s", resp.StatusCode, b)
	}
	p.holds("vera", 0, 0, 0, 0)
}

// pauses is a part of a body that holds nothing, and does something first.
type pauses struct{ do func() }

func (p *pauses) Read([]byte) (int, error) {
	if p.do != nil {
		p.do()
		p.do = nil
	}
	return 0, io.EOF
}

// TestADevicesUploadWaitsForAPlace: a third at once waits until one of the
// first two is done.
func TestADevicesUploadWaitsForAPlace(t *testing.T) {
	p := newProcess(t, quick(), nil)
	ctx := context.Background()
	if _, err := p.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	p.member("vera")
	_, user, secret, err := p.drive.AddDevice(ctx, p.ids["vera"], coredrive.NewDevice{Name: "laptop", Write: true})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			if resp, b := p.davPut("PUT", "/My%20files/"+strconv.Itoa(i), user, secret, nil, bytes.NewReader(noise(3*chunk))); resp.StatusCode != http.StatusCreated {
				t.Errorf("%d of six: %d %s", i, resp.StatusCode, b)
			}
		})
	}
	wg.Wait()
	p.holds("vera", 6, 0, 18*chunk, 0)
}
