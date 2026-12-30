package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/proxyv2"
	"github.com/yongjohnlee80/autopanel/internal/tunnel"
)

// fakeGate is the gate as an agent meets it: a TLS server that asks for a
// client certificate, takes an enrolment, and turns a connection into a
// tunnel it holds the client end of.
type fakeGate struct {
	srv  *httptest.Server
	pool *x509.CertPool

	mu      sync.Mutex
	keys    []string // the digest of each key that asked for a tunnel or enrolled
	tokens  []string
	refuse  bool                // refuse every tunnel
	tunnels chan *tunnel.Client // each tunnel taken
	hold    []net.Conn
}

func newFakeGate(t *testing.T) *fakeGate {
	t.Helper()
	g := &fakeGate{tunnels: make(chan *tunnel.Client, 8)}
	g.srv = httptest.NewUnstartedServer(http.HandlerFunc(g.serve))
	// As the gate does it: the agent's protocol is read and not answered.
	g.srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return &tls.Config{Certificates: g.srv.TLS.Certificates, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}, nil
	}}
	g.srv.StartTLS()
	t.Cleanup(func() {
		g.mu.Lock()
		for _, c := range g.hold {
			_ = c.Close()
		}
		g.mu.Unlock()
		g.srv.Close()
	})
	g.pool = x509.NewCertPool()
	g.pool.AddCert(g.srv.Certificate())
	return g
}

func (g *fakeGate) serve(w http.ResponseWriter, r *http.Request) {
	key := tunnel.KeyDigest(r.TLS.PeerCertificates[0])
	g.mu.Lock()
	g.keys = append(g.keys, key)
	refuse := g.refuse
	g.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == tunnel.EnrolPath:
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.tokens = append(g.tokens, string(b))
		g.mu.Unlock()
		if string(b) != "ape_good" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": "nas"})
	case r.Method == http.MethodGet && r.URL.Path == tunnel.ConnectPath && r.Header.Get("Upgrade") == tunnel.ALPN:
		if refuse {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+tunnel.ALPN+"\r\n\r\n")
		c, err := tunnel.NewClient(context.Background(), conn, 8)
		if err != nil {
			_ = conn.Close()
			return
		}
		g.mu.Lock()
		g.hold = append(g.hold, conn)
		g.mu.Unlock()
		g.tunnels <- c
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *fakeGate) options(t *testing.T, targets map[string]Target) Options {
	t.Helper()
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return Options{Server: "example.com", Key: key, Targets: targets, DialAddr: g.srv.Listener.Addr().String(), Roots: g.pool}
}

func (g *fakeGate) next(t *testing.T) *tunnel.Client {
	t.Helper()
	select {
	case c := <-g.tunnels:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("no tunnel reached the gate")
		return nil
	}
}

func echoAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return l.Addr().String()
}

func run(t *testing.T, o Options) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, o) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the agent never stopped")
		}
	})
}

func TestTheAgentServesItsFilesTargetsAndNoOther(t *testing.T) {
	g := newFakeGate(t)
	o := g.options(t, map[string]Target{"echo": {To: echoAddr(t)}, "gone": {To: "127.0.0.1:1"}})
	run(t, o)
	c := g.next(t)
	ctx := context.Background()

	s, err := c.Open(ctx, "echo")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write([]byte("hello"))
	got := make([]byte, 5)
	if _, err := io.ReadFull(s, got); err != nil || string(got) != "hello" {
		t.Fatalf("read %q, %v", got, err)
	}
	_ = s.Close()

	// Its names are answered; never where they lead.
	s, err = c.Open(ctx, tunnel.TargetsName)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(s)
	var names []string
	if err := json.Unmarshal(b, &names); err != nil || !reflect.DeepEqual(names, []string{"echo", "gone"}) {
		t.Fatalf("the targets' names = %s, %v", b, err)
	}
	if strings.Contains(string(b), "127.0.0.1") {
		t.Fatalf("the agent told the gate an address: %s", b)
	}
	// Anything the file does not list is refused: an address, a port, a path,
	// a name near one it has.
	for _, name := range []string{o.Targets["echo"].To, "127.0.0.1:22", "localhost:22", "22", "echo/", "Echo", "echo\x00", ".", "..", ".targets2", "unix:/run/docker.sock", ""} {
		if _, err := c.Open(ctx, name); !errors.Is(err, tunnel.ErrRefused) {
			t.Errorf("target %q: %v, want refused", name, err)
		}
	}
	if _, err := c.Open(ctx, "gone"); !errors.Is(err, tunnel.ErrRefused) {
		t.Errorf("a target that is not there: %v", err)
	}
}

