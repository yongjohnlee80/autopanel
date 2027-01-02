package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	_, err = r.AddRecovery(ctx, []byte(one))
	must(err)
	id, err := r.AddRecovery(ctx, []byte(two))
	must(err)
	if !opens(one) || !opens(two) {
		t.Error("a recovery key does not open it")
	}
	must(r.OnlyRecovery(ctx, id))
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
	// And one that waits for a place that answers nobody: restic would try for a
	// quarter of an hour.
	deaf, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	far := *r.Restic
	far.Place = Place{Endpoint: "https://" + deaf.Addr().String(), Bucket: "copies"}
	far.Secrets = func(context.Context) ([]byte, Remote, error) { return key, Remote{KeyID: "a", Secret: "b"}, nil }
	short, cancel = context.WithTimeout(ctx, 3*time.Second)
	began = time.Now()
	_, err = far.do(short, job{args: []string{"cat", "config"}, most: time.Minute})
	cancel()
	must(deaf.Close())
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 45*time.Second {
		t.Errorf("a place that answers nobody: %v after %s", err, time.Since(began))
	}
	must(r.Ready(ctx))
	if c, err := r.Keep(ctx, "shop", backup.Run{ID: "r4"}); err != nil || c.Files != 41 {
		t.Errorf("the next one: %+v, %v", c, err)
	}
	restic("check", "--read-data")

	// AutoPanel's own, the rule, the room and the weekly look.
	looked := ""
	r.Self = Self{Dir: filepath.Join(dir, "self"), Store: func(_ context.Context, to string) error {
		return os.WriteFile(filepath.Join(to, "store.db"), []byte("rows"), 0o600)
	}, Look: func(_ context.Context, in string) error {
		b, err := os.ReadFile(filepath.Join(in, "store.db"))
		looked = string(b)
		return err
	}, Sheet: func(context.Context) (backup.HostSheet, error) { return backup.HostSheet{AutoPanel: "v1"}, nil }}
	if err := r.Check(ctx, 1, 12); err == nil {
		t.Error("a repository with no copy of AutoPanel itself is well")
	}
	for range 2 {
		must(r.Snapshot(ctx))
		if c, err := r.KeepHost(ctx, "r4", []backup.Part{{Stack: "shop", Outcome: backup.Failed, Why: "no"}}); err != nil || c.Files != 2 {
			t.Fatalf("AutoPanel's own: %+v, %v", c, err)
		}
	}
	if _, err := r.Keep(ctx, "shop", backup.Run{ID: "r5", Stack: "shop"}); err != nil {
		t.Fatal(err)
	}
	count := func() int { return strings.Count(restic("snapshots", "--json"), `"short_id"`) }
	before := count()
	rule := backup.Rule{Daily: 7, Weekly: 4, Monthly: 6}
	must(r.LetGo(ctx, rule))
	// One a day of each: the last night's of shop, the one of shop alone, and
	// AutoPanel's; and the oldest of a kind, which restic keeps while there are
	// fewer than the rule would keep.
	if got := count(); before != 6 || got != 5 {
		t.Errorf("%d copies, want 6, and %d once old ones were let go, want 5", before, got)
	}
	// A second run of the day that ends before AutoPanel's own copy: what the
	// first one's sheet names stays, though the day's last is another.
	first, err := r.Keep(ctx, "shop", backup.Run{ID: "r6"})
	must(err)
	must(r.Snapshot(ctx))
	_, err = r.KeepHost(ctx, "r6", []backup.Part{{Stack: "shop", Outcome: backup.Whole, Copy: first}})
	must(err)
	_, err = r.Keep(ctx, "shop", backup.Run{ID: "r7"})
	must(err)
	must(r.LetGo(ctx, rule))
	if !strings.Contains(restic("snapshots", "--json"), first.Snapshot) {
		t.Error("a copy went that a sheet names")
	}
	must(r.Prune(ctx))
	for part := 1; part <= 12; part++ {
		must(r.Check(ctx, part, 12))
	}
	if _, err := os.Stat(r.Self.Dir); looked != "rows" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the store's copy has %q; its folder: %v", looked, err)
	}
	r.Self.Look = func(context.Context, string) error { return errors.New("it does not open") }
	if err := r.Check(ctx, 1, 12); err == nil {
		t.Error("a copy that does not open is well")
	}
	// A stack put back: its files with the owners they have here, another's among
	// them, its links, its modes; and what it had is kept.
	sheet := filepath.Join(r.Runtime, "sheet")
	from := backup.Owner{UID: 0, GID: 0, SubUID: backup.Range{First: 200000, Count: 65536}, SubGID: backup.Range{First: 200000, Count: 65536}}
	here := from
	here.UID, here.GID, here.SubUID.First, here.SubGID.First = 4001, 4002, 500000, 600000
	b, err := json.Marshal(backup.StackSheet{Version: backup.SheetVersion, Stack: "shop", Home: home, Folders: folders, Owner: from, Applied: json.RawMessage("{}")})
	must(errors.Join(err, os.MkdirAll(sheet, 0o700), os.WriteFile(filepath.Join(sheet, backup.StackSheetFile), b, 0o600)))
	r.Stack = func(context.Context, string, string) (Stack, error) {
		return Stack{Home: home, Folders: folders, Sheet: sheet}, nil
	}
	data := filepath.Join(home, "stack", "data")
	for i := range 40 {
		must(os.Remove(filepath.Join(data, "big"+string(rune('A'+i)))))
	}
	must(os.Link(filepath.Join(data, "a"), filepath.Join(data, "another-name-of-a")))
	must(errors.Join(os.Symlink("/nowhere", filepath.Join(data, "link")), os.WriteFile(filepath.Join(data, "suid"), nil, 0o700), os.Chown(filepath.Join(data, "suid"), 200000, 200007), os.Chmod(filepath.Join(data, "suid"), 0o750|os.ModeSetuid)))
	put, err := r.Keep(ctx, "shop", backup.Run{ID: "r8", Stack: "shop"})
	must(err)
	must(os.WriteFile(filepath.Join(data, "a"), []byte("written since"), 0o600))
	shelf := &Shelf{Restic: r.Restic, Root: dir, Owner: func(string) (backup.Owner, error) { return here, nil }}
	got, err := shelf.Sheet(ctx, put.Snapshot)
	if err != nil || got.Home != home || got.Owner != from {
		t.Fatalf("its sheet: %+v, %v", got, err)
	}
	back := backup.Restore{ID: "abc1", Stack: "shop", Snapshot: put.Snapshot, Files: put.Files, Paths: []backup.Path{{Path: "stack/data"}}}
	must(shelf.Fetch(ctx, back))
	must(shelf.Keep(ctx, back, "stack/data"))
	must(shelf.Place(ctx, back, "stack/data"))
	must(shelf.Drop(ctx, back))
	for name, want := range map[string]string{"a": "two 500033:600033 600", "suid": " 500000:600007 4750"} {
		text, err := os.ReadFile(filepath.Join(data, name))
		must(err)
		out, err := exec.Command("stat", "-c", "%u:%g %a", filepath.Join(data, name)).Output()
		must(err)
		if got := string(text) + " " + strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if to, err := os.Readlink(filepath.Join(data, "link")); err != nil || to != "/nowhere" {
		t.Errorf("the link is %q, %v", to, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".kept/shop/abc1/stack/data/a")); err != nil || string(b) != "written since" {
		t.Errorf("what it had: %q, %v", b, err)
	}
	here.SubUID.Count = 10 // and one that has no place here is refused before anything is touched
	if err := shelf.Fetch(ctx, back); err == nil || !strings.Contains(err.Error(), "no place for") {
		t.Errorf("an owner beyond this host's range: %v", err)
	}
	must(shelf.Drop(ctx, back))

	// Data that is lost is found.
	packs, _ := filepath.Glob(filepath.Join(repo, "data", "*", "*"))
	for _, p := range packs {
		must(os.Truncate(p, 10))
	}
	if err := r.Check(ctx, 1, 1); err == nil {
		t.Error("a repository whose data is cut is well")
	}
}
