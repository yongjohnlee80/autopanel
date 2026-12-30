package tunnel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pair is a connection as the agent dialled it: the agent's end and the end
// that accepted.
func pair(t *testing.T) (agent, gate net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		got <- c
	}()
	agent, err = net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	gate = <-got
	if gate == nil {
		t.Fatal("nothing accepted")
	}
	return agent, gate
}

// targets is an agent's list: each name a function that serves the target's
// end of a connection.
type targets map[string]func(net.Conn)

// dial serves the named target over a loopback TCP connection, as a real
// target would be reached.
func (ts targets) dial(t *testing.T) Dialer {
	return func(_ context.Context, name string) (net.Conn, error) {
		serve, ok := ts[name]
		if !ok {
			return nil, errors.New("no such target")
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer l.Close()
		up, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			return nil, err
		}
		c, err := l.Accept() // before the listener closes, or the connection is reset
		if err != nil {
			return nil, err
		}
		go func() {
			defer c.Close()
			serve(c)
		}()
		return up, nil
	}
}

func echo(c net.Conn) { _, _ = io.Copy(c, c) }

// tunnelOf is a tunnel between an agent with that dialer and a client.
func tunnelOf(t *testing.T, maxStreams int, dial Dialer) (*Client, net.Conn) {
	t.Helper()
	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, agent, dial, maxStreams) }()
	c, err := NewClient(context.Background(), gate, maxStreams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		cancel()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("the agent's side never ended")
		}
	})
	return c, agent
}

// within fails the test when f takes longer than d.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s: not within %v", what, d)
	}
}

func open(t *testing.T, c *Client, target string) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := c.Open(ctx, target)
	if err != nil {
		t.Fatalf("open %q: %v", target, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func echoes(t *testing.T, s net.Conn, text string) {
	t.Helper()
	within(t, 5*time.Second, "an echo of "+text, func() {
		if _, err := s.Write([]byte(text)); err != nil {
			t.Errorf("write: %v", err)
			return
		}
		got := make([]byte, len(text))
		if _, err := io.ReadFull(s, got); err != nil || string(got) != text {
			t.Errorf("read %q, %v; want %q", got, err, text)
		}
	})
}

func TestAStreamCarriesBytesBothWays(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"echo": echo}.dial(t))
	s := open(t, c, "echo")
	echoes(t, s, "hello")
	echoes(t, s, "and again")
}

// SSH's server speaks first. The stream must be open to the client before the
// client has sent a byte, or each waits on the other.
func TestATargetThatSpeaksFirstIsHeard(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"ssh": func(c net.Conn) {
		_, _ = c.Write([]byte("SSH-2.0-test\r\n"))
		_, _ = io.Copy(io.Discard, c)
	}}.dial(t))
	s := open(t, c, "ssh")
	within(t, 5*time.Second, "the target's greeting", func() {
		got := make([]byte, 14)
		if _, err := io.ReadFull(s, got); err != nil || string(got) != "SSH-2.0-test\r\n" {
			t.Errorf("read %q, %v", got, err)
		}
	})
}

func TestALargeTransferArrivesWhole(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"echo": echo}.dial(t))
	s := open(t, c, "echo")
	const size = 24 << 20
	sent, got := sha256.New(), sha256.New()
	within(t, 60*time.Second, "24 MiB there and back", func() {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n, err := io.CopyN(got, s, size); err != nil {
				t.Errorf("read %d bytes: %v", n, err)
			}
		}()
		rnd := rand.New(rand.NewSource(1))
		if _, err := io.CopyN(io.MultiWriter(s, sent), rnd, size); err != nil {
			t.Errorf("write: %v", err)
		}
		wg.Wait()
	})
	if !bytes.Equal(sent.Sum(nil), got.Sum(nil)) {
		t.Fatal("what came back is not what was sent")
	}
}

// The client says it has no more to send, and the target still answers.
func TestAStreamHalfClosedStillAnswers(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"count": func(c net.Conn) {
		all, _ := io.ReadAll(c)
		_, _ = c.Write(bytes.ToUpper(all))
	}}.dial(t))
	s := open(t, c, "count")
	within(t, 5*time.Second, "an answer after the half close", func() {
		_, _ = s.Write([]byte("no more after this"))
		_ = s.(interface{ CloseWrite() error }).CloseWrite()
		got, err := io.ReadAll(s)
		if err != nil || string(got) != "NO MORE AFTER THIS" {
			t.Errorf("read %q, %v", got, err)
		}
	})
}