// within runs f and fails the test if it has not returned in d: a read that
// would wait for ever is a failure, not a test that never ends.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still waiting after %v", d)
	}
}

// headerTarget is a service that reads a PROXY protocol v2 header first: it
// answers each connection's first bytes, as long as a header for an IPv4
// client, and then echoes.
func headerTarget(t *testing.T) (addr string, heads <-chan []byte) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan []byte, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				h := make([]byte, 16+12)
				if _, err := io.ReadFull(c, h); err != nil {
					got <- nil
					return
				}
				got <- h
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().String(), got
}

// TestATargetThatTakesAPROXYHeaderIsToldTheClient: a target whose entry says
// proxy gets a PROXY header first, naming the client the gate named, and then
// the stream's bytes. It is not reached at all for a stream that names no
// client: it would take that stream's first bytes for its header. A target
// whose entry does not say so gets no header, whoever the gate names.
func TestATargetThatTakesAPROXYHeaderIsToldTheClient(t *testing.T) {
	g := newFakeGate(t)
	withHeader, heads := headerTarget(t)
	o := g.options(t, map[string]Target{"mail": {To: withHeader, Proxy: true}, "echo": {To: echoAddr(t)}})
	run(t, o)
	c := g.next(t)
	ctx := context.Background()
	from := tunnel.Peer{Client: netip.MustParseAddrPort("203.0.113.9:41000"), Server: netip.MustParseAddrPort("198.51.100.1:25")}

	s, err := c.OpenFor(ctx, "mail", from)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case h := <-heads:
		if !bytes.Equal(h, proxyv2.Header(from.Client, from.Server)) {
			t.Fatalf("the target's first bytes = %x; want the header naming %v", h, from)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the target was sent no header before the stream's own bytes")
	}
	_, _ = s.Write([]byte("EHLO"))
	got := make([]byte, 4)
	within(t, 3*time.Second, func() {
		if _, err := io.ReadFull(s, got); err != nil || string(got) != "EHLO" {
			t.Errorf("after the header the stream carried %q, %v", got, err)
		}
	})
	_ = s.Close()

	// For nobody: refused, and the target is not dialled.
	if _, err := c.Open(ctx, "mail"); !errors.Is(err, tunnel.ErrRefused) {
		t.Fatalf("a stream that names no client, to a target that takes a header: %v; want refused", err)
	}
	select {
	case h := <-heads:
		t.Fatalf("the target was reached for a stream that named no client (its first bytes: %x)", h)
	case <-time.After(200 * time.Millisecond):
	}

	// A target that takes none gets none.
	s, err = c.OpenFor(ctx, "echo", from)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write([]byte("hello"))
	got = make([]byte, 5)
	within(t, 3*time.Second, func() {
		if _, err := io.ReadFull(s, got); err != nil || string(got) != "hello" {
			t.Errorf("a target with no proxy sent back %q, %v; want the stream's own bytes and nothing before them", got, err)
		}
	})
	_ = s.Close()
}

// TestTheFileMayAskForAPROXYHeader: proxy is the file's to say, a target at a
// time, and off unless it does.
func TestTheFileMayAskForAPROXYHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, []byte("server: example.com\ntargets:\n  mail-in: {to: \"127.0.0.1:2525\", proxy: true}\n  photos: {to: \"127.0.0.1:2283\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Targets["mail-in"].Proxy || f.Targets["photos"].Proxy {
		t.Fatalf("the file's targets = %+v; want proxy for mail-in alone", f.Targets)
	}
}

