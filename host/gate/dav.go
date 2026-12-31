package gate

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// THE DEVICES' HOST — a name of its own, where a laptop or a phone opens its
// member's drive (WebDAV). A device signs in with every request, by a name
// and a secret made for it alone. The gate reads neither: it passes the
// request to the drive's process, which asks the core, and is told by a
// header of the answer whether a device was known. So what the gate can do
// is hold back an address before anything of its is checked: how often it
// may ask, how often with nothing proven, and how many requests at once.
//
// Decision: docs/decisions/drive.md#the-devices-host

const (
	// davPrefix is put before every path of the devices' host on its way to
	// the drive's process (host/drive.DevicePath), so that no path a device
	// names is one the process answers for the application's host.
	davPrefix = "/.autopanel-dav"
	// davKnown is the header the process answers with: "yes" for a device it
	// knew, "no" for credentials that were refused; none when there were
	// none. It never leaves the gate.
	davKnown = "X-Autopanel-Device"

	davPerMinute     = 6000 // an address's requests, whatever is proven: several devices', each with a rate of its own
	davBurst         = 1200
	davUnproven      = 20 // a minute, from an address with nothing proven
	davRefusals      = 5  // in a minute, with nothing proven: then it waits
	davRefusedWait   = time.Minute
	davProvenFor     = 10 * time.Minute
	davAddressAtOnce = 16
	davAtOnce        = 64
)

// davGuard admits requests to the devices' host by what it has seen of an
// address (IPv6 by /64). An address where a device was proven is held by the
// general rate alone: behind it a good device and a bad one can't be told
// apart, and the bad one must not shut the good one out.
type davGuard struct {
	rate     *rateTable // every request
	unproven *rateTable // those of an address with nothing proven
	now      func() time.Time

	mu     sync.Mutex
	seen   map[string]*davSeen
	max    int
	atOnce int
}

type davSeen struct {
	proven  time.Time // when a device was last known there
	refused int       // since first, with nothing proven
	first   time.Time
	until   time.Time // no request is taken before
	atOnce  int
	last    time.Time
}

func newDavGuard(now func() time.Time) *davGuard {
	return &davGuard{rate: newRateTable(davPerMinute, davBurst, apiClients, now), unproven: newRateTable(davUnproven, davUnproven, apiClients, now),
		now: now, seen: map[string]*davSeen{}, max: apiClients}
}