// A target that says its piece and hangs up ends the stream for a client that
// is only reading.
func TestATargetHangingUpEndsTheStream(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"bye": func(c net.Conn) { _, _ = c.Write([]byte("bye")) }}.dial(t))
	s := open(t, c, "bye")
	within(t, 5*time.Second, "the stream's end", func() {
		got, err := io.ReadAll(s)
		if err != nil || string(got) != "bye" {
			t.Errorf("read %q, %v", got, err)
		}
	})
}

func TestAnUnknownTargetIsRefusedAndTheTunnelLivesOn(t *testing.T) {
	c, _ := tunnelOf(t, 4, targets{"echo": echo}.dial(t))
	for _, name := range []string{"nope", "127.0.0.1:22", "a/b", "ünï côde"} {
		if _, err := c.Open(context.Background(), name); !errors.Is(err, ErrRefused) {
			t.Fatalf("open %q: %v, want ErrRefused", name, err)
		}
	}
	echoes(t, open(t, c, "echo"), "still here")
}

// The name reaches the agent's dialer exactly as it was given.
func TestATargetsNameArrivesAsGiven(t *testing.T) {
	got := make(chan string, 1)
	c, _ := tunnelOf(t, 4, func(_ context.Context, name string) (net.Conn, error) {
		got <- name
		return nil, errors.New("no")
	})
	const name = "a b/c?d#e%2Ff"
	_, _ = c.Open(context.Background(), name)
	if g := <-got; g != name {
		t.Fatalf("the dialer was given %q, want %q", g, name)
	}
}

func TestStreamsAtOnceUpToTheCapAndNoMore(t *testing.T) {
	const max = 8
	c, _ := tunnelOf(t, max, targets{"echo": echo}.dial(t))
	streams := make([]net.Conn, max)
	for i := range streams {
		streams[i] = open(t, c, "echo")
	}
	var wg sync.WaitGroup
	for i, s := range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text := bytes.Repeat([]byte{byte('a' + i)}, 200<<10)
			go func() { _, _ = s.Write(text) }()
			got := make([]byte, len(text))
			if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, text) {
				t.Errorf("stream %d: its own bytes did not come back: %v", i, err)
			}
		}()
	}
	within(t, 30*time.Second, "eight streams at once", wg.Wait)

	if _, err := c.Open(context.Background(), "echo"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a stream past the cap: %v, want ErrBusy", err)
	}
	_ = streams[0].Close()
	echoes(t, open(t, c, "echo"), "a freed place is taken")
}

