package drive

import (
	"net/http"
	"strings"
	"sync"
	"time"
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

	devicePerMinute = 600 // a device's requests; a client asks for each file it shows
	deviceBurst     = 120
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
	if wait, ok := s.rate.take(v.ID, time.Now()); !ok {
		tooMany(w, wait)
		return
	}
	// What a device can do with its folder comes with the methods that do it.
	h.Set("Allow", "OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	refuse(w, http.StatusMethodNotAllowed, "drive.method", "that can't be done here yet")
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

// take spends one request of a device's, or answers the seconds to wait.
func (d *deviceRate) take(id int64, now time.Time) (wait int, ok bool) {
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
				if now.Sub(o.at).Minutes()*devicePerMinute >= deviceBurst {
					delete(d.by, k)
				}
			}
			if len(d.by) >= devicesHeld {
				return 1, false
			}
		}
		s = &spent{left: deviceBurst, at: now}
		d.by[id] = s
	}
	s.left = min(deviceBurst, s.left+now.Sub(s.at).Minutes()*devicePerMinute)
	s.at = now
	if s.left < 1 {
		return 1, false
	}
	s.left--
	return 0, true
}

// forDevice reports whether the gate took a request on the devices' host.
func forDevice(path string) bool {
	return path == DevicePath || strings.HasPrefix(path, DevicePath+"/")
}