func TestTheAgentDialsAgainWhenTheTunnelIsLost(t *testing.T) {
	g := newFakeGate(t)
	o := g.options(t, map[string]Target{"echo": {To: echoAddr(t)}})
	run(t, o)
	first := g.next(t)
	_ = first.Close() // the gate restarted
	second := g.next(t)
	s, err := second.Open(context.Background(), "echo")
	if err != nil {
		t.Fatalf("the new tunnel carries nothing: %v", err)
	}
	_ = s.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.keys) < 2 || g.keys[0] != g.keys[1] {
		t.Fatalf("the agent came back as someone else: %v", g.keys)
	}
}

func TestAnAgentTheGateRefusesKeepsTryingAndTheGatesNameIsChecked(t *testing.T) {
	g := newFakeGate(t)
	g.refuse = true
	o := g.options(t, nil)
	if served, err := o.connect(context.Background()); served || !errors.Is(err, ErrRefused) {
		t.Fatalf("connect = %v, %v", served, err)
	}
	// A certificate for another name, or from an issuer the agent does not
	// trust, is no gate of this agent's.
	wrong := o
	wrong.Server = "other.example.net"
	if _, err := wrong.connect(context.Background()); err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("a gate with another name's certificate: %v", err)
	}
	untrusted := o
	untrusted.Roots = x509.NewCertPool()
	if _, err := untrusted.connect(context.Background()); err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("a gate nobody vouches for: %v", err)
	}
}