// The agent's bound holds against a client that claims a larger one.
func TestTheAgentsCapHoldsWhateverTheClientSays(t *testing.T) {
	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var dials atomic.Int32
	hold := make(chan struct{})
	go func() {
		_ = Serve(ctx, agent, func(context.Context, string) (net.Conn, error) {
			dials.Add(1)
			a, b := net.Pipe()
			go func() { <-hold; _ = b.Close() }()
			return a, nil
		}, 2)
	}()
	c, err := NewClient(context.Background(), gate, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	defer close(hold)
	for range 6 {
		go func() {
			octx, ocancel := context.WithTimeout(context.Background(), time.Second)
			defer ocancel()
			_, _ = c.Open(octx, "x")
		}()
	}
	time.Sleep(1500 * time.Millisecond)
	if n := dials.Load(); n != 2 {
		t.Fatalf("the agent dialled %d targets at once, want its cap of 2", n)
	}
}

// stalls waits until n stops rising, and says where it stopped.
func stalls(t *testing.T, n *atomic.Int64) int64 {
	t.Helper()
	last, still := int64(-1), 0
	for range 200 {
		time.Sleep(50 * time.Millisecond)
		if v := n.Load(); v == last && v > 0 {
			if still++; still >= 10 {
				return v
			}
		} else {
			last, still = v, 0
		}
	}
	t.Fatalf("still moving after 10s, at %d bytes", n.Load())
	return 0
}

// A reader that stops reading costs the tunnel a bounded number of bytes, in
// either direction, and stops no other stream. All but one of the streams are
// stalled here, which is the worst the cap allows.
func TestAStalledStreamHoldsLittleAndStopsNoOther(t *testing.T) {
	const max = 6
	var flooded atomic.Int64
	dial := func(ctx context.Context, name string) (net.Conn, error) {
		a, b := net.Pipe() // nothing buffered: what is written has been taken
		switch name {
		case "sink": // never reads
			t.Cleanup(func() { _ = b.Close() })
		case "flood": // never stops writing
			go func() {
				buf := make([]byte, 16<<10)
				for {
					n, err := b.Write(buf)
					flooded.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
		default:
			go func() { echo(b); _ = b.Close() }()
		}
		return a, nil
	}
	c, _ := tunnelOf(t, max, dial)

	// Three streams whose target never reads, written to without end.
	var sunk [3]atomic.Int64
	for i := range sunk {
		s := open(t, c, "sink")
		go func() {
			buf := make([]byte, 16<<10)
			for {
				n, err := s.Write(buf)
				sunk[i].Add(int64(n))
				if err != nil {
					return
				}
			}
		}()
	}
	// Two streams whose target never stops, and which are never read.
	open(t, c, "flood")
	open(t, c, "flood")

	const bound = 4 * StreamWindow // the window, and a buffer or two each side
	for i := range sunk {
		if v := stalls(t, &sunk[i]); v > bound {
			t.Errorf("a target that never reads took %d bytes before the writer waited, over %d", v, bound)
		}
	}
	if v := stalls(t, &flooded); v > 2*bound {
		t.Errorf("two unread streams took %d bytes from their targets before those waited, over %d", v, 2*bound)
	}
	// The one stream left still works, and at size.
	s := open(t, c, "echo")
	echoes(t, s, "the others are stalled; this one is not")
	within(t, 20*time.Second, "4 MiB on the stream that is not stalled", func() {
		text := bytes.Repeat([]byte("0123456789abcdef"), 4<<20/16)
		go func() { _, _ = s.Write(text) }()
		got := make([]byte, len(text))
		if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, text) {
			t.Errorf("the working stream lost its bytes: %v", err)
		}
	})
}

// A client that gives a stream up frees the target, even one that says nothing.
func TestAStreamGivenUpFreesItsTarget(t *testing.T) {
	gone := make(chan struct{})
	c, _ := tunnelOf(t, 1, targets{"echo": echo, "quiet": func(c net.Conn) {
		_, _ = io.Copy(io.Discard, c)
		close(gone)
	}}.dial(t))
	s := open(t, c, "quiet")
	_, _ = s.Write([]byte("x"))
	_ = s.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the target was left waiting on a stream nobody holds")
	}
	echoes(t, open(t, c, "echo"), "its place is free")
}

func TestADeadConnectionIsNoticed(t *testing.T) {
	c, agent := tunnelOf(t, 4, targets{"echo": echo}.dial(t))
	s := open(t, c, "echo")
	echoes(t, s, "alive")
	_ = agent.Close() // the agent's machine is gone
	within(t, 5*time.Second, "the stream's end", func() {
		if _, err := io.ReadAll(s); err == nil {
			t.Error("a stream on a dead connection ended as if all had arrived")
		}
	})
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the client never learnt the connection had ended")
	}
	if _, err := c.Open(context.Background(), "echo"); !errors.Is(err, ErrClosed) {
		t.Fatalf("open on a dead tunnel: %v, want ErrClosed", err)
	}
}

func TestTheAgentEndsWithItsContextAndTheClientLearnsOfIt(t *testing.T) {
	old := Drain
	Drain = 300 * time.Millisecond // a stream is held open below: the agent ends once its drain is over
	t.Cleanup(func() { Drain = old })
	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, agent, targets{"echo": echo}.dial(t), 4) }()
	c, err := NewClient(context.Background(), gate, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	echoes(t, open(t, c, "echo"), "up")
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve outlived its context")
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the client never learnt the agent had gone")
	}
}

// heldAtItsStop is a connection that holds Serve's stopping function at its
// last step. The connection is closed several times on the way down: by the
// server as it shuts down, by Serve itself, and last by the function Serve
// gave its context, straight from that function. Only that last Close waits
// here to be let go; it says so first (in).
type heldAtItsStop struct {
	net.Conn
	once    sync.Once
	in      chan struct{}
	release chan struct{}
}

