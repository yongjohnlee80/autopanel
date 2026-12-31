package drive

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// THE DEVICES' HOST — the requests the gate took on the name where a laptop
// or a phone opens its member's drive. Each carries the member's name and
// the device's secret (HTTP Basic), and the core says for each whether they
// are a device's, now. The browser's paths are never served there, nor these
// on the application's host: the gate puts DevicePath before every path of
// this one, and the core checks which host a request was sent to.
//
// Decision: docs/decisions/drive.md#the-devices-host

const (
	// DevicePath is what the gate puts before a path of the devices' host.
	DevicePath = "/.autopanel-dav"
	// deviceKnown tells the gate whether the credentials were a device's:
	// "yes" or "no", and nothing when there were none. The gate takes it off
	// the answer.
	deviceKnown = "X-Autopanel-Device"

	// A device's requests. A file manager asks for every folder and file it
	// shows, and a copy of a tree for each in it: some clients take a refusal
	// for the end, so one that asks faster is slowed down, and refused only
	// when it would wait longer than deviceWait.
	devicePerMinute = 1800
	deviceBurst     = 600
	deviceWait      = 10 * time.Second
	devicesHeld     = 4096 // devices whose rate is remembered
)

// DeviceAsk asks whose device signs a request.
type DeviceAsk struct {
	Method    string `json:"method"`
	Authority string `json:"authority"`
	Client    string `json:"client"`
	User      string `json:"user"`
	Secret    string `json:"secret"`
	ID        string `json:"id"`
}

// Device is the device a request is from.
type Device struct {
	ID     int64 `json:"id"`
	Member int64 `json:"member"`
}

// The questions of a device that signed in. Each carries its credentials,
// which the core checks again.
type (
	// LookAsk is what is at a path, from the device's root, name by name.
	// With List it answers a page of a folder, after the name given.
	LookAsk struct {
		Device DeviceAsk `json:"device"`
		Path   []string  `json:"path"`
		List   bool      `json:"list,omitempty"`
		After  string    `json:"after,omitempty"`
	}
	// GetAsk is a file to read: by its path at first, and while its bytes move
	// by the file and the content that were answered.
	GetAsk struct {
		Device  DeviceAsk `json:"device"`
		Path    []string  `json:"path,omitempty"`
		File    int64     `json:"file,omitempty"`
		Content int64     `json:"content,omitempty"`
	}
)

// Spot is a folder or a file as a device sees it.
type Spot struct {
	Name    string `json:"name"`
	Folder  bool   `json:"folder,omitempty"`
	Content int64  `json:"content,omitempty"` // a file's
	Size    int64  `json:"size,omitempty"`
	Made    int64  `json:"made,omitempty"`
	Changed int64  `json:"changed,omitempty"`
}

// Look is what is at a path.
type Look struct {
	Spot
	Room  bool   `json:"room,omitempty"` // whether the two figures are said: in the member's own drive
	Used  int64  `json:"used,omitempty"`
	Free  int64  `json:"free,omitempty"`
	Nodes []Spot `json:"nodes,omitempty"`
	Next  string `json:"next,omitempty"`
}

// device serves a request of the devices' host.
func (s *Server) device(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	user, secret, given := r.BasicAuth()
	if !given || user == "" || len(user) > 256 || len(secret) > 256 {
		// None, or what no device was given: nothing to ask the core.
		if r.Header.Get("Authorization") != "" {
			h.Set(deviceKnown, "no")
		}
		signIn(w)
		return
	}
	v, st, err := s.core.Device(r.Context(), DeviceAsk{Method: r.Method, Authority: r.Host, Client: r.Header.Get("X-Forwarded-For"),
		User: user, Secret: secret, ID: r.Header.Get("X-Request-Id")})
	switch {
	case err == nil && st == OK:
		h.Set(deviceKnown, "yes")
	case err == nil && st == SignIn:
		h.Set(deviceKnown, "no")
		signIn(w)
		return
	default:
		refused(w, st, err)
		return
	}
	if !s.turn(w, r, v.ID) {
		return
	}
	h.Set("DAV", "1") // no locks
	h.Set("Allow", deviceMethods)
	path, ok := devicePath(r.URL.EscapedPath())
	if r.Method == http.MethodOptions {
		h.Set("MS-Author-Via", "DAV") // Windows looks for it
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !ok {
		refuse(w, http.StatusNotFound, "drive.not_found", "no such file")
		return
	}
	ask := DeviceAsk{Method: r.Method, Authority: r.Host, Client: r.Header.Get("X-Forwarded-For"), User: user, Secret: secret, ID: r.Header.Get("X-Request-Id")}
	if s.litter(w, r, path) {
		return
	}
	switch r.Method {
	case "PROPFIND":
		s.propfind(w, r, ask, path)
	case http.MethodGet, http.MethodHead:
		s.get(w, r, ask, path)
	case http.MethodPut:
		s.put(w, r, ask, path)
	case "MKCOL", http.MethodDelete, "MOVE":
		s.change(w, r, ask, path)
	default:
		refuse(w, http.StatusMethodNotAllowed, "drive.method", "that is not done here")
	}
}

// deviceMethods is what is answered to a device.
const deviceMethods = "OPTIONS, PROPFIND, GET, HEAD, PUT, MKCOL, DELETE, MOVE"

// deviceNames is the most names a path has: the drive's folders nest 16 deep,
// under two or three names of the path's own, with a file at the end.
const deviceNames = 20

// devicePath is the names of a path of the devices' host, each decoded by
// itself: an encoded slash is a byte of a name, and no name has one. ok is
// false for a path that can name nothing: "..", an empty name in the middle.
func devicePath(escaped string) (names []string, ok bool) {
	return pathNames(strings.TrimPrefix(escaped, DevicePath))
}

// pathNames is devicePath of a path as the device itself writes it.
func pathNames(escaped string) (names []string, ok bool) {
	rest := strings.Trim(escaped, "/")
	if rest == "" {
		return nil, true
	}
	for _, part := range strings.Split(rest, "/") {
		name, err := url.PathUnescape(part)
		if err != nil || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || len(name) > 255 || !utf8.ValidString(name) {
			return nil, false
		}
		if names = append(names, name); len(names) > deviceNames {
			return nil, false
		}
	}
	return names, true
}

// href is the path of names as a device is told it.
func href(names []string, folder bool) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteByte('/')
		b.WriteString(url.PathEscape(n))
	}
	if folder || len(names) == 0 {
		b.WriteByte('/')
	}
	return b.String()
}