func TestAListTheAgentCannotServeIsRefused(t *testing.T) {
	key, _ := NewKey()
	for what, o := range map[string]Options{
		"a name in capitals":     {Targets: map[string]Target{"Photos": {To: "127.0.0.1:1"}}},
		"the reserved name":      {Targets: map[string]Target{tunnel.TargetsName: {To: "127.0.0.1:1"}}},
		"a name with a slash":    {Targets: map[string]Target{"a/b": {To: "127.0.0.1:1"}}},
		"an address and no port": {Targets: map[string]Target{"a": {To: "127.0.0.1"}}},
		"no address":             {Targets: map[string]Target{"a": {}}},
		"too many streams":       {MaxStreams: 5000},
	} {
		o.Key, o.Server = key, "example.com"
		if err := Run(context.Background(), o); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
}

func TestAKeyKeepsItsFingerprintThroughItsFile(t *testing.T) {
	key, _ := NewKey()
	b, err := EncodeKey(key)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeKey(b)
	if err != nil || !back.Equal(key) {
		t.Fatalf("DecodeKey = %v", err)
	}
	fp, _ := Fingerprint(key)
	fp2, _ := Fingerprint(back)
	if fp != fp2 || !strings.HasPrefix(fp, "SHA256:") || len(fp) != len("SHA256:")+43 {
		t.Fatalf("fingerprints %q, %q", fp, fp2)
	}
	for _, bad := range []string{"", "not pem", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"} {
		if _, err := DecodeKey([]byte(bad)); err == nil {
			t.Errorf("DecodeKey(%q) succeeded", bad)
		}
	}
}

// cli runs the command against g.
func cli(t *testing.T, g *fakeGate, stdin string, args ...string) (int, string, string) {
	t.Helper()
	reach = func(o *Options) { o.DialAddr, o.Roots = g.srv.Listener.Addr().String(), g.pool }
	t.Cleanup(func() { reach = nil })
	var out, errs bytes.Buffer
	code := Main(args, strings.NewReader(stdin), &out, &errs, "v-test")
	return code, out.String(), errs.String()
}

func TestEnrollingFromTheCommandLine(t *testing.T) {
	g := newFakeGate(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "etc", "agent.yaml")
	keyFile := filepath.Join(dir, "etc", "agent.key")

	// A refused token leaves nothing behind.
	code, _, errs := cli(t, g, "", "--config", config, "enroll", "example.com", "ape_wrong")
	if code != 1 || !strings.Contains(errs, "refused the token") {
		t.Fatalf("a wrong token: %d %q", code, errs)
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Fatal("a refused enrolment left a key")
	}

	// The token on standard input.
	code, out, errs := cli(t, g, "ape_good\n", "--config", config, "enroll", "example.com")
	if code != 0 || !strings.Contains(out, "Enrolled as nas.") || !strings.Contains(out, "SHA256:") {
		t.Fatalf("enroll = %d %q %q", code, out, errs)
	}
	st, err := os.Stat(keyFile)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v, %v", st, err)
	}
	f, err := readFile(config)
	if err != nil || f.Server != "example.com" || len(f.Targets) != 0 {
		t.Fatalf("the file it started = %+v, %v", f, err)
	}
	// The fingerprint it printed is of the key the gate saw.
	key, _ := readKey(keyFile)
	fp, _ := Fingerprint(key)
	cert, _ := certificate(key)
	g.mu.Lock()
	seen := g.keys[len(g.keys)-1]
	g.mu.Unlock()
	if !strings.Contains(out, fp) || seen != tunnel.KeyDigest(cert.Leaf) {
		t.Fatalf("printed %q; the gate saw %s", out, seen)
	}
	if code, out, _ := cli(t, g, "", "--config", config, "fingerprint"); code != 0 || strings.TrimSpace(out) != fp {
		t.Fatalf("fingerprint = %d %q", code, out)
	}

	// Enrolled again (the agent was removed and added): the key stays.
	if code, _, errs := cli(t, g, "", "--config", config, "enroll", "example.com", "ape_good"); code != 0 {
		t.Fatalf("a second enrolment: %q", errs)
	}
	again, _ := readKey(keyFile)
	if !again.Equal(key) {
		t.Fatal("a second enrolment replaced the key")
	}
	// The file is one server's.
	if code, _, errs := cli(t, g, "", "--config", config, "enroll", "elsewhere.example.com", "ape_good"); code != 1 || !strings.Contains(errs, "is for the server") {
		t.Fatalf("another server: %d %q", code, errs)
	}
	for _, args := range [][]string{{"enroll"}, {"enroll", "a", "b", "c"}, {"frobnicate"}} {
		if code, _, _ := cli(t, g, "", append([]string{"--config", config}, args...)...); code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
	if code, _, errs := cli(t, g, "", "--config", config, "enroll", "example.com"); code != 1 || !strings.Contains(errs, "no token") {
		t.Fatalf("no token: %d %q", code, errs)
	}
	if code, out, _ := cli(t, g, "", "version"); code != 0 || strings.TrimSpace(out) != "v-test" {
		t.Fatalf("version = %q", out)
	}
}

// TestCheckSaysWhetherTheAgentCouldRun: check reads the file and the key as
// run does and answers by its status: 0 when the agent could run, 3 on a
// machine that is not enrolled (no file, or no key where the file says its key
// is), 1 for a file or a key that is there and cannot be used, with why. It
// dials nothing and changes nothing. An installer asks it before it starts or
// restarts the agent, and the agent's unit before each start.
func TestCheckSaysWhetherTheAgentCouldRun(t *testing.T) {
	g := newFakeGate(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "agent.yaml")
	check := func() (int, string, string) { return cli(t, g, "", "--config", config, "check") }
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Not enrolled: no file, then a file and no key.
	if code, _, errs := check(); code != 3 || !strings.Contains(errs, "not enrolled") {
		t.Fatalf("no file: %d %q; want 3, not enrolled", code, errs)
	}
	write("server: example.com\ntargets: {}\n")
	if code, _, errs := check(); code != 3 || !strings.Contains(errs, "not enrolled") {
		t.Fatalf("a file and no key: %d %q; want 3, not enrolled", code, errs)
	}
	// A file that cannot be used is said to be so before any key is looked
	// for: with no key it is 1 too, never 3, which an installer would take for
	// a machine to enrol.
	write("server: example.com\ntargets:\n  a: {to: \"nowhere\"}\n")
	if code, _, errs := check(); code != 1 || !strings.Contains(errs, "not host:port") {
		t.Fatalf("a file that cannot be used, and no key: %d %q; want 1, and why", code, errs)
	}
	write("server: example.com\ntargets: {}\n")
	// The key is where the file says, which need not be beside the file.
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(dir, "keys", "nas.key")
	if err := os.MkdirAll(filepath.Dir(elsewhere), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteKey(elsewhere, key); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := check(); code != 3 {
		t.Fatalf("a key that is not where the file says: %d %q; want 3", code, errs)
	}
	for what, line := range map[string]string{"a path beside the file": "keys/nas.key", "a whole path": elsewhere} {
		write("server: example.com\nkey: " + line + "\ntargets:\n  photos: {to: \"127.0.0.1:2283\"}\n")
		if code, out, errs := check(); code != 0 || !strings.Contains(out, "example.com") || errs != "" {
			t.Fatalf("a key named by %s: %d %q %q; want 0", what, code, out, errs)
		}
	}
	// There, and not to be run with: 1, and why.
	for what, c := range map[string]struct{ body, want string }{
		"a target of no shape": {"server: example.com\nkey: keys/nas.key\ntargets:\n  a: {to: \"nowhere\"}\n", "not host:port"},
		"a misspelt field":     {"server: example.com\nkey: keys/nas.key\ntarget: {}\n", "not found"},
		"no server":            {"key: keys/nas.key\ntargets: {}\n", "names no server"},
	} {
		write(c.body)
		if code, _, errs := check(); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%s: %d %q; want 1, %q", what, code, errs, c.want)
		}
	}
	write("server: example.com\nkey: keys/nas.key\ntargets: {}\n")
	if err := os.Chmod(elsewhere, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := check(); code != 1 || !strings.Contains(errs, "read by others") {
		t.Fatalf("a key others can read: %d %q; want 1", code, errs)
	}
	if err := os.WriteFile(elsewhere, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(elsewhere, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := check(); code != 1 || errs == "" {
		t.Fatalf("a key file that holds no key: %d %q; want 1", code, errs)
	}
	g.mu.Lock()
	dialled := len(g.keys)
	g.mu.Unlock()
	if dialled != 0 {
		t.Fatalf("check reached the server %d times", dialled)
	}
}

func TestTheFileIsReadStrictlyAndTheKeyIsItsOwnersAlone(t *testing.T) {
	g := newFakeGate(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "agent.yaml")
	write := func(body string) {
		if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Before enrolment there is no key: run says what to do.
	write("server: example.com\ntargets: {}\n")
	if code, _, errs := cli(t, g, "", "--config", config, "run"); code != 1 || !strings.Contains(errs, "enrol first") {
		t.Fatalf("run with no key: %d %q", code, errs)
	}
	key, _ := NewKey()
	if err := WriteKey(filepath.Join(dir, "agent.key"), key); err != nil {
		t.Fatal(err)
	}
	if err := WriteKey(filepath.Join(dir, "agent.key"), key); err == nil {
		t.Fatal("a key file was replaced")
	}
	for what, c := range map[string]struct{ body, want string }{
		"a misspelt field":     {"server: example.com\ntarget:\n  a: {to: \"127.0.0.1:1\"}\n", "not found"},
		"a misspelt target":    {"server: example.com\ntargets:\n  a: {too: \"127.0.0.1:1\"}\n", "not found"},
		"no server":            {"targets: {}\n", "names no server"},
		"a target of no shape": {"server: example.com\ntargets:\n  a: {to: \"nowhere\"}\n", "not host:port"},
	} {
		write(c.body)
		if code, _, errs := cli(t, g, "", "--config", config, "run"); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%s: %d %q", what, code, errs)
		}
	}
	write("server: example.com\ntargets: {}\n")
	if err := os.Chmod(filepath.Join(dir, "agent.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := cli(t, g, "", "--config", config, "run"); code != 1 || !strings.Contains(errs, "read by others") {
		t.Fatalf("a key others can read: %d %q", code, errs)
	}
	if code, _, errs := cli(t, g, "", "--config", filepath.Join(dir, "none.yaml"), "run"); code != 1 || errs == "" {
		t.Fatalf("no file: %d %q", code, errs)
	}
}