func (c *heldAtItsStop) Close() error {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	stopping, server := false, false
	for {
		f, more := frames.Next()
		stopping = stopping || strings.Contains(f.Function, "internal/tunnel.Serve.func")
		server = server || strings.Contains(f.Function, "net/http.")
		if !more {
			break
		}
	}
	if stopping && !server {
		c.once.Do(func() { close(c.in) })
		<-c.release
	}
	return c.Conn.Close()
}

// TestServeReturnsOnlyOnceItsStoppingIsDone: when its context ends, Serve
// stops the agent's side in a function of its own (it takes no new stream,
// waits for the ones in flight, and closes the connection). Serve does not
// return while that function is still under way: nothing of Serve runs once
// Serve has returned. Without that, a caller that waits for Serve and then
// changes what the function reads, as a test that sets Drain does, races it.
func TestServeReturnsOnlyOnceItsStoppingIsDone(t *testing.T) {
	agent, gate := pair(t)
	held := &heldAtItsStop{Conn: agent, in: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	letGo := func() { once.Do(func() { close(held.release) }) }
	defer letGo()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	over := make(chan struct{}) // the one stream's target has been let go: the tunnel is idle
	dial := targets{"echo": func(c net.Conn) { echo(c); close(over) }}.dial(t)
	go func() { served <- Serve(ctx, held, dial, 4) }()
	c, err := NewClient(context.Background(), gate, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := open(t, c, "echo") // the tunnel is up, and has carried a stream
	echoes(t, s, "up")
	_ = s.Close()
	select {
	case <-over:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never ended on the agent's side")
	}

	cancel()
	select {
	case <-held.in: // the stopping function is at its last step, and held there
	case err := <-served:
		t.Fatalf("Serve returned (%v) before what it does to stop had come to its last step", err)
	case <-time.After(3 * Drain):
		t.Fatal("the stopping function never came to closing the connection")
	}
	select {
	case err := <-served:
		t.Fatalf("Serve returned (%v) while what it does to stop was still under way", err)
	case <-time.After(300 * time.Millisecond):
	}
	letGo()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve never returned once its stopping was done")
	}
}

// TestAStreamOpenedForAClientNamesItToTheAgent: the gate opens a stream for a
// client's connection, and the agent's dialer is told whose it is. A stream
// opened for nobody, or with one end only, names nobody.
func TestAStreamOpenedForAClientNamesItToTheAgent(t *testing.T) {
	type told struct {
		from Peer
		ok   bool
	}
	seen := make(chan told, 8)
	inner := targets{"echo": echo}.dial(t)
	c, _ := tunnelOf(t, 4, func(ctx context.Context, name string) (net.Conn, error) {
		from, ok := From(ctx)
		seen <- told{from, ok}
		return inner(ctx, name)
	})
	ctx := context.Background()
	for what, from := range map[string]Peer{
		"over IPv4": {Client: netip.MustParseAddrPort("203.0.113.9:41000"), Server: netip.MustParseAddrPort("198.51.100.1:2222")},
		"over IPv6": {Client: netip.MustParseAddrPort("[2001:db8::9]:41000"), Server: netip.MustParseAddrPort("[2001:db8::1]:2222")},
	} {
		s, err := c.OpenFor(ctx, "echo", from)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		echoes(t, s, "up")
		_ = s.Close()
		if got := <-seen; !got.ok || got.from != from {
			t.Errorf("%s: the agent was told %+v (%v); want %+v", what, got.from, got.ok, from)
		}
	}
	for what, open := range map[string]func() (net.Conn, error){
		"for nobody": func() (net.Conn, error) { return c.Open(ctx, "echo") },
		"with one end only": func() (net.Conn, error) {
			return c.OpenFor(ctx, "echo", Peer{Client: netip.MustParseAddrPort("203.0.113.9:41000")})
		},
	} {
		s, err := open()
		if err != nil {
			t.Fatalf("a stream %s: %v", what, err)
		}
		echoes(t, s, "up")
		_ = s.Close()
		if got := <-seen; got.ok {
			t.Errorf("a stream %s named %+v to the agent", what, got.from)
		}
	}
}

// TestAPeerIsTwoAddressesOrNothing: what the agent reads of the gate's word.
func TestAPeerIsTwoAddressesOrNothing(t *testing.T) {
	if p, err := parsePeer(""); err != nil || p.Known() {
		t.Errorf("no header = %+v, %v; want nobody", p, err)
	}
	want := Peer{Client: netip.MustParseAddrPort("203.0.113.9:41000"), Server: netip.MustParseAddrPort("[2001:db8::1]:25")}
	if p, err := parsePeer(want.String()); err != nil || p != want {
		t.Errorf("%q = %+v, %v", want.String(), p, err)
	}
	for _, bad := range []string{"203.0.113.9:41000", "203.0.113.9 198.51.100.1", "203.0.113.9:41000 198.51.100.1:25 more", "client server", " 198.51.100.1:25", "203.0.113.9:41000 "} {
		if p, err := parsePeer(bad); err == nil {
			t.Errorf("%q was read as %+v", bad, p)
		}
	}
}

// TestAStreamWhosePeerCannotBeReadIsRefusedAndDialsNothing: a peer that is
// not two addresses, or that is said twice, is a bad request, and the target
// is not dialled for it. One that is well said is carried on.
func TestAStreamWhosePeerCannotBeReadIsRefusedAndDialsNothing(t *testing.T) {
	dials := 0
	dial := func(context.Context, string) (net.Conn, error) {
		dials++
		return nil, errors.New("no target in this test")
	}
	ask := func(peers ...string) int {
		r := httptest.NewRequest(http.MethodPost, "/"+base64.RawURLEncoding.EncodeToString([]byte("echo")), nil)
		for _, p := range peers {
			r.Header.Add(peerHeader, p)
		}
		w := httptest.NewRecorder()
		serveStream(w, r, dial)
		return w.Code
	}
	good := "203.0.113.9:41000 198.51.100.1:25"
	for what, peers := range map[string][]string{
		"one address":       {"203.0.113.9:41000"},
		"no ports":          {"203.0.113.9 198.51.100.1"},
		"words":             {"client server"},
		"said twice":        {good, good},
		"said twice, apart": {good, "192.0.2.1:1 198.51.100.1:25"},
	} {
		if code := ask(peers...); code != http.StatusBadRequest {
			t.Errorf("a peer that is %s: %d; want 400", what, code)
		}
	}
	if dials != 0 {
		t.Fatalf("the target was dialled %d times for peers that could not be read", dials)
	}
	if code := ask(good); code != http.StatusForbidden || dials != 1 { // this test's target refuses: the dial is what is counted
		t.Fatalf("a peer well said: %d, %d dials; want the target dialled once", code, dials)
	}
}

// An agent whose target cannot be reached in time gives the client its answer
// when the client stops waiting, and the place is freed.
func TestAnOpenThatIsNotWaitedForFreesItsPlace(t *testing.T) {
	release := make(chan struct{})
	c, _ := tunnelOf(t, 1, func(ctx context.Context, name string) (net.Conn, error) {
		if name == "slow" {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, errors.New("too late")
		}
		a, b := net.Pipe()
		go func() { echo(b); _ = b.Close() }()
		return a, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Open(ctx, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("open: %v, want the deadline", err)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		s, err := c.Open(context.Background(), "echo")
		if err == nil {
			_ = s.Close()
			return
		}
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			t.Fatalf("the place was never freed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// closeSeen is a target's connection that says when the agent has closed it.
type closeSeen struct {
	*net.TCPConn
	once   sync.Once
	closed chan struct{}
}

func (c *closeSeen) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.TCPConn.Close()
}

// A client that has said it has no more to send, and then gives the stream
// up, frees a target that is saying nothing: after the half close no copy is
// left to notice.
func TestAStreamGivenUpAfterAHalfCloseFreesItsTarget(t *testing.T) {
	closed := make(chan struct{})
	halved := make(chan struct{})
	quiet := targets{"quiet": func(c net.Conn) {
		_, _ = io.Copy(io.Discard, c) // to the half close
		close(halved)
		<-closed // and then says nothing
	}}.dial(t)
	c, _ := tunnelOf(t, 1, func(ctx context.Context, name string) (net.Conn, error) {
		up, err := quiet(ctx, name)
		if err != nil {
			return nil, err
		}
		return &closeSeen{TCPConn: up.(*net.TCPConn), closed: closed}, nil
	})
	s := open(t, c, "quiet")
	_, _ = s.Write([]byte("x"))
	_ = s.(interface{ CloseWrite() error }).CloseWrite()
	select {
	case <-halved:
	case <-time.After(5 * time.Second):
		t.Fatal("the half close never reached the target")
	}
	select {
	case <-closed:
		t.Fatal("the target was closed at the half close, before it could answer")
	case <-time.After(200 * time.Millisecond):
	}
	_ = s.Close()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the target was left open on a stream nobody holds")
	}
}

// slowToSend is a connection whose every write waits first: what is sent
// leaves late, as a request does that waits its turn.
type slowToSend struct {
	net.Conn
	by time.Duration
}

func (s slowToSend) Write(p []byte) (int, error) {
	time.Sleep(s.by)
	return s.Conn.Write(p)
}

// slowToHear is a connection on which what arrives is handed over late: a
// link with that much delay on the way back.
type slowToHear struct {
	net.Conn
	by time.Duration
}

func (s slowToHear) Read(p []byte) (int, error) {
	n, err := s.Conn.Read(p)
	time.Sleep(s.by)
	return n, err
}

// tunnelOver is a tunnel of max streams whose gate's end is wrapped by wrap.
func tunnelOver(t *testing.T, max int, wrap func(net.Conn) net.Conn) *Client {
	t.Helper()
	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, agent, targets{"echo": echo}.dial(t), max) }()
	c, err := NewClient(context.Background(), wrap(gate), max)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		cancel()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("the agent's side never ended")
		}
	})
	return c
}

