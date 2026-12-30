// Package tunnel carries connections to a machine that has no open port. The
// machine's agent dials out and holds one connection; over it the other end
// opens streams, each a two-way byte stream to a target the agent names.
//
// The streams are HTTP/2 with the roles turned round: the side that dialled
// serves, and the side that accepted is the client and opens a stream when it
// needs a connection. Flow control, keep-alive pings and a drained shutdown
// are HTTP/2's own, and both ends are the standard library's.
//
// This package is the carrier only. Who may connect, and which targets exist,
// are its callers' to decide: the agent's dial function is the one place a
// target's name becomes an address.
//
// Decision: docs/decisions/forwards.md#tunnels
package tunnel

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The limits of one tunnel.
const (
	// StreamWindow is how much one stream may have in flight before the
	// sender must wait: what a slow reader costs the other end in memory.
	StreamWindow = 64 << 10
	// PingEvery is how often an idle connection is checked, and PingWait how
	// long an answer may take before the connection is given up.
	PingEvery = 15 * time.Second
	PingWait  = 15 * time.Second
)

// Drain is how long an end that is stopping lets its streams in flight
// finish: the few seconds the gate gives its own requests. A variable so a
// test need not wait.
var Drain = 5 * time.Second

// ErrRefused is the agent refusing a target: it has none of that name.
var ErrRefused = errors.New("tunnel: the agent refused the target")

// ErrClosed is a tunnel whose connection has ended.
var ErrClosed = errors.New("tunnel: the connection has ended")

// ErrBusy is a tunnel with every one of its streams in use.
var ErrBusy = errors.New("tunnel: every stream is in use")

// h2config is HTTP/2 for a tunnel of that many streams. The connection's
// window is every stream's together: bytes a stream's reader has not taken
// count against the connection too, so with less, a few stalled streams would
// stop the others.
func h2config(maxStreams int) *http.HTTP2Config {
	return &http.HTTP2Config{
		MaxConcurrentStreams:          maxStreams,
		MaxReceiveBufferPerStream:     StreamWindow,
		MaxReceiveBufferPerConnection: maxStreams * StreamWindow,
		SendPingTimeout:               PingEvery,
		PingTimeout:                   PingWait,
	}
}

// Dialer turns a target's name into a connection, on the agent's side. It is
// where the agent's own list of targets is held: a name it does not have is
// an error, and nothing the other end sends can add one. From(ctx) is the
// client the stream was opened for, when the other end named one.
type Dialer func(ctx context.Context, target string) (net.Conn, error)

// Peer is the connection a stream is opened for, as the gate saw it: the
// client's address, and the address it reached the gate at. The zero Peer is
// a stream opened for nobody: a route's request, a ping, the list of targets.
//
// It is the gate's word, carried on the tunnel the agent dialled. The agent
// passes it on only to a target whose own entry asks for it.
type Peer struct {
	Client netip.AddrPort
	Server netip.AddrPort
}

// Known reports a Peer that names both ends.
func (p Peer) Known() bool { return p.Client.IsValid() && p.Server.IsValid() }

// peerHeader carries a Peer on the stream's request: the client's address and
// port, a space, the server's. An agent that does not know it ignores it, and
// a gate that does not send it names nobody.
const peerHeader = "Autopanel-Peer"

func (p Peer) String() string { return p.Client.String() + " " + p.Server.String() }

// parsePeer reads a peerHeader's value. An empty one is nobody; anything else
// that is not two addresses with ports is an error.
func parsePeer(v string) (Peer, error) {
	if v == "" {
		return Peer{}, nil
	}
	client, server, ok := strings.Cut(v, " ")
	if !ok {
		return Peer{}, errors.New("tunnel: a peer is two addresses")
	}
	c, err := netip.ParseAddrPort(client)
	if err != nil {
		return Peer{}, err
	}
	s, err := netip.ParseAddrPort(server)
	if err != nil {
		return Peer{}, err
	}
	return Peer{Client: c, Server: s}, nil
}

type peerKey struct{}

// From is the client a stream was opened for, as the Dialer's context holds
// it. ok is false when the other end named none.
func From(ctx context.Context) (Peer, bool) {
	p, ok := ctx.Value(peerKey{}).(Peer)
	return p, ok && p.Known()
}

