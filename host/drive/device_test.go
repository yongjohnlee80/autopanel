package drive

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// deviceCore knows one device, and answers nothing else.
type deviceCore struct {
	Asker
	asked []DeviceAsk
	st    Status
	err   error
}

func (c *deviceCore) Device(_ context.Context, q DeviceAsk) (Device, Status, error) {
	c.asked = append(c.asked, q)
	if c.err != nil || c.st != "" {
		return Device{}, c.st, c.err
	}
	if q.User == "ana" && q.Secret == "good" {
		return Device{ID: 7, Member: 3}, OK, nil
	}
	return Device{}, SignIn, nil
}

func TestADevicesRequestIsAskedOfTheCore(t *testing.T) {
	c := &deviceCore{}
	s := NewServer(c, nil, DefaultTimes(), DefaultCounts(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	do := func(method, path, user, secret string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://files.example.com"+path, nil)
		r.Header.Set("X-Forwarded-For", "192.0.2.1")
		if user != "" {
			r.SetBasicAuth(user, secret)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	for what, g := range map[string]struct {
		method, user, secret string
		code                 int
		known                string
		asked                int
	}{
		"no credentials":      {"OPTIONS", "", "", http.StatusUnauthorized, "", 0},
		"a wrong secret":      {"OPTIONS", "ana", "bad", http.StatusUnauthorized, "no", 1},
		"a very long one":     {"OPTIONS", "ana", string(make([]byte, 300)), http.StatusUnauthorized, "no", 0},
		"a device":            {"OPTIONS", "ana", "good", http.StatusNoContent, "yes", 1},
		"a method not served": {"LOCK", "ana", "good", http.StatusMethodNotAllowed, "yes", 1},
	} {
		c.asked = nil
		w := do(g.method, DevicePath+"/v1/drive/file/1", g.user, g.secret)
		if w.Code != g.code || w.Header().Get(deviceKnown) != g.known || len(c.asked) != g.asked {
			t.Errorf("%s: %d, known %q, asked %d times", what, w.Code, w.Header().Get(deviceKnown), len(c.asked))
		}
		if challenge := w.Header().Get("WWW-Authenticate"); (challenge != "") != (w.Code == http.StatusUnauthorized) {
			t.Errorf("%s: challenge %q", what, challenge)
		}
		if g.asked == 1 {
			if q := c.asked[0]; q.Method != g.method || q.Authority != "files.example.com" || q.Client != "192.0.2.1" || q.User != g.user || q.Secret != g.secret {
				t.Errorf("%s: asked %+v", what, q)
			}
		}
	}
	// The core that does not answer is no refusal: the gate counts none.
	for _, c.st = range []Status{Unavailable, Forbidden} {
		if w := do("OPTIONS", DevicePath+"/", "ana", "good"); w.Code == http.StatusUnauthorized || w.Header().Get(deviceKnown) != "" {
			t.Errorf("%s: %d, known %q", c.st, w.Code, w.Header().Get(deviceKnown))
		}
	}
	c.st, c.err = "", ErrCoreDown
	if w := do("OPTIONS", DevicePath+"/", "ana", "good"); w.Code != http.StatusServiceUnavailable || w.Header().Get(deviceKnown) != "" {
		t.Errorf("no core: %d", w.Code)
	}
	// A path that only looks like the prefix is not the devices' host.
	c.err, c.asked = nil, nil
	if w := do("GET", DevicePath+"x", "ana", "good"); w.Code != http.StatusNotFound || len(c.asked) != 0 {
		t.Errorf("a path beside the prefix: %d", w.Code)
	}
}

func TestADevicesRate(t *testing.T) {
	var d deviceRate
	now := time.Unix(1_800_000_000, 0)
	for i := range deviceBurst {
		if wait, ok := d.take(1, now); !ok || wait != 0 {
			t.Fatalf("request %d: waits %s, %v", i, wait, ok)
		}
	}
	// Past the burst each waits its turn, one after the other, and the one
	// that would wait too long is refused and costs the others nothing.
	last, n := time.Duration(0), 0
	for {
		wait, ok := d.take(1, now)
		if !ok {
			if wait <= deviceWait || wait > deviceWait+time.Second {
				t.Errorf("refused with a wait of %s", wait)
			}
			break
		}
		if wait <= last || wait > deviceWait {
			t.Fatalf("turn %d waits %s after %s", n, wait, last)
		}
		last = wait
		n++
	}
	if want := devicePerMinute / 6; n != want {
		t.Errorf("%d waited, want %d in ten seconds", n, want)
	}
	if wait, ok := d.take(2, now); !ok || wait != 0 {
		t.Error("another device is held by the first one's rate")
	}
	if _, ok := d.take(1, now.Add(time.Second)); !ok {
		t.Error("a second later")
	}
	for id := range int64(devicesHeld + 10) {
		d.take(100+id, now.Add(time.Second))
	}
	if len(d.by) > devicesHeld || d.by[1] == nil {
		t.Errorf("%d devices remembered, the busy one %v", len(d.by), d.by[1] != nil)
	}
	if _, ok := d.take(1<<40, now.Add(time.Hour)); !ok || len(d.by) > devicesHeld {
		t.Errorf("a new device once the others are idle: %v, %d", ok, len(d.by))
	}
}

// TestADevicePastItsRateIsToldToWait: by a status and a time, and it is a
// device's still: the gate counts no refusal.
func TestADevicePastItsRateIsToldToWait(t *testing.T) {
	c := &deviceCore{}
	s := NewServer(c, nil, DefaultTimes(), DefaultCounts(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	do := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("OPTIONS", "http://files.example.com"+DevicePath+"/", nil)
		r.SetBasicAuth("ana", "good")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := do(); w.Code != http.StatusNoContent {
		t.Fatalf("a request: %d", w.Code)
	}
	s.rate.by[7].left = -1000 // far more than comes back during the test
	if w := do(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || w.Header().Get(deviceKnown) != "yes" {
		t.Errorf("one more: %d, %v", w.Code, w.Header())
	}
}

// TestADeviceWaitsItsTurn: a little past its rate a request is answered, only
// later; and one whose client has gone waits for nobody.
func TestADeviceWaitsItsTurn(t *testing.T) {
	c := &deviceCore{}
	s := NewServer(c, nil, DefaultTimes(), DefaultCounts(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	do := func(ctx context.Context) (*httptest.ResponseRecorder, time.Duration) {
		r := httptest.NewRequest("OPTIONS", "http://files.example.com"+DevicePath+"/", nil).WithContext(ctx)
		r.SetBasicAuth("ana", "good")
		w, began := httptest.NewRecorder(), time.Now()
		s.ServeHTTP(w, r)
		return w, time.Since(began)
	}
	do(context.Background())
	s.rate.by[7].left, s.rate.by[7].at = -5, time.Now() // six turns: 200 ms
	if w, took := do(context.Background()); w.Code != http.StatusNoContent || took < 100*time.Millisecond {
		t.Errorf("a request past the rate: %d after %s", w.Code, took)
	}
	s.rate.by[7].left, s.rate.by[7].at = -200, time.Now() // near seven seconds
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if w, took := do(ctx); w.Code == http.StatusNoContent || took > 3*time.Second {
		t.Errorf("a client that went away: %d after %s", w.Code, took)
	}
}
