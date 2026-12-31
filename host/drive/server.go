package drive

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// THE PROCESS — it answers the gate on a unix socket: an upload is a PUT of
// a ticket, a download a GET of a file's number. It holds the drive's key
// and the bucket's credentials in memory, given by the core, and writes them
// nowhere. Every right is the core's word, asked for each request.
//
// Decision: docs/decisions/drive.md#the-drives-process

// The paths, under the application's host.
const (
	UploadPath   = "/v1/drive/upload/"
	DownloadPath = "/v1/drive/file/"
)

// sessionCookie is the browser login's cookie, passed to the core unread.
const sessionCookie = "__Host-ap_session"

// Times are how long things may take.
type Times struct {
	Renew  time.Duration // between two renewals of an upload's lease
	Lease  time.Duration // how long a renewal lasts, as the core counts it
	Margin time.Duration // how much sooner the sender takes it to be over
	Upload time.Duration // an upload in all, whatever moves
	Part   time.Duration // one part, or one small object, each time it is sent
	Finish time.Duration // the bucket making an object of its parts
	Check  time.Duration // an object's length; and giving an upload up
	Again  time.Duration // between two questions about a download that runs
	Stall  time.Duration // a download in which no byte moved, from the bucket or to the browser
	Sweep  time.Duration // between two sweeps; 0: none by itself
	Retry  time.Duration // before a sweep that failed is tried again, and doubled after each
}

// Counts are the transfers at once.
type Counts struct{ UploadsMember, Uploads, DownloadsMember, Downloads int }

// DefaultTimes and DefaultCounts are what a host with 2 GB carries.
func DefaultTimes() Times {
	return Times{Renew: 30 * time.Second, Lease: 2 * time.Minute, Margin: 10 * time.Second, Upload: 6 * time.Hour, Part: 5 * time.Minute,
		Finish: 10 * time.Minute, Check: 30 * time.Second, Again: 30 * time.Second, Stall: time.Minute, Sweep: time.Hour, Retry: time.Minute}
}

func DefaultCounts() Counts {
	return Counts{UploadsMember: 2, Uploads: 4, DownloadsMember: 4, Downloads: 8}
}

// Asker is the core as the process asks it: Client. An error is ErrCoreDown.
type Asker interface {
	Settings(ctx context.Context) (Settings, Status, error)
	Claim(ctx context.Context, q ClaimAsk) (Claimed, Status, error)
	Renew(ctx context.Context, q AttemptAsk) (generation int64, _ Status, _ error)
	Commit(ctx context.Context, q CommitAsk) (File, Status, error)
	Abort(ctx context.Context, q AttemptAsk) (Status, error)
	Read(ctx context.Context, q ReadAsk) (Source, Status, error)
	Device(ctx context.Context, q DeviceAsk) (Device, Status, error)
	Look(ctx context.Context, q LookAsk) (Look, Status, error)
	Get(ctx context.Context, q GetAsk) (Source, Status, error)
	Change(ctx context.Context, q ChangeAsk) (Changed, Status, error)
	Put(ctx context.Context, q PutAsk) (Claimed, Status, error)
	Grow(ctx context.Context, q GrowAsk) (room int64, _ Status, _ error)
	Owed(ctx context.Context, q OwedAsk) (Owed, Status, error)
	Gone(ctx context.Context, content int64) (Status, error)
	Unsent(ctx context.Context, objects []string) ([]string, Status, error)
	Unknown(ctx context.Context, objects []string) ([]string, Status, error)
	Swept(ctx context.Context, q Swept) (Status, error)
}

// Server is the process.
type Server struct {
	core  Asker
	open  func(Settings) (storage.Store, error)
	times Times
	log   *slog.Logger

	base context.Context // ends when the process stops
	stop context.CancelFunc
	wg   sync.WaitGroup // the uploads that outlive their request, and the sweep

	up, down counter
	rate     deviceRate

	mu   sync.Mutex
	held *vault // what the core gave last; nil before

	sweep      sync.Mutex // one sweep at a time; it holds what is below
	sweptTo    int64      // the content a sweep that was cut short had come to; 0: from the first
	counted    time.Time  // when every object was last listed whole
	countedGen int64      // and under which settings
}

// vault is the settings and the bucket they open.
type vault struct {
	Settings
	store storage.Store
}

// NewServer answers with what core says, over the bucket open makes of the
// core's settings.
func NewServer(core Asker, open func(Settings) (storage.Store, error), times Times, counts Counts, log *slog.Logger) *Server {
	base, stop := context.WithCancel(context.Background())
	return &Server{core: core, open: open, times: times, log: log, base: base, stop: stop,
		up:   counter{each: counts.UploadsMember, all: counts.Uploads, by: map[int64]int{}},
		down: counter{each: counts.DownloadsMember, all: counts.Downloads, by: map[int64]int{}}}
}

// counter counts transfers at once, a member's and all of them.
type counter struct {
	mu        sync.Mutex
	each, all int
	now       int
	by        map[int64]int
}

