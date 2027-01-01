package app

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// TestACoreOnProbationOnlySaysWhatItIs: it answers sys.alive with no login,
// refuses every other verb by one name, opens no socket for the gate, and
// leaves the store to the core that starts after it.
func TestACoreOnProbationOnlySaysWhatItIs(t *testing.T) {
	cfg := testConfig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := probation(ctx, cfg, log); err == nil {
		t.Fatal("a store with no user in it passed")
	}
	if err := Init(ctx, cfg, "root", strings.NewReader("a long master passphrase\n")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- probation(ctx, cfg, log) }()
	until(t, "it never answered", func() bool { return hostcontrol.InUse(cfg.Socket) })

	if pid, a, err := alive(ctx, cfg.Socket); err != nil || pid != os.Getpid() || a != (Alive{Version: Version, Probation: true}) {
		t.Errorf("alive = %d %+v, %v; want this process and %q, on probation", pid, a, err, Version)
	}
	c, err := hostcontrol.Dial(ctx, cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var a Alive
	if err := c.Call(ctx, "sys.alive", nil, &a); err != nil || !a.Probation {
		t.Errorf("sys.alive = %+v, %v", a, err)
	}
	n := 0
	for _, m := range contractModules() {
		for _, v := range m.Verbs() {
			if v.Verb == "sys.alive" {
				continue
			}
			n++
			if err := c.Call(ctx, v.Verb, nil, nil); wireCode(err) != -32294 {
				t.Errorf("%s on probation = %v", v.Verb, err)
			}
		}
	}
	if n < 100 {
		t.Errorf("only %d verbs were tried", n)
	}
	if err := c.Call(ctx, "auth.login", auth.Login{User: "root", Passphrase: "a long master passphrase"}, nil); wireCode(err) != -32294 {
		t.Errorf("a login on probation = %v", err)
	}
	if _, err := os.Stat(cfg.LinkSocket); !os.IsNotExist(err) {
		t.Errorf("the gate has a socket to ask on: %v", err)
	}
	if err := probation(ctx, cfg, log); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second one = %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("it ended with %v", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go func() { done <- CoreContext(ctx, cfg, log, nil) }()
	coreUp(t, cfg, done)
	if pid, a, err := alive(ctx, cfg.Socket); err != nil || pid != os.Getpid() || a != (Alive{Version: Version}) {
		t.Errorf("the core's alive = %d %+v, %v", pid, a, err)
	}
	cancel()
	<-done
}

// TestAnOlderCoreAnswersWithoutItsVersion: one from before sys.alive.
func TestAnOlderCoreAnswersWithoutItsVersion(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(filepath.Dir(cfg.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := alive(ctx, cfg.Socket); err == nil {
		t.Error("no core at all is alive")
	}
	srv, err := hostcontrol.Listen(cfg.Socket, slog.New(slog.NewTextHandler(io.Discard, nil)), hostcontrol.Access{}, noVerbs{})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Run(ctx) }()
	if pid, a, err := alive(ctx, cfg.Socket); err != nil || pid != os.Getpid() || a.Version != "-" {
		t.Errorf("alive = %d %+v, %v", pid, a, err)
	}
}

type noVerbs struct{}

func (noVerbs) Name() string                 { return "none" }
func (noVerbs) Verbs() []module.Verb         { return nil }
func (noVerbs) Errors() []module.PublicError { return nil }

// TestProbationChangesNothingButTheStore: the files of the state directory
// are the store's own, and the store's rows are what they were.
func TestProbationChangesNothingButTheStore(t *testing.T) {
	cfg := testConfig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := Init(ctx, cfg, "root", strings.NewReader("a long master passphrase\n")); err != nil {
		t.Fatal(err)
	}
	audit := func() int {
		st, err := store.Open(context.Background(), storeConfig(cfg))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		es, err := st.AuditLog(context.Background(), "", 1000)
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	before := audit()
	done := make(chan error, 1)
	go func() { done <- probation(ctx, cfg, log) }()
	until(t, "it never answered", func() bool { return hostcontrol.InUse(cfg.Socket) })
	cancel()
	<-done
	if after := audit(); after != before {
		t.Errorf("%d audit entries; there were %d", after, before)
	}
	_ = filepath.WalkDir(cfg.StateDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(d.Name(), "autopanel.db") {
			t.Errorf("it left %s", p)
		}
		return nil
	})
}

// TestTheCoresEnvironmentIsSystemdsReading: what the installer's questions go by
// is what systemd prints for the file, and nothing of the caller's own.
func TestTheCoresEnvironmentIsSystemdsReading(t *testing.T) {
	const file = "/etc/autopanel/autopanel.env"
	call := "/usr/bin/systemd-run --quiet --wait --pipe --collect -p EnvironmentFile=" + file + " /usr/bin/env -0"
	was := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, kv := range was {
			k, v, _ := strings.Cut(kv, "=")
			_ = os.Setenv(k, v)
		}
	})
	// An installed AutoPanel has its folder, by which the state is found. Where
	// none is, as where these tests run, a home stands in for it.
	home := "HOME=" + t.TempDir() + "\x00"
	ask := func(out string, args ...string) (string, string, int) {
		t.Helper()
		out = home + out
		fakeHostReads(t, nil, map[string]string{call: out})
		_ = os.Setenv(coreEnvVar, file)
		_ = os.Setenv("AUTOPANEL_POSTGRES_DSN", "the caller's")
		var stdout, stderr bytes.Buffer
		code := upgradeStep(args, &stdout, &stderr)
		return stdout.String(), stderr.String(), code
	}
	out, said, code := ask("PATH=/usr/bin\x00AUTOPANEL_STORE_ENGINE=postgres\x00AUTOPANEL_POSTGRES_DSN=postgres://x/a b\nc\x00AUTOPANEL_SOCKET=/run/x.sock\x00", "--settings")
	if code != 0 || out != "engine=postgres\nsocket=/run/x.sock\n" || os.Getenv("AUTOPANEL_POSTGRES_DSN") != "postgres://x/a b\nc" {
		t.Errorf("%d: %q %q; the DSN is %q", code, out, said, os.Getenv("AUTOPANEL_POSTGRES_DSN"))
	}
	if out, _, code := ask("PATH=/usr/bin\x00", "--settings"); code != 0 || out != "engine=sqlite\nsocket=\n" || os.Getenv("AUTOPANEL_POSTGRES_DSN") != "" {
		t.Errorf("nothing set: %d %q, and the caller's DSN is %q", code, out, os.Getenv("AUTOPANEL_POSTGRES_DSN"))
	}
	for name, c := range map[string]struct{ given, why string }{
		"another folder":            {"AUTOPANEL_STATE_DIR=/x\x00", "sets AUTOPANEL_STATE_DIR"},
		"systemd's own word for it": {"STATE_DIRECTORY=/x\x00", "sets STATE_DIRECTORY"},
		"PostgreSQL's own":          {"PGHOST=db\x00", "sets PGHOST"},
		"no store there is":         {"AUTOPANEL_STORE_ENGINE=mysql\x00", `"mysql" is no store there is`},
		"no variable":               {"what\x00", "is not understood"},
	} {
		if out, said, code := ask(c.given, "--settings"); code != 1 || out != "" || !strings.Contains(said, c.why) {
			t.Errorf("%s: %d %q %q; want it refused because it %s", name, code, out, said, c.why)
		}
	}
	_ = os.Setenv(coreEnvVar, "/etc/another.env") // systemd says nothing of it
	var stdout, stderr bytes.Buffer
	if code := upgradeStep([]string{"--settings"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "what systemd reads in /etc/another.env") {
		t.Errorf("a file that is not read: %d %q %q", code, stdout.String(), stderr.String())
	}
}

// TestTheInstallersCommands, by the program's own entry: what the installer
// reads is on stdout alone, a command that fails says why and ends above 0,
// and one that is asked wrongly touches nothing.
func TestTheInstallersCommands(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "none.sock")
	for k, v := range map[string]string{coreEnvVar: "", "AUTOPANEL_STATE_DIR": dir, "AUTOPANEL_SOCKET": socket, "AUTOPANEL_STORE_ENGINE": "sqlite", "AUTOPANEL_POSTGRES_DSN": ""} {
		t.Setenv(k, v)
	}
	for _, c := range []struct {
		engine string
		args   []string
		code   int
		out    string // the whole of stdout
		said   string // a part of stderr
	}{
		{"sqlite", []string{"--settings"}, 0, "engine=sqlite\nsocket=" + socket + "\n", ""},
		{"none", []string{"--settings"}, 1, "", "is no store there is"},
		{"sqlite", []string{"--alive"}, 1, "", "autopanel --alive: "}, // nothing answers
		{"sqlite", []string{"--store-keep", filepath.Join(dir, "kept")}, 1, "", "a SQLite store is a file"},
		{"sqlite", []string{"--store-restore", filepath.Join(dir, "kept"), "id"}, 1, "", "a SQLite store is a file"},
		{"sqlite", []string{"--store-keep"}, 2, "", "usage:"},
		{"sqlite", []string{"--store-restore", filepath.Join(dir, "kept")}, 2, "", "usage:"},
		{"none", []string{"--probation"}, 1, "", "autopanel on probation stopped"},
	} {
		t.Setenv("AUTOPANEL_STORE_ENGINE", c.engine)
		var out, said strings.Builder
		code := Main(c.args, &out, &said)
		if code != c.code || out.String() != c.out || !strings.Contains(said.String(), c.said) {
			t.Errorf("%v on %s = %d, %q, %q; want %d, %q and %q", c.args, c.engine, code, out.String(), said.String(), c.code, c.out, c.said)
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v; want nothing", left, err)
	}
}