// heldByData is a connection whose writes of a stream's bytes wait first, and
// say that they do. The connection's writer is held for as long, so a request
// made meanwhile waits its turn behind them.
type heldByData struct {
	net.Conn
	by      time.Duration
	holding chan struct{} // a write of a stream's bytes began its wait
}

func (c heldByData) Write(p []byte) (int, error) {
	// A stream's bytes go in DATA frames (RFC 9113, 6.1: the type, the fourth
	// byte, is 0). The empty one that ends a stream is nine bytes, and not held.
	if len(p) > 9 && p[3] == 0 {
		select {
		case c.holding <- struct{}{}:
		default:
		}
		time.Sleep(c.by)
	}
	return c.Conn.Write(p)
}

// TestAPingTimesTheRoundTripAndNotTheWaitBeforeIt: what Ping answers is the
// time from its request being handed to the connection, its turn come, to the
// answer arriving. A link that is slow on the way back is in it; time the
// request waited for its turn is not.
func TestAPingTimesTheRoundTripAndNotTheWaitBeforeIt(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()

	const back = 40 * time.Millisecond
	far := tunnelOver(t, 4, func(c net.Conn) net.Conn { return slowToHear{c, back} })
	for range 3 {
		d, err := far.Ping(ctx)
		if err != nil || d < back || d > 5*time.Second {
			t.Fatalf("a ping over a link %v slow on the way back: %v, %v", back, d, err)
		}
	}

	// A stream's bytes hold the connection's writer for held: a request made
	// then waits its turn behind them, and the wait is not its round trip.
	const held = 300 * time.Millisecond
	holding := make(chan struct{}, 1)
	waits := tunnelOver(t, 4, func(c net.Conn) net.Conn { return heldByData{c, held, holding} })
	s := open(t, waits, "echo")
	text := []byte("a stream's bytes, which the connection's writer is held for")
	for range 3 {
		wrote := make(chan error, 1)
		go func() {
			_, err := s.Write(text)
			wrote <- err
		}()
		select {
		case <-holding:
		case <-time.After(5 * time.Second):
			t.Fatal("the stream's bytes never reached the connection")
		}
		began := time.Now()
		d, err := waits.Ping(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if whole := time.Since(began); whole < held/2 {
			t.Fatalf("the request did not wait its turn: the ping took %v in all, and the connection's writer was held for %v", whole, held)
		}
		if d >= held/2 {
			t.Fatalf("a ping whose request waited its turn for %v answered %v: the wait is in it", held, d)
		}
		if err := <-wrote; err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(s, make([]byte, len(text))); err != nil {
			t.Fatalf("the stream's bytes never came back: %v", err)
		}
	}
}

// heardFirst is a connection on which a request can be answered before the
// writing of it returns: the next so many requests each have their write
// return only once what came back has been handed to the reader, and a moment
// after. So the reader notes the answer before the writer can note the request
// written, which is the order the scheduler sometimes gives on a fast link.
type heardFirst struct {
	net.Conn
	next  atomic.Int32  // the requests still to turn round
	did   atomic.Int32  // the requests turned round
	heard chan struct{} // something was read
}

func newHeardFirst(c net.Conn) *heardFirst {
	return &heardFirst{Conn: c, heard: make(chan struct{}, 1)}
}

// heardFirstFor is how long a write waits once the answer is in: time for the
// reader to note it.
const heardFirstFor = 60 * time.Millisecond

func (c *heardFirst) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		select {
		case c.heard <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (c *heardFirst) Write(p []byte) (int, error) {
	// A request begins with a HEADERS frame (RFC 9113, 4.1: its type is the
	// fourth byte, 1). Nothing else the client writes is turned round.
	request := len(p) >= 9 && p[3] == 1
	if !request || c.next.Load() <= 0 {
		return c.Conn.Write(p)
	}
	c.next.Add(-1)
	select { // what was read before this write is not its answer
	case <-c.heard:
	default:
	}
	n, err := c.Conn.Write(p)
	if err != nil {
		return n, err
	}
	select {
	case <-c.heard:
		c.did.Add(1)
		time.Sleep(heardFirstFor)
	case <-time.After(5 * time.Second):
	}
	return n, err
}

// TestAPingAnsweredBeforeItsWriteReturnsIsTimed: a ping's time starts before
// its request is written, and not once the write has returned. The goroutine
// that writes may not run again until the answer is in, on the same host or a
// near one, and a start taken after the write is then later than the answer.
//
// Before, the start was the standard library's "request written", noted by
// that goroutine: such a ping was "answered and not timed", the gate's figure
// waited fifteen seconds for the next one, and a tunnel came up with no round
// trip about once in 150 runs on a machine of two processors. Asking again at
// once does not mend it: the next request meets the same scheduler.
func TestAPingAnsweredBeforeItsWriteReturnsIsTimed(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	var link *heardFirst
	c := tunnelOver(t, 4, func(c net.Conn) net.Conn { link = newHeardFirst(c); return link })
	for range 3 {
		link.did.Store(0)
		link.next.Store(1)
		d, err := c.Ping(ctx)
		if got := link.did.Load(); got != 1 {
			t.Fatalf("the request was to be answered before its writing returned, and %d were: the test did not make the order it is about", got)
		}
		if err != nil {
			t.Fatalf("a ping answered before its write returned: %v; want its time", err)
		}
		if d <= 0 || d >= heardFirstFor {
			t.Fatalf("it answered %v: the answer was in before the write returned, which was %v later", d, heardFirstFor)
		}
	}
}

// TestAPingHoldsAPlaceThatAStreamTakesFromIt is the last place, in a set
// order. A ping holds a place while it is out, so the tunnel never carries one
// request more than it has places. A stream that then needs that place takes
// it, and the ping is given up with nothing measured: it is not left waiting
// its turn, to answer the wait as a round trip. The place taken is one place:
// the tunnel carries as many streams as before, and no more.
func TestAPingHoldsAPlaceThatAStreamTakesFromIt(t *testing.T) {
	const max = 2
	const held = 400 * time.Millisecond // a ping's request is that long in leaving: it is out for at least that
	c := tunnelOver(t, max, func(c net.Conn) net.Conn { return slowToSend{c, held} })
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()

	first := open(t, c, "echo")
	pinged := make(chan error, 1)
	go func() {
		_, err := c.Ping(ctx)
		pinged <- err
	}()
	time.Sleep(held / 4) // the ping is out, in the last place
	if _, err := c.Ping(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second ping while one is out: %v, want ErrBusy", err)
	}
	second, err := c.Open(ctx, "echo")
	if err != nil {
		t.Fatalf("a stream that needed the place a ping was out in: %v; want the place", err)
	}
	defer second.Close()
	select {
	case err := <-pinged:
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("the ping whose place a stream took: %v; want it given up, ErrBusy", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the ping whose place a stream took never answered")
	}
	echoes(t, second, "the stream that took the ping's place")

	// Two places, both streams': no third stream, and no ping.
	if s, err := c.Open(ctx, "echo"); !errors.Is(err, ErrBusy) {
		if err == nil {
			_ = s.Close()
		}
		t.Fatalf("a third stream on a tunnel of two: %v, want ErrBusy", err)
	}
	if _, err := c.Ping(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("a ping with every place a stream's: %v, want ErrBusy", err)
	}
	// A place freed is a ping's to use, and it gives it back.
	_ = first.Close()
	for range 3 {
		if _, err := c.Ping(ctx); err != nil {
			t.Fatalf("a ping once a place is free: %v", err)
		}
	}
	echoes(t, open(t, c, "echo"), "the place the pings used is a stream's again")
	if s, err := c.Open(ctx, "echo"); !errors.Is(err, ErrBusy) {
		if err == nil {
			_ = s.Close()
		}
		t.Fatalf("a third stream after the pings: %v, want ErrBusy: a ping left a place behind or took one away", err)
	}
}

// TestStreamsOpenedWhileAPingIsOutAreNeverRefused: every place is a stream's
// whatever a ping is doing. As many streams as there are places are opened
// together a moment after a ping left: none is ErrBusy.
func TestStreamsOpenedWhileAPingIsOutAreNeverRefused(t *testing.T) {
	const max = 4
	const held = 30 * time.Millisecond
	c := tunnelOver(t, max, func(c net.Conn) net.Conn { return slowToSend{c, held} })
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	for range 3 * max { // more pings than there are places: each gave its place back
		if _, err := c.Ping(ctx); err != nil {
			t.Fatal(err)
		}
	}
	out := make(chan error, 1)
	go func() {
		_, err := c.Ping(ctx)
		out <- err
	}()
	time.Sleep(held / 3)
	streams := make([]net.Conn, max)
	opened := make([]error, max)
	var wg sync.WaitGroup
	for i := range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			streams[i], opened[i] = c.Open(ctx, "echo")
		}()
	}
	within(t, 10*time.Second, "every stream opened while a ping was out", wg.Wait)
	for i, err := range opened {
		if err != nil {
			t.Fatalf("stream %d, opened while a ping was out: %v", i, err)
		}
		t.Cleanup(func() { _ = streams[i].Close() })
	}
	if err := <-out; err != nil && !errors.Is(err, ErrBusy) {
		t.Fatalf("the ping that was out while the streams opened: %v; want its time, or ErrBusy if a stream took its place", err)
	}
	_ = c.Close()
	if _, err := c.Ping(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("a ping on a tunnel that has ended: %v, want ErrClosed", err)
	}
}

// TestStreamsInFlightFinishWhenTheAgentStops: an agent told to stop takes no
// new stream and lets the ones in flight finish, for Drain at most. A stream
// that ends in that time ends whole; Serve returns once none is left, well
// before Drain; and a stream that never ends is cut when Drain is over.
func TestStreamsInFlightFinishWhenTheAgentStops(t *testing.T) {
	old := Drain
	Drain = 2 * time.Second
	t.Cleanup(func() { Drain = old })

	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, agent, targets{"echo": echo}.dial(t), 4) }()
	c, err := NewClient(context.Background(), gate, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := open(t, c, "echo")
	echoes(t, s, "before the agent is told to stop")

	cancel()
	time.Sleep(100 * time.Millisecond) // the agent has heard
	echoes(t, s, "a stream in flight still carries bytes")
	if n, err := c.Open(context.Background(), "echo"); err == nil {
		_ = n.Close()
		t.Error("an agent that is stopping took a new stream")
	}
	select {
	case <-served:
		t.Fatal("Serve returned with a stream in flight, before Drain was over")
	case <-time.After(200 * time.Millisecond):
	}
	_ = s.Close()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(Drain / 2):
		t.Fatal("Serve waited on though its last stream had ended")
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the client never learnt the agent had gone")
	}
}

// TestAStreamThatNeverEndsIsCutWhenTheDrainIsOver: the wait is bounded.
func TestAStreamThatNeverEndsIsCutWhenTheDrainIsOver(t *testing.T) {
	old := Drain
	Drain = 500 * time.Millisecond
	t.Cleanup(func() { Drain = old })

	agent, gate := pair(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, agent, targets{"echo": echo}.dial(t), 4) }()
	c, err := NewClient(context.Background(), gate, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := open(t, c, "echo")
	echoes(t, s, "up")
	start := time.Now()
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		if took := time.Since(start); took < Drain/2 || took > Drain+3*time.Second {
			t.Fatalf("Serve ended %v after it was told to, with a stream held open; Drain is %v", took, Drain)
		}
	case <-time.After(Drain + 5*time.Second):
		t.Fatal("Serve outlived its drain")
	}
	within(t, 5*time.Second, "the stream that was cut", func() {
		_, err := s.Read(make([]byte, 1))
		if err == nil {
			t.Error("a stream cut at the end of the drain still reads")
		}
	})
}