// Serve is the agent's side: it serves streams on conn until the connection
// ends or ctx does, opening each one's target with dial. maxStreams bounds the
// streams at once, whatever the other end asks.
//
// When ctx ends, the agent is stopping: it takes no new stream, and lets the
// ones in flight finish for Drain. Serve returns when the last has ended, or
// when Drain is over and what is left has been closed. The function that does
// this stopping has ended by then. A stream that the end of Drain cut may
// still be letting go of its target: that is each stream's own.
func Serve(ctx context.Context, conn net.Conn, dial Dialer, maxStreams int) error {
	srv := &http.Server{
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveStream(w, r, dial) }),
		HTTP2:     h2config(maxStreams),
		Protocols: new(http.Protocols),
	}
	srv.Protocols.SetUnencryptedHTTP2(true) // the bytes are HTTP/2 from the first one: conn is already the secured channel
	l := &oneConn{done: make(chan struct{}), stopped: make(chan struct{})}
	l.conn = &closeNotify{Conn: conn, closed: l.done}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		dctx, cancel := context.WithTimeout(context.Background(), Drain)
		defer cancel()
		_ = srv.Shutdown(dctx) // no new stream; it answers when none is left, or when Drain is over
		_ = srv.Close()
		_ = l.conn.Close()
	})
	// The stopping runs in a goroutine of the context's. Once it has begun,
	// Serve waits for it: the connection ending is not that function ending,
	// and a caller that goes on when Serve returns must not find it running.
	defer func() {
		if !stop() {
			<-stopped
		}
	}()
	err := srv.Serve(l)
	<-l.done // Serve returns when the listener has nothing more; the connection may live on
	_ = srv.Close()
	if errors.Is(err, errOneConn) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// serveStream is one stream on the agent: dial the target, say so at once,
// then carry bytes both ways.
func serveStream(w http.ResponseWriter, r *http.Request, dial Dialer) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(r.URL.Path, "/"))
	target := string(name)
	if err != nil || target == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// The gate says it once or not at all: said twice, it is not taken for
	// either, and nothing is dialled.
	said := r.Header.Values(peerHeader)
	if len(said) > 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	from, err := parsePeer(r.Header.Get(peerHeader))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if from.Known() {
		ctx = context.WithValue(ctx, peerKey{}, from)
	}
	up, err := dial(ctx, target)
	if err != nil {
		w.WriteHeader(http.StatusForbidden) // one answer whatever was wrong: the other end learns nothing of this network
		return
	}
	defer up.Close()
	// A stream given up closes the target whatever each direction was doing:
	// after a half close, nothing else is watching the stream.
	stop := context.AfterFunc(r.Context(), func() { _ = up.Close() })
	defer stop()
	// The answer's headers go now, before a byte is read: a target that
	// speaks first (SSH) would otherwise wait on a client that waits on it.
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	go func() { // the other end → target
		_, err := io.Copy(up, r.Body)
		cw, half := up.(interface{ CloseWrite() error })
		if err == nil && half {
			_ = cw.CloseWrite() // it has no more to send; the target may still answer
			return
		}
		if err != nil {
			_ = up.Close() // the stream was given up: the target is not left waiting
		}
	}()
	// target → the other end. The stream ends when the target has no more to
	// say: an answer cannot be half-closed, and a reader waiting for the
	// target's end must be told of it.
	buf := make([]byte, 32<<10)
	for {
		n, err := up.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

// errOneConn ends the one-connection listener's Accept once its connection
// has been handed over.
var errOneConn = errors.New("tunnel: the one connection is taken")

// oneConn is a listener of the single connection it was given.
type oneConn struct {
	conn    net.Conn
	once    sync.Once
	done    chan struct{} // closed when the connection is
	stop    sync.Once
	stopped chan struct{} // closed when the listener is
}

func (l *oneConn) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.conn })
	if c != nil {
		return c, nil
	}
	select {
	case <-l.done:
	case <-l.stopped:
	}
	return nil, errOneConn
}

// Close ends the listener and leaves the connection it handed over. A server
// that is shutting down closes its listener first, and the streams it then
// lets finish are on that connection: whoever stops the server closes it.
func (l *oneConn) Close() error {
	l.stop.Do(func() { close(l.stopped) })
	return nil
}
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotify struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeNotify) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// Client is the other side: it opens streams on the connection an agent
// dialled.
type Client struct {
	cc     *http.ClientConn
	conn   net.Conn
	closed chan struct{}
	slots  chan struct{} // one per stream open now, and one while a ping is out

	// The ping that is out, if one is: Ping and place.
	pingMu  sync.Mutex
	pinging bool
	taken   bool               // a stream took the place of the ping that is out
	giveUp  context.CancelFunc // ends the ping that is out
}