// get answers a file's bytes, or their head.
func (s *Server) get(w http.ResponseWriter, r *http.Request, who DeviceAsk, path []string) {
	src, st, err := s.core.Get(r.Context(), GetAsk{Device: who, Path: path})
	if err != nil || st != OK {
		refusedDevice(w, st, err)
		return
	}
	h, mark := w.Header(), markOf(src.Content)
	if m := r.Header.Get("If-Match"); m != "" && !names(m, mark) {
		refuse(w, http.StatusPreconditionFailed, "drive.changed", "the file is another one now")
		return
	}
	if t := r.Header.Get("If-Unmodified-Since"); t != "" && r.Header.Get("If-Match") == "" {
		if at, err := http.ParseTime(t); err == nil && src.Changed > at.Unix() {
			refuse(w, http.StatusPreconditionFailed, "drive.changed", "the file is another one now")
			return
		}
	}
	if m := r.Header.Get("If-None-Match"); m != "" && names(m, mark) {
		h.Set("ETag", mark)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Last-Modified", time.Unix(src.Changed, 0).UTC().Format(http.TimeFormat))
	h.Set("Content-Disposition", disposition(src.Name))
	s.send(w, r, src, func(ctx context.Context) bool {
		_, st, err := s.core.Get(ctx, GetAsk{Device: who, File: src.File, Content: src.Content})
		return err == nil && st == OK
	})
}

// names reports whether a header of marks (If-Match, If-None-Match) names
// this one, or any.
func names(header, mark string) bool {
	for _, m := range strings.Split(header, ",") {
		if m = strings.TrimSpace(m); m == "*" || strings.TrimPrefix(m, "W/") == mark {
			return true
		}
	}
	return false
}

// refusedDevice is refused, where no sign-in page is near: credentials that
// ended meanwhile are asked for again.
func refusedDevice(w http.ResponseWriter, st Status, err error) {
	if err == nil && st == SignIn {
		signIn(w)
		return
	}
	refused(w, st, err)
}

// signIn asks for a device's name and secret.
func signIn(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Drive", charset="UTF-8"`)
	refuse(w, http.StatusUnauthorized, "drive.sign_in", "sign in with your user name and a secret made for this device")
}

// deviceRate holds each device to its requests a minute, whatever address it
// asks from.
type deviceRate struct {
	mu sync.Mutex
	by map[int64]*spent
}

type spent struct {
	left float64
	at   time.Time
}

// take spends one request of a device's and answers how long it waits for its
// turn. One that would wait longer than deviceWait is refused, and spends
// nothing.
func (d *deviceRate) take(id int64, now time.Time) (wait time.Duration, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.by == nil {
		d.by = map[int64]*spent{}
	}
	s := d.by[id]
	if s == nil {
		if len(d.by) >= devicesHeld {
			// One that has its whole burst again is as one never seen.
			for k, o := range d.by {
				if o.left+now.Sub(o.at).Minutes()*devicePerMinute >= deviceBurst {
					delete(d.by, k)
				}
			}
			if len(d.by) >= devicesHeld {
				return time.Second, false
			}
		}
		s = &spent{left: deviceBurst, at: now}
		d.by[id] = s
	}
	s.left = min(deviceBurst, s.left+now.Sub(s.at).Minutes()*devicePerMinute)
	s.at = now
	if s.left < 1 {
		wait = time.Duration((1 - s.left) / devicePerMinute * float64(time.Minute))
	}
	if wait > deviceWait {
		return wait, false
	}
	s.left--
	return wait, true
}

// turn waits for a request's turn, or answers for it: false when it is
// refused, or gone.
func (s *Server) turn(w http.ResponseWriter, r *http.Request, device int64) bool {
	wait, ok := s.rate.take(device, time.Now())
	if !ok {
		tooMany(w, int(wait/time.Second)+1)
		return false
	}
	if wait == 0 {
		return true
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
	case <-s.base.Done():
	}
	refused(w, Unavailable, nil)
	return false
}

// forDevice reports whether the gate took a request on the devices' host.
func forDevice(path string) bool {
	return path == DevicePath || strings.HasPrefix(path, DevicePath+"/")
}
