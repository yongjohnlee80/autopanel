package drive

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// WHAT THE PROCESS REACHES — the bucket it was given and nothing else. A
// request to another scheme, host or port is refused before it is dialled,
// and the address a name has is looked up once a connection and checked, and
// that address is the one dialled: a name can't come to mean this host, or a
// cloud's own metadata service, between the check and the connection.
//
// This is the process's own rule. It holds a mistake and a hostile answer
// of the bucket's; it does not hold a process that was taken over, whose unit
// allows it the internet's address families.

var errReach = errors.New("drive: that is not the bucket's address")

// notReached are the addresses no bucket is at, beside those netip knows by
// kind: "this network", broadcast, and a cloud's metadata service on IPv6.
var notReached = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("255.255.255.255/32"), netip.MustParsePrefix("fd00:ec2::254/128")}

// admitted reports whether a may be dialled. Loopback is, only for an
// endpoint that is itself a loopback address.
func admitted(a netip.Addr, loopback bool) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLoopback() != loopback {
		return false
	}
	for _, p := range notReached {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Reach is the way to one bucket. It speaks HTTP/1.1, a connection a
// transfer, and obeys no proxy of the environment's.
type Reach struct {
	scheme, host string // the host with its port
	loopback     bool
	lookup       func(ctx context.Context, name string) ([]netip.Addr, error)
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
	rt           *http.Transport
}

// NewReach is the way to bucket at endpoint: at the endpoint's own host with
// path style, and otherwise at the bucket's name under it.
func NewReach(endpoint, bucket string, pathStyle bool) (*Reach, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil, errReach
	}
	name, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	literal, err := netip.ParseAddr(name)
	r := &Reach{scheme: u.Scheme, loopback: err == nil && literal.Unmap().IsLoopback()}
	if !pathStyle {
		name = strings.ToLower(bucket) + "." + name
	}
	if u.Scheme == "http" && !r.loopback {
		return nil, errReach
	}
	r.host = net.JoinHostPort(name, port)
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	r.dial = d.DialContext
	r.lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	}
	only := new(http.Protocols)
	only.SetHTTP1(true)
	r.rt = &http.Transport{Protocols: only, Proxy: nil, DialContext: r.dialled, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second,
		MaxIdleConns: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, DisableCompression: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	return r, nil
}

// at is where a URL points, its port said.
func at(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

type whileKey struct{}

// While is ctx for calls that may be sent only while alive answers nil: a
// request is refused as it leaves otherwise, whoever sends it again.
func While(ctx context.Context, alive func() error) context.Context {
	return context.WithValue(ctx, whileKey{}, alive)
}

func still(ctx context.Context) error {
	if alive, ok := ctx.Value(whileKey{}).(func() error); ok {
		return alive()
	}
	return nil
}

func (r *Reach) RoundTrip(q *http.Request) (*http.Response, error) {
	err := still(q.Context())
	if err == nil && (q.URL.Scheme != r.scheme || at(q.URL) != r.host) {
		err = errReach
	}
	if err != nil {
		if q.Body != nil {
			_ = q.Body.Close()
		}
		return nil, err
	}
	return r.rt.RoundTrip(q)
}

// dialled connects to the first address the host has that is admitted and
// answers. One that is not admitted is not tried, and is no error of its own
// while another is there.
func (r *Reach) dialled(ctx context.Context, network, address string) (net.Conn, error) {
	if !strings.EqualFold(address, r.host) {
		return nil, errReach
	}
	name, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errReach
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(name); err == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = r.lookup(ctx, name); err != nil {
		return nil, err
	}
	last := errReach
	for _, a := range addrs {
		if !admitted(a, r.loopback) {
			continue
		}
		c, err := r.dial(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			if err := still(ctx); err != nil { // it took a while to be answered
				_ = c.Close()
				return nil, err
			}
			return c, nil
		}
		last = err
	}
	return nil, last
}