// NewClient takes the connection an agent dialled. The connection is used for
// every stream, and is never dialled again: when it ends, the client is over.
// maxStreams bounds the streams open at once; the agent's own bound holds
// whatever is said here.
func NewClient(ctx context.Context, conn net.Conn, maxStreams int) (*Client, error) {
	c := &Client{closed: make(chan struct{}), slots: make(chan struct{}, maxStreams)}
	c.conn = &closeNotify{Conn: conn, closed: c.closed}
	tr := &http.Transport{
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return c.conn, nil },
		HTTP2:              h2config(maxStreams),
		Protocols:          new(http.Protocols),
		DisableCompression: true,
	}
	tr.Protocols.SetUnencryptedHTTP2(true)
	// One connection, held by hand: a transport's own pool would dial another
	// when this one is busy, and there is no other.
	cc, err := tr.NewClientConn(ctx, "http", "agent:80")
	if err != nil {
		_ = c.conn.Close()
		return nil, err
	}
	c.cc = cc
	// One stream that asks for nothing, before any other: the agent's refusal
	// of it is the first word that it speaks the protocol at all, and by then
	// its settings have arrived, which say how many streams it will serve.
	if _, err := c.Open(ctx, ""); !errors.Is(err, ErrRefused) {
		_ = c.Close()
		if err == nil {
			err = errors.New("tunnel: the agent opened a stream to no target")
		}
		return nil, err
	}
	// The places are the fewer of what was asked and what the agent serves.
	// Counting them here, and not asking the connection each time, is what
	// makes a full tunnel an answer at once: the connection frees a finished
	// stream's place a moment after the stream's owner has let go of it.
	for range 2000 {
		if cc.InFlight() == 0 {
			break
		}
		select {
		case <-ctx.Done():
			_ = c.Close()
			return nil, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	if n := cc.Available(); n > 0 && n < maxStreams {
		c.slots = make(chan struct{}, n)
	}
	return c, nil
}

// Ping is one round trip to the agent and back, and how long it took: a
// request that names no target, which the agent refuses at once. The
// connection's own keep-alive pings are HTTP/2's, which does not say how long
// one took.
//
// What is timed is from the request being handed to the connection, its turn
// to write come, to the answer's first byte arriving. Time the request waited
// for its turn is not in it; the time the connection took to take it is.
//
// The start is taken before the write and not after it. The standard library
// says when a request was written from the goroutine that wrote it, which may
// not run again until the answer is already in: a time taken there is late by
// however long that goroutine waited, and can be later than the answer.
//
// A ping holds one of the tunnel's places while it is out, so it is never one
// request more than the connection carries, and waits for none: with no place
// free, or another ping out, it is ErrBusy at once. It never costs a stream
// its place, though. A stream that finds the ping in the last place takes the
// place and the ping is given up: ErrBusy, and nothing measured.
func (c *Client) Ping(ctx context.Context) (time.Duration, error) {
	if c.ended() {
		return 0, ErrClosed
	}
	c.pingMu.Lock()
	if c.pinging {
		c.pingMu.Unlock()
		return 0, ErrBusy
	}
	select {
	case c.slots <- struct{}{}:
	default:
		c.pingMu.Unlock()
		return 0, ErrBusy
	}
	pctx, giveUp := context.WithCancel(ctx)
	c.pinging, c.taken, c.giveUp = true, false, giveUp
	c.pingMu.Unlock()
	taken := func() bool {
		c.pingMu.Lock()
		defer c.pingMu.Unlock()
		return c.taken
	}
	defer func() {
		c.pingMu.Lock()
		if !c.taken {
			<-c.slots // its place back, unless a stream has it now
		}
		c.pinging, c.giveUp = false, nil
		c.pingMu.Unlock()
		giveUp()
	}()

	// Each is the time since begun, in nanoseconds, and 0 until it happens.
	begun := time.Now()
	var handed, heard atomic.Int64
	since := func() int64 { return max(1, int64(time.Since(begun))) }
	trace := &httptrace.ClientTrace{
		// A request's fields are encoded with the connection's writer held, and
		// the write is what follows the last of them: the last one counts.
		WroteHeaderField:     func(string, []string) { handed.Store(since()) },
		GotFirstResponseByte: func() { heard.CompareAndSwap(0, since()) },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(pctx, trace), http.MethodPost, "http://agent/", http.NoBody)
	if err != nil {
		return 0, err
	}
	res, err := c.cc.RoundTrip(req)
	if err != nil {
		switch {
		case taken():
			return 0, ErrBusy
		case c.ended():
			return 0, ErrClosed
		}
		return 0, err
	}
	_ = res.Body.Close()
	s, h := handed.Load(), heard.Load()
	switch {
	case taken():
		return 0, ErrBusy // a stream took its place while it was out: not a measurement to keep
	case res.StatusCode == http.StatusOK:
		return 0, errors.New("tunnel: the agent opened a stream to no target")
	case s == 0 || h < s:
		return 0, errors.New("tunnel: the ping was answered and not timed")
	}
	return time.Duration(h - s), nil
}

// ended reports whether the tunnel's connection is over.
func (c *Client) ended() bool {
	select {
	case <-c.closed:
		return true
	default:
		return c.cc.Err() != nil
	}
}

// place takes a place for a stream: a free one, or the one a ping is out in,
// which gives the ping up. A ping is a measurement, and a stream is what the
// tunnel is for.
func (c *Client) place() bool {
	select {
	case c.slots <- struct{}{}:
		return true
	default:
	}
	c.pingMu.Lock()
	defer c.pingMu.Unlock()
	if c.pinging && !c.taken {
		c.taken = true
		c.giveUp()
		return true
	}
	select { // a ping that ended a moment ago gave its place back
	case c.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// Done is closed when the tunnel's connection has ended.
func (c *Client) Done() <-chan struct{} { return c.closed }

// Close ends the tunnel and every stream on it.
func (c *Client) Close() error {
	_ = c.cc.Close()
	return c.conn.Close()
}

// Open opens a stream to the agent's target of that name. The stream is a
// connection like any other: Read, Write and Close; CloseWrite says this end
// has no more to send. With every stream in use it is ErrBusy at once, never
// a wait.
func (c *Client) Open(ctx context.Context, target string) (net.Conn, error) {
	return c.OpenFor(ctx, target, Peer{})
}

// OpenFor is Open for a client's connection: the agent is told whose it is,
// and may tell its target (a target whose entry asks for a PROXY header).
func (c *Client) OpenFor(ctx context.Context, target string, from Peer) (net.Conn, error) {
	select {
	case <-c.closed:
		return nil, ErrClosed
	default:
	}
	if !c.place() {
		return nil, ErrBusy
	}
	pr, pw := io.Pipe()
	sctx, stop := context.WithCancel(context.WithoutCancel(ctx)) // the stream outlives the call that opened it
	var freed sync.Once
	cancel := func() {
		stop()
		freed.Do(func() { <-c.slots })
	}
	// The name travels encoded, so that nothing on the way reads it as a path
	// and tidies it.
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, "http://agent/"+base64.RawURLEncoding.EncodeToString([]byte(target)), pr)
	if err != nil {
		cancel()
		return nil, err
	}
	if from.Known() {
		req.Header.Set(peerHeader, from.String())
	}
	type result struct {
		res *http.Response
		err error
	}
	got := make(chan result, 1)
	go func() {
		res, err := c.cc.RoundTrip(req)
		got <- result{res, err}
	}()
	select {
	case r := <-got:
		if r.err != nil {
			cancel()
			_ = pw.Close()
			select {
			case <-c.closed:
				return nil, ErrClosed
			default:
			}
			if c.cc.Err() != nil {
				return nil, ErrClosed
			}
			return nil, r.err
		}
		if r.res.StatusCode != http.StatusOK {
			_ = r.res.Body.Close()
			cancel()
			_ = pw.Close()
			return nil, ErrRefused
		}
		return &stream{body: r.res.Body, w: pw, cancel: cancel}, nil
	case <-ctx.Done():
		stop() // the answer, when it comes, is an error
		_ = pw.Close()
		go func() {
			if r := <-got; r.err == nil {
				_ = r.res.Body.Close()
			}
			cancel()
		}()
		return nil, ctx.Err()
	}
}

// stream is one stream as a connection.
type stream struct {
	body   io.ReadCloser
	w      *io.PipeWriter
	cancel context.CancelFunc
	once   sync.Once
}

func (s *stream) Read(p []byte) (int, error)  { return s.body.Read(p) }
func (s *stream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stream) CloseWrite() error           { return s.w.Close() }
func (s *stream) Close() error {
	s.once.Do(func() {
		_ = s.w.Close()
		_ = s.body.Close()
		s.cancel()
	})
	return nil
}

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "tunnel" }
func (tunnelAddr) String() string  { return "tunnel" }

func (s *stream) LocalAddr() net.Addr              { return tunnelAddr{} }
func (s *stream) RemoteAddr() net.Addr             { return tunnelAddr{} }
func (s *stream) SetDeadline(time.Time) error      { return nil }
func (s *stream) SetReadDeadline(time.Time) error  { return nil }
func (s *stream) SetWriteDeadline(time.Time) error { return nil }
