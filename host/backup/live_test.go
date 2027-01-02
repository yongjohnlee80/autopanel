package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

// TestResticInItsUnit runs the real restic in the real unit, as root, on a test
// machine: AUTOPANEL_TEST_RESTIC is the program.
func TestResticInItsUnit(t *testing.T) {
	program := os.Getenv("AUTOPANEL_TEST_RESTIC")
	if program == "" {
		t.Skip("AUTOPANEL_TEST_RESTIC names no restic")
	}
	if os.Getuid() != 0 {
		t.Fatal("only root can start a unit")
	}
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp("/var/lib", "autopanel-test-backup-")
	must(err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home, repo, secret := filepath.Join(dir, "shop"), filepath.Join(dir, "repo"), filepath.Join(dir, "secret")
	for _, d := range []string{filepath.Join(home, "stack", "data"), filepath.Join(home, "v", "_data"), repo, secret} {
		must(os.MkdirAll(d, 0o700))
	}
	const hosts = "the host's own"
	must(os.WriteFile(filepath.Join(secret, "keyslot"), []byte(hosts), 0o600))
	must(os.WriteFile(filepath.Join(home, "stack", "data", "a"), []byte("one"), 0o600))
	must(os.Chown(filepath.Join(home, "stack", "data", "a"), 200033, 200033)) // another's, which root reads by its capability
	must(os.WriteFile(filepath.Join(home, "v", "_data", "b"), bytes.Repeat([]byte("x"), 1<<20), 0o600))
	key := []byte("a key of this test")
	folders := []string{"stack", "v/_data"}
	r := &Repository{
		Restic: &Restic{Place: Place{Folder: repo}, Runtime: filepath.Join("/run", filepath.Base(dir)), Cache: filepath.Join(dir, "cache"), program: program,
			Secrets: func(context.Context) ([]byte, Remote, error) { return key, Remote{}, nil }},
		Stack: func(context.Context, string, string) (Stack, error) { return Stack{Home: home, Folders: folders}, nil },
		Now:   time.Now,
	}
	t.Cleanup(func() { _ = os.RemoveAll(r.Runtime) })
	if err := r.DropLive(ctx, "shop"); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("a place with none: %v", err)
	}
	if made, err := r.Make(ctx); !made || err != nil {
		t.Fatalf("made: %v, %v", made, err)
	}
	if made, err := r.Make(ctx); made || err != nil {
		t.Fatalf("made again: %v, %v", made, err)
	}
	must(r.Ready(ctx))
	must(r.Live(ctx, "shop", "r1"))
	must(os.WriteFile(filepath.Join(home, "stack", "data", "a"), []byte("two"), 0o600))
	c, err := r.Keep(ctx, "shop", backup.Run{ID: "r1"})
	must(err)
	if c.Files != 2 || c.Bytes != 3+1<<20 || c.Snapshot == "" {
		t.Errorf("the kept copy: %+v", c)
	}
	must(r.DropLive(ctx, "shop"))

	// As somebody with the key reads it, outside any unit.
	restic := func(args ...string) string {
		cmd := exec.Command(program, append([]string{"-r", repo, "--cache-dir", r.Cache, "--quiet"}, args...)...)
		cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+string(key))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if l := restic("snapshots", "--json"); strings.Count(l, `"short_id"`) != 1 || !strings.Contains(l, c.Snapshot) {
		t.Errorf("the copies that are left: %s", l)
	}
	if got := restic("dump", c.Snapshot, filepath.Join(home, "stack", "data", "a")); got != "two" {
		t.Errorf("the kept copy has %q", got)
	}

	// The stack's user puts a link in the way after it was looked at: what is
	// copied is the link.
	must(os.RemoveAll(filepath.Join(home, "v")))
	must(os.MkdirAll(filepath.Join(home, "v"), 0o700))
	must(os.Symlink(secret, filepath.Join(home, "v", "_data")))
	if _, err := r.Keep(ctx, "shop", backup.Run{ID: "r2"}); !errors.Is(err, ErrLink) {
		t.Errorf("a link is in the way: %v", err)
	}
	late, err := r.copy(ctx, "shop", "r2", kept+","+night, []string{home}, []string{filepath.Join(home, "stack"), filepath.Join(home, "v/_data")}, time.Minute)
	must(err)
	must(os.Mkdir(filepath.Join(dir, "back"), 0o700))
	restic("restore", late.Snapshot, "--target", filepath.Join(dir, "back"))
	if out, err := exec.Command("grep", "-r", hosts, filepath.Join(dir, "back")).CombinedOutput(); err == nil {
		t.Errorf("the host's own is in the copy: %s", out)
	}
	if to, err := os.Readlink(filepath.Join(dir, "back", home, "v/_data")); err != nil || to != secret {
		t.Errorf("the link is copied as %q, %v", to, err)
	}

	// The recovery key opens it, and the one before it no longer does.
	opens := func(k string) bool {
		cmd := exec.Command(program, "-r", repo, "--cache-dir", r.Cache, "--quiet", "cat", "config")
		cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+k)
		return cmd.Run() == nil
	}
	one, two := backup.NewKey(), backup.NewKey()
	must(r.NewRecovery(ctx, []byte(one)))
	if !opens(one) {
		t.Error("the recovery key does not open it")
	}
	must(r.NewRecovery(ctx, []byte(two)))
	if opens(one) || !opens(two) || !opens(string(key)) {
		t.Errorf("after another: the first opens it %v, the second %v, this host's %v", opens(one), opens(two), opens(string(key)))
	}

	// Another key, and one that the unit's file cannot hold for the next run.
	old := key
	key = []byte("another")
	if err := r.Ready(ctx); !errors.Is(err, ErrKey) {
		t.Errorf("another key: %v", err)
	}
	key = old

	// A copy that is given up is ended, and the next run begins on what it left.
	folders = []string{"stack"}
	for i := range 40 {
		f, err := os.Create(filepath.Join(home, "stack", "data", "big"+string(rune('A'+i))))
		must(err)
		rnd, err := os.Open("/dev/urandom")
		must(err)
		_, err = io.Copy(f, io.LimitReader(rnd, 32<<20))
		must(errors.Join(err, f.Close(), rnd.Close()))
	}
	short, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	began := time.Now()
	_, err = r.Keep(short, "shop", backup.Run{ID: "r3"})
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 40*time.Second {
		t.Errorf("given up: %v after %s", err, time.Since(began))
	}
	if out, _ := exec.Command("systemctl", "is-active", Unit).Output(); strings.TrimSpace(string(out)) == "active" {
		t.Error("its unit is still at work")
	}
	if _, err := os.Stat(filepath.Join(r.Runtime, "secrets")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the secrets are left: %v", err)
	}
	must(r.Ready(ctx))
	if c, err := r.Keep(ctx, "shop", backup.Run{ID: "r4"}); err != nil || c.Files != 41 {
		t.Errorf("the next one: %+v, %v", c, err)
	}
	restic("check", "--read-data")
}