// admit takes a place for a request of key's, or answers the status that
// refuses it and the seconds to wait. A request that was admitted is ended
// with done, once.
func (g *davGuard) admit(key string) (status, wait int) {
	if wait, ok := g.rate.take(key); !ok {
		return http.StatusTooManyRequests, wait
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	s := g.of(key, now)
	if s == nil {
		return http.StatusServiceUnavailable, 2
	}
	if now.Before(s.until) {
		return http.StatusTooManyRequests, int(s.until.Sub(now).Seconds()) + 1
	}
	if s.atOnce >= davAddressAtOnce || g.atOnce >= davAtOnce {
		return http.StatusServiceUnavailable, 2
	}
	if !s.isProven(now) {
		if wait, ok := g.unproven.take(key); !ok {
			return http.StatusTooManyRequests, wait
		}
	}
	s.atOnce++
	g.atOnce++
	return 0, 0
}

func (s *davSeen) isProven(now time.Time) bool {
	return !s.proven.IsZero() && now.Sub(s.proven) < davProvenFor
}

// of is what is remembered of key; nil when there is no room and every
// address remembered has a request under way.
func (g *davGuard) of(key string, now time.Time) *davSeen {
	s := g.seen[key]
	if s == nil {
		if len(g.seen) >= g.max && !g.evict(now) {
			return nil
		}
		s = &davSeen{}
		g.seen[key] = s
	}
	s.last = now
	return s
}

// evict forgets the addresses that nothing holds and nothing is remembered
// against, and failing that the one idle longest that has no request under
// way. An address that must wait is forgotten last.
func (g *davGuard) evict(now time.Time) bool {
	var oldest, waiting string
	for k, s := range g.seen {
		switch {
		case s.atOnce > 0:
		case now.Before(s.until):
			if waiting == "" || s.until.Before(g.seen[waiting].until) {
				waiting = k
			}
		case !s.isProven(now) && now.Sub(s.first) >= time.Minute:
			delete(g.seen, k)
		case oldest == "" || s.last.Before(g.seen[oldest].last):
			oldest = k
		}
	}
	if len(g.seen) < g.max {
		return true
	}
	if oldest == "" {
		oldest = waiting
	}
	delete(g.seen, oldest)
	return oldest != ""
}

// done gives a request's place back.
func (g *davGuard) done(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.atOnce--
	if s := g.seen[key]; s != nil {
		s.atOnce--
	}
}

// tell is what the drive's process said of a request's credentials: davKnown.
// It is told as the answer begins, not as it ends: a download can take hours.
func (g *davGuard) tell(key, known string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now, s := g.now(), g.seen[key]
	if s == nil {
		return
	}
	switch {
	case known == "yes":
		if !s.isProven(now) {
			g.unproven.giveBack(key)
		}
		s.proven, s.refused, s.until = now, 0, time.Time{}
	case known == "no" && !s.isProven(now):
		if now.Sub(s.first) >= time.Minute {
			s.first, s.refused = now, 0
		}
		if s.refused++; s.refused >= davRefusals {
			s.until, s.refused = now.Add(davRefusedWait), 0
		}
	}
}

// serveDevice serves the devices' host.
func (a *apiServer) serveDevice(w http.ResponseWriter, r *http.Request, app appHost) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	client := a.client(r)
	// Every refusal here is brief: none of these requests has a place.
	refuse := func(status int, why string) {
		brief(w, r)
		http.Error(w, why, status)
	}
	if !app.admits(client) {
		refuse(http.StatusForbidden, "this address may not use this host")
		return
	}
	// No page is served here, and no page may use a device's credentials: a
	// browser that was given them once would send them with every request. No
	// device's own client sends either header.
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
		refuse(http.StatusForbidden, "this address is for a device's file manager, not a browser")
		return
	}
	if a.drive == nil {
		refuse(http.StatusNotFound, "not found")
		return
	}
	key := rateKey(client)
	if status, wait := a.devices.admit(key); status != 0 {
		h.Set("Retry-After", strconv.Itoa(wait))
		refuse(status, "too many requests; wait and try again")
		return
	}
	defer a.devices.done(key)
	r = r.Clone(context.WithValue(r.Context(), davTold{}, func(known string) { a.devices.tell(key, known) }))
	path := r.URL.EscapedPath()
	if path == "" || path[0] != '/' { // "OPTIONS *", and what is no path
		path = "/"
		r.URL.Path = "/"
	}
	r.URL.Path, r.URL.RawPath = davPrefix+r.URL.Path, davPrefix+path
	r.Header.Del("Cookie") // no session opens anything here
	r.Header.Set("X-Request-Id", requestID(r.Header.Get("X-Request-Id")))
	h.Set("X-Request-Id", r.Header.Get("X-Request-Id"))
	h.Del("Cache-Control") // the process sets its own
	h.Del("X-Content-Type-Options")
	a.drive.ServeHTTP(w, r)
}

// davTold is the context's key for what is told of a device's request.
type davTold struct{}

// toldTransport takes davKnown from the process's answer, tells whoever
// asked, and lets it go no further.
type toldTransport struct{ http.RoundTripper }

func (t toldTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(r)
	if err != nil {
		return resp, err
	}
	known := resp.Header.Get(davKnown)
	resp.Header.Del(davKnown)
	if tell, ok := r.Context().Value(davTold{}).(func(string)); ok {
		tell(known)
	}
	return resp, nil
}

// opensToAll reports whether a host with no sources named lets any address
// in: the app host and the devices' do, and the admin host lets in nobody.
func opensToAll(kind string, allow []string) bool {
	return kind != HostAdmin && len(allow) == 0
}