// take takes a place for member, or answers false: both counts together.
func (c *counter) take(member int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now >= c.all || c.by[member] >= c.each {
		return false
	}
	c.now++
	c.by[member]++
	return true
}

func (c *counter) give(member int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now--
	if c.by[member]--; c.by[member] == 0 {
		delete(c.by, member)
	}
}

// vaultOf is the settings of generation gen or newer: those held, or asked
// of the core when they are older. nil when there are none to be had.
func (s *Server) vaultOf(ctx context.Context, gen int64) *vault {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil && s.held.Generation >= gen {
		return s.held
	}
	got, st, err := s.core.Settings(ctx)
	if err != nil || st != OK || got.Generation < gen {
		return nil
	}
	store, err := s.open(got)
	if err != nil {
		s.log.Error("drive: the bucket's settings do not open", "err", err)
		return nil
	}
	s.held = &vault{Settings: got, store: store}
	return s.held
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	path := r.URL.EscapedPath()
	if forDevice(path) {
		s.device(w, r)
		return
	}
	if ticket, ok := strings.CutPrefix(path, UploadPath); ok && ticket != "" && !strings.Contains(ticket, "/") {
		if r.Method != http.MethodPut {
			h.Set("Allow", "PUT")
			refuse(w, http.StatusMethodNotAllowed, "drive.method", "an upload is a PUT")
			return
		}
		s.upload(w, r, ticket)
		return
	}
	if id, ok := strings.CutPrefix(path, DownloadPath); ok {
		n, err := strconv.ParseInt(id, 10, 64)
		if err == nil && n > 0 && strconv.FormatInt(n, 10) == id {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				h.Set("Allow", "GET, HEAD")
				refuse(w, http.StatusMethodNotAllowed, "drive.method", "a file is read with GET")
				return
			}
			s.download(w, r, n)
			return
		}
	}
	refuse(w, http.StatusNotFound, "drive.not_found", "no such file")
}

// request is what the core checks, as it came.
func request(r *http.Request) Request {
	q := Request{Method: r.Method, Authority: r.Host, Client: r.Header.Get("X-Forwarded-For"), CSRF: r.Header.Get("X-AP-CSRF"),
		Origin: r.Header.Get("Origin"), FetchSite: r.Header.Get("Sec-Fetch-Site"), ID: r.Header.Get("X-Request-Id")}
	if c, err := r.Cookie(sessionCookie); err == nil {
		q.Session = c.Value
	}
	return q
}

// refuse answers an error. It repeats nothing the caller sent.
func refuse(w http.ResponseWriter, status int, name, message string) {
	h := w.Header()
	for _, k := range []string{"Content-Disposition", "Content-Length", "Accept-Ranges", "ETag"} {
		h.Del(k)
	}
	if status != http.StatusRequestedRangeNotSatisfiable {
		h.Del("Content-Range")
	}
	h.Set("Content-Type", "application/json")
	if status == http.StatusServiceUnavailable {
		h.Set("Retry-After", "5")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"name": name, "message": message}})
}

func tooMany(w http.ResponseWriter, wait int) {
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	refuse(w, http.StatusTooManyRequests, "drive.rate", "too many requests; wait and try again")
}

// refused answers for what the core said, or for its silence.
func refused(w http.ResponseWriter, st Status, err error) {
	switch {
	case err != nil, st == Unavailable:
		refuse(w, http.StatusServiceUnavailable, "drive.unavailable", "the drive can't answer now; try again")
	case st == SignIn:
		refuse(w, http.StatusUnauthorized, "app.unauthorized", "sign in first")
	case st == Forbidden:
		refuse(w, http.StatusForbidden, "app.forbidden", "this must come from this host's own page, by a member who may")
	case st == Trashed:
		refuse(w, http.StatusConflict, "drive.trashed", "that is in the trash: restore it first")
	case st == NoUpload:
		refuse(w, http.StatusNotFound, "drive.no_upload", "no such upload: begin it again")
	case st == Stopped:
		refuse(w, http.StatusConflict, "drive.stopped", "the upload is over: begin it again")
	default:
		refuse(w, http.StatusNotFound, "drive.not_found", "no such file")
	}
}

func busy(w http.ResponseWriter) {
	refuse(w, http.StatusServiceUnavailable, "drive.busy", "too many transfers at once; try again shortly")
}

// Serve answers on l until ctx ends. Then no request is taken, the
// transfers under way are given up, and what they owe the bucket and the
// core is done within the time a check has.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelDebug)}
	if s.times.Sweep > 0 {
		s.wg.Add(1)
		go s.sweeping()
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		<-ctx.Done()
		s.stop()
		last, cancel := context.WithTimeout(context.Background(), s.times.Check)
		defer cancel()
		_ = srv.Shutdown(last)
	}()
	err := srv.Serve(l)
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-ended
	s.wg.Wait()
	return nil
}
