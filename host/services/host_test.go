package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

func TestParsing(t *testing.T) {
	for out, want := range map[string][2]int{
		"podman version 5.4.2\n":      {5, 4},
		"podman version 4.3.1":        {4, 3},
		"podman version 4.9.4-rhel\n": {4, 9},
	} {
		if major, minor, ok := parseVersion(out); !ok || [2]int{major, minor} != want {
			t.Errorf("parseVersion(%q) = %d.%d, %v", out, major, minor, ok)
		}
	}
	for _, out := range []string{"", "podman", "podman version five"} {
		if _, _, ok := parseVersion(out); ok {
			t.Errorf("parseVersion(%q) read a version", out)
		}
	}

	// systemctl show answers one block per unit, with a blank line between.
	show := "Id=chat-synapse.service\nMemoryCurrent=9437184\nActiveState=active\nSubState=running\nNRestarts=2\nActiveEnterTimestamp=@1700000000\nCPUUsageNSec=801710000\n" +
		"\nId=chat-element.service\nMemoryCurrent=[not set]\nActiveState=failed\nSubState=failed\nNRestarts=0\nActiveEnterTimestamp=\nCPUUsageNSec=[not set]\n"
	units := parseShow(show)
	if r := units["chat-synapse.service"]; r != (services.Running{Active: "active", Sub: "running", MemoryBytes: 9437184, Restarts: 2, Since: 1700000000, CPUNanos: 801710000}) {
		t.Errorf("parseShow of a running unit = %+v", r)
	}
	if r := units["chat-element.service"]; len(units) != 2 || r != (services.Running{Active: "failed", Sub: "failed"}) {
		t.Errorf("parseShow of a unit that never ran = %+v; a property with no value reads as zero", r)
	}

	health := parseHealth("chat-synapse\tUp 2 minutes (healthy)\nchat-element\tUp 3 seconds (starting)\nchat-db\tUp 2 hours\nchat-x\tExited (1) 2 hours ago\nchat-y\tUp 1 minute (unhealthy)\n")
	if want := map[string]string{"chat-synapse": "healthy", "chat-element": "starting", "chat-y": "unhealthy"}; !reflect.DeepEqual(health, want) {
		t.Errorf("parseHealth = %v; want %v", health, want)
	}

	if first, count := subRange("ap-chat", "johno:100000:65536\nap-chat:165536:65536\n"); first != 165536 || count != 65536 {
		t.Errorf("subRange = %d, %d", first, count)
	}

	got := logLines("2026-11-12T10:00:00+00:00 host turn[9]: started\n\x1b[31mred\x1b[0m\tx\n\n")
	if want := []string{"2026-11-12T10:00:00+00:00 host turn[9]: started", "[31mred[0m x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("logLines = %q", got)
	}
}

func TestSubIDsAreGivenAboveEveryRange(t *testing.T) {
	uids := "johno:100000:65536\nap-mail:165536:65536\n# a comment\nbroken\n"
	gids := "johno:100000:65536\nap-mail:231072:65536\n"
	if start, has := nextSubID("ap-turn", uids, gids); has || start != 296608 {
		t.Errorf("a new user = %d, %v; want the first id above both tables", start, has)
	}
	if _, has := nextSubID("ap-mail", uids, gids); !has {
		t.Error("a user in both tables was given a second range")
	}
	if start, has := nextSubID("ap-turn", "", ""); has || start != 100000 {
		t.Errorf("empty tables = %d, %v", start, has)
	}
}

// TestFilesStayInsideTheServicesDirectory: the directory is the service's
// own, so a link planted in it must not send a write by root elsewhere.
func TestFilesStayInsideTheServicesDirectory(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	files := []services.File{
		{Path: "config/turnserver.conf", Mode: 0o400, Body: []byte("one")},
		{Path: ".config/containers/systemd/turn.container", Mode: 0o600, Body: []byte("unit")},
	}
	if err := writeFiles(home, uid, gid, files); err != nil {
		t.Fatal(err)
	}
	files[0].Body = []byte("two") // a second deploy replaces a read-only file
	if err := writeFiles(home, uid, gid, files); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, "config/turnserver.conf"))
	fi, _ := os.Stat(filepath.Join(home, "config/turnserver.conf"))
	if err != nil || string(b) != "two" || fi.Mode().Perm() != 0o400 {
		t.Fatalf("the file = %q, %v, mode %v", b, err, fi.Mode().Perm())
	}
	if di, _ := os.Stat(filepath.Join(home, ".config/containers")); di.Mode().Perm() != 0o700 {
		t.Fatalf("a directory on the way is %v", di.Mode().Perm())
	}
	if entries, _ := os.ReadDir(filepath.Join(home, "config")); len(entries) != 1 {
		t.Fatalf("the directory holds %d entries; a temporary file was left", len(entries))
	}

	for _, bad := range []string{"../escape", "/etc/passwd", ".", "config/../../escape"} {
		if err := writeFiles(home, uid, gid, []services.File{{Path: bad, Mode: 0o600}}); err == nil {
			t.Errorf("a file at %q was written", bad)
		}
	}
	// The service replaces its config directory with a link to somewhere else.
	if err := os.RemoveAll(filepath.Join(home, "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "config")); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(home, uid, gid, files[:1]); err == nil {
		t.Error("a write through a link out of the directory succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("the write landed outside: %v", entries)
	}
	// And a link in place of the file itself is replaced, not followed.
	if err := os.Remove(filepath.Join(home, "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "victim")
	if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, "config/turnserver.conf")); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(home, uid, gid, files[:1]); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "untouched" {
		t.Fatalf("the link's target now holds %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(home, "config/turnserver.conf")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the file after the write: %v, %v", fi, err)
	}
}

// tree writes files under dir, each with its mode.
func tree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for file, text := range files {
		p := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// TestADefinitionIsStagedThenCommitted: the files an apply moves are the ones
// the review hashed, and what a container wrote is never written again.
func TestADefinitionIsStagedThenCommitted(t *testing.T) {
	ctx := context.Background()
	root, defs := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks")
	h := New(root, defs)
	tree(t, defs, map[string]string{
		"chat/compose.yaml": "services: {}\n", "chat/.env": "TOKEN=secret\n",
		"chat/element-config.json": "{}\n", "chat/conf/a.conf": "a\n", "chat/conf/sub/b.conf": "b\n",
		"chat/not-mounted.txt": "left alone\n",
		"empty/readme.txt":     "no compose file here\n",
	})
	if err := os.Mkdir(filepath.Join(defs, "Not-A-Name"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(defs, "chat/.env"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Available(ctx); err != nil || !reflect.DeepEqual(got, []string{"chat"}) {
		t.Fatalf("Available = %v, %v; want the one folder with a compose.yaml", got, err)
	}
	if _, _, err := h.Stage(ctx, "empty"); !errors.Is(err, services.ErrNoDefinition) {
		t.Fatalf("staging a folder with no compose.yaml = %v", err)
	}
	if _, _, err := h.Stage(ctx, "nothing"); !errors.Is(err, services.ErrNoDefinition) {
		t.Fatalf("staging a folder that is not there = %v", err)
	}

	compose, env, err := h.Stage(ctx, "chat")
	if err != nil || string(compose) != "services: {}\n" || string(env) != "TOKEN=secret\n" {
		t.Fatalf("Stage = %q, %q, %v", compose, env, err)
	}
	// The definition changes after it was staged: the staged copy does not.
	tree(t, defs, map[string]string{"chat/compose.yaml": "services: {changed: {}}\n"})
	files, missing, links, err := h.StagePaths(ctx, "chat", []string{"element-config.json", "conf", "gone.txt"})
	if err != nil || !reflect.DeepEqual(missing, []string{"gone.txt"}) || len(links) != 0 {
		t.Fatalf("StagePaths: missing %v, links %v, %v", missing, links, err)
	}
	m := services.NewManifest(files)
	var paths []string
	modes := map[string]uint32{}
	for _, f := range m.Files {
		paths = append(paths, f.Path)
		modes[f.Path] = f.Mode
	}
	if want := []string{".env", "compose.yaml", "conf/a.conf", "conf/sub/b.conf", "element-config.json"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("the staged files = %v; want %v", paths, want)
	}
	if modes[".env"] != 0o400 || modes["compose.yaml"] != 0o400 || modes["element-config.json"] != 0o444 {
		t.Errorf("the modes = %v; .env is its user's alone, and no managed file can be written", modes)
	}
	if st, _ := os.Stat(h.staging("chat")); st.Mode().Perm() != 0o700 {
		t.Errorf("the staging folder is %v; it is root's alone", st.Mode().Perm())
	}
	if got := read(t, filepath.Join(h.staging("chat"), "compose.yaml")); got != "services: {}\n" {
		t.Errorf("the staged compose file = %q; it is what was read, not what the folder holds now", got)
	}

	// The stack's own folder: a container wrote its database there.
	home := h.home("chat")
	tree(t, home, map[string]string{"stack/synapse/homeserver.db": "the history", "stack/old.conf": "stale", "stack/.autopanel/gone.env": "X=1\n"})
	present, links, err := h.Look(ctx, "chat", []string{"synapse", "old.conf", "new"})
	if err != nil || !present["synapse"] || !present["old.conf"] || present["new"] || len(links) != 0 {
		t.Fatalf("Look = %v, %v, %v", present, links, err)
	}
	// The core runs with a umask that takes every right from group and others.
	defer syscall.Umask(syscall.Umask(0o077))
	c := services.Commit{Managed: paths, Stale: []string{"old.conf"}, Data: []string{"synapse", "media"},
		Generated: []services.File{{Path: "stack/.autopanel/web.env", Mode: 0o400, Body: []byte("TOKEN=secret\n")}}}
	if err := commit(h.staging("chat"), home, os.Getuid(), os.Getgid(), c); err != nil {
		t.Fatal(err)
	}
	stack := filepath.Join(home, "stack")
	for file, want := range map[string]string{
		"compose.yaml": "services: {}\n", ".env": "TOKEN=secret\n", "element-config.json": "{}\n", "conf/sub/b.conf": "b\n",
		"synapse/homeserver.db": "the history", ".autopanel/web.env": "TOKEN=secret\n",
	} {
		if got := read(t, filepath.Join(stack, file)); got != want {
			t.Errorf("%s = %q; want %q", file, got, want)
		}
	}
	for _, gone := range []string{"old.conf", ".autopanel/gone.env", "not-mounted.txt"} {
		if _, err := os.Lstat(filepath.Join(stack, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is in the stack's folder: %v", gone, err)
		}
	}
	if st, err := os.Stat(filepath.Join(stack, "media")); err != nil || !st.IsDir() {
		t.Errorf("a data path that was not there was not made: %v", err)
	}
	// A container's own user reads a mounted folder by its mode, whatever the
	// core's umask was when it made the folder; the stack's folder itself is
	// its user's alone.
	for dir, want := range map[string]os.FileMode{"conf": 0o755, "conf/sub": 0o755, "media": 0o755, "": 0o700} {
		if st, err := os.Stat(filepath.Join(stack, dir)); err != nil || st.Mode().Perm() != want {
			t.Errorf("the folder %q is %v, %v; want %v", dir, st.Mode().Perm(), err, want)
		}
	}
	if st, _ := os.Stat(filepath.Join(stack, ".env")); st.Mode().Perm() != 0o400 {
		t.Errorf(".env is %v in the stack's folder", st.Mode().Perm())
	}
	if _, err := os.Lstat(h.staging("chat")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the staged copy, with its .env, was left after the commit")
	}

	// A second commit replaces a managed file that cannot be written, and
	// still leaves the data as it is.
	tree(t, defs, map[string]string{"chat/element-config.json": "{\"v\": 2}\n"})
	if _, _, err := h.Stage(ctx, "chat"); err != nil {
		t.Fatal(err)
	}
	files, _, _, err = h.StagePaths(ctx, "chat", []string{"element-config.json"})
	if err != nil {
		t.Fatal(err)
	}
	if next := services.NewManifest(files); next.SHA256 == m.SHA256 {
		t.Fatal("a changed file left the manifest's hash as it was")
	} else if err := commit(h.staging("chat"), home, os.Getuid(), os.Getgid(), services.Commit{Managed: []string{"compose.yaml", ".env", "element-config.json"}, Data: []string{"synapse"}}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(stack, "element-config.json")); got != "{\"v\": 2}\n" {
		t.Errorf("the replaced file = %q", got)
	}
	if got := read(t, filepath.Join(stack, "synapse/homeserver.db")); got != "the history" {
		t.Errorf("the data after a second commit = %q", got)
	}
	if !h.Changed(ctx, "chat", m, time.Now().Add(time.Hour)) {
		t.Error("Changed does not see a file whose size differs from the manifest's")
	}
}

// TestALinkInADefinitionIsNotFollowed: a link is named, and nothing it points
// at is staged. One planted in the stack's own folder is not written through.
func TestALinkInADefinitionIsNotFollowed(t *testing.T) {
	ctx := context.Background()
	root, defs, outside := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), t.TempDir()
	h := New(root, defs)
	tree(t, outside, map[string]string{"shadow": "root:x\n", "dir/inner": "x\n"})
	tree(t, defs, map[string]string{"s/compose.yaml": "services: {}\n", "s/conf/ok.conf": "ok\n"})
	for link, target := range map[string]string{"s/passwd": filepath.Join(outside, "shadow"), "s/conf/evil": filepath.Join(outside, "shadow"), "s/linkdir": filepath.Join(outside, "dir")} {
		if err := os.Symlink(target, filepath.Join(defs, link)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := h.Stage(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	files, missing, links, err := h.StagePaths(ctx, "s", []string{"passwd", "conf", "linkdir/inner"})
	if err != nil || len(missing) != 0 {
		t.Fatalf("StagePaths = missing %v, %v", missing, err)
	}
	sort.Strings(links)
	if want := []string{"conf/evil", "linkdir/inner", "passwd"}; !reflect.DeepEqual(links, want) {
		t.Errorf("the links = %v; want %v", links, want)
	}
	for _, f := range files {
		if f.Path != "compose.yaml" && f.Path != "conf/ok.conf" {
			t.Errorf("%s was staged", f.Path)
		}
	}

	home := h.home("s")
	tree(t, home, map[string]string{"stack/keep": "x"})
	if err := os.Symlink(outside, filepath.Join(home, "stack/conf")); err != nil {
		t.Fatal(err)
	}
	if _, links, err := h.Look(ctx, "s", []string{"conf/ok.conf", "keep"}); err != nil || !reflect.DeepEqual(links, []string{"conf/ok.conf"}) {
		t.Errorf("Look through a planted link = %v, %v", links, err)
	}
	if _, _, err := h.Stage(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.StagePaths(ctx, "s", []string{"conf"}); err != nil {
		t.Fatal(err)
	}
	if err := commit(h.staging("s"), home, os.Getuid(), os.Getgid(), services.Commit{Managed: []string{"compose.yaml", "conf/ok.conf"}}); err == nil {
		t.Error("a commit through a link out of the stack's folder succeeded")
	}
	if _, err := os.Lstat(filepath.Join(outside, "ok.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the commit wrote outside the stack's folder")
	}
}

func TestADefinitionIsBounded(t *testing.T) {
	ctx := context.Background()
	root, defs := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks")
	h := New(root, defs)
	files := map[string]string{"big/compose.yaml": "services: {}\n"}
	for i := 0; i < maxFiles+1; i++ {
		files["big/conf/"+strconv.Itoa(i)] = "x"
	}
	tree(t, defs, files)
	if _, _, err := h.Stage(ctx, "big"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.StagePaths(ctx, "big", []string{"conf"}); !errors.Is(err, services.ErrTooLarge) {
		t.Errorf("a definition of %d files = %v; want ErrTooLarge", maxFiles+1, err)
	}
	tree(t, defs, map[string]string{"huge/compose.yaml": strings.Repeat("#", maxText+1)})
	if _, _, err := h.Stage(ctx, "huge"); !errors.Is(err, services.ErrTooLarge) {
		t.Errorf("a compose file over the bound = %v; want ErrTooLarge", err)
	}
}

// TestADraftStagesAsItsWrittenDefinition: a definition reviewed from memory
// (StageDraft) is staged byte for byte, and by mode, as the same definition
// written to the stacks' directory, so the review's sha256 is the one an add
// of the written stack is given; and a draft needs no definition folder.
func TestADraftStagesAsItsWrittenDefinition(t *testing.T) {
	ctx := context.Background()
	root, defs := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks")
	h := New(root, defs)
	const compose = "services:\n  app:\n    image: docker.io/library/nginx:1.27\n"
	if err := h.StageDraft(ctx, "drafted", []byte(compose)); err != nil {
		t.Fatal(err)
	}
	draft, missing, links, err := h.StagePaths(ctx, "drafted", nil)
	if err != nil || len(missing) != 0 || len(links) != 0 || len(draft) != 1 {
		t.Fatalf("a draft's staged files = %+v, %v, %v, %v", draft, missing, links, err)
	}
	if _, err := os.Stat(filepath.Join(defs, "drafted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a draft wrote into the stacks' directory: %v", err)
	}

	tree(t, defs, map[string]string{"drafted/compose.yaml": compose})
	if err := os.Chmod(filepath.Join(defs, "drafted/compose.yaml"), 0o600); err != nil { // as the mail host writes it
		t.Fatal(err)
	}
	if _, _, err := h.Stage(ctx, "drafted"); err != nil {
		t.Fatal(err)
	}
	written, _, _, err := h.StagePaths(ctx, "drafted", nil)
	if err != nil {
		t.Fatal(err)
	}
	if services.NewManifest(draft).SHA256 != services.NewManifest(written).SHA256 {
		t.Fatalf("the draft's manifest %+v differs from the written one's %+v", draft, written)
	}
}

// TestANamespaceIsOneWhoseProcessLives: a user's Podman has its namespace
// only while the process its runtime directory names is alive and is that
// user's. After a boot there is no file; after the process died the file is
// left behind; and a number may since be another user's process. In each of
// those the namespace is made again, never joined.
func TestANamespaceIsOneWhoseProcessLives(t *testing.T) {
	me := os.Getuid()
	proc := t.TempDir()
	if err := os.Mkdir(filepath.Join(proc, "4242"), 0o755); err != nil { // a live process, this user's
		t.Fatal(err)
	}
	runtime := func(pidFile *string) string {
		dir := t.TempDir()
		if pidFile != nil {
			tmp := filepath.Join(dir, "libpod", "tmp")
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tmp, "pause.pid"), []byte(*pidFile), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	text := func(s string) *string { return &s }
	for _, c := range []struct {
		name string
		file *string
		uid  int
		want bool
	}{
		{"no file, as after a boot", nil, me, false},
		{"its process lives", text("4242"), me, true},
		{"its process lives, the number followed by a newline", text("4242\n"), me, true},
		{"its process is gone", text("4243"), me, false},
		{"the number is another user's process now", text("4242"), me + 1, false},
		{"an empty file", text(""), me, false},
		{"no number", text("pause"), me, false},
		{"a number no process has", text("0"), me, false},
		{"a negative number", text("-4242"), me, false},
	} {
		if got := namespaceUp(runtime(c.file), proc, c.uid); got != c.want {
			t.Errorf("%s: namespaceUp = %v, want %v", c.name, got, c.want)
		}
	}

	// A user with no runtime directory at all (it never had a session) has none.
	if namespaceUp(filepath.Join(t.TempDir(), "no-such-user"), proc, me) {
		t.Error("no runtime directory: namespaceUp = true")
	}

	// A host asks nothing of a user whose namespace is there, and has it made
	// when it is not: of a stack that has no user, that fails before anything
	// is run.
	run := t.TempDir()
	tmp := filepath.Join(run, strconv.Itoa(me), "libpod", "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "pause.pid"), []byte("4242"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &Host{root: t.TempDir(), runtime: run, proc: proc}
	if err := h.namespace(context.Background(), "no-such-stack-of-this-test", me); err != nil {
		t.Fatalf("a user whose namespace is there: %v", err)
	}
	if err := os.Remove(filepath.Join(tmp, "pause.pid")); err != nil {
		t.Fatal(err)
	}
	if err := h.namespace(context.Background(), "no-such-stack-of-this-test", me); err == nil || !strings.Contains(err.Error(), "has no user") {
		t.Fatalf("a namespace to make for a stack with no user: %v", err)
	}
}

// TestTheNamespacesFileIsReadAsAStrangers: the file that names the process is
// in a directory its user may write, and the host reads it as root. Whatever
// that user puts in its place, the host reads a small regular file or
// nothing, and is never kept waiting: a link (to a device, to another file
// with the right number), a FIFO with or without a writer, a directory, a
// file longer than a number, and a link in place of either directory above
// it are each no namespace, and a long file is not read to its end.
//
// No case links to /dev/zero itself: a link is refused whatever it names, and
// a test that fails by reading a device without end would take its machine
// down with it.
func TestTheNamespacesFileIsReadAsAStrangers(t *testing.T) {
	me := os.Getuid()
	proc := t.TempDir()
	if err := os.Mkdir(filepath.Join(proc, "4242"), 0o755); err != nil { // a live process, this user's
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// good is a runtime directory elsewhere whose file holds the number.
	good := t.TempDir()
	must(os.MkdirAll(filepath.Join(good, "libpod", "tmp"), 0o755))
	must(os.WriteFile(filepath.Join(good, "libpod", "tmp", "pause.pid"), []byte("4242\n"), 0o644))
	if !namespaceUp(good, proc, me) {
		t.Fatal("the plain file with the number is no namespace: every case below would pass for nothing")
	}

	for _, c := range []struct {
		name string
		make func(dir string) // makes libpod/tmp/pause.pid below dir, in its own way
	}{
		{"a link to a file with the number", func(dir string) {
			must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp"), 0o755))
			must(os.Symlink(filepath.Join(good, "libpod", "tmp", "pause.pid"), filepath.Join(dir, "libpod", "tmp", "pause.pid")))
		}},
		{"a FIFO nobody writes to", func(dir string) {
			must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp"), 0o755))
			must(syscall.Mkfifo(filepath.Join(dir, "libpod", "tmp", "pause.pid"), 0o644))
		}},
		{"a FIFO whose writer wrote the number and keeps it open", func(dir string) {
			must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp"), 0o755))
			fifo := filepath.Join(dir, "libpod", "tmp", "pause.pid")
			must(syscall.Mkfifo(fifo, 0o644))
			w, err := os.OpenFile(fifo, os.O_RDWR, 0)
			must(err)
			t.Cleanup(func() { w.Close() })
			_, err = w.WriteString("4242\n")
			must(err)
		}},
		{"a directory", func(dir string) {
			must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp", "pause.pid"), 0o755))
		}},
		{"the number, then more than a number's length of blanks", func(dir string) {
			must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp"), 0o755))
			must(os.WriteFile(filepath.Join(dir, "libpod", "tmp", "pause.pid"), []byte("4242"+strings.Repeat("\n", pidFileMax)), 0o644))
		}},
		{"a link in place of the last directory", func(dir string) {
			must(os.Mkdir(filepath.Join(dir, "libpod"), 0o755))
			must(os.Symlink(filepath.Join(good, "libpod", "tmp"), filepath.Join(dir, "libpod", "tmp")))
		}},
		{"a link in place of the first directory", func(dir string) {
			must(os.Symlink(filepath.Join(good, "libpod"), filepath.Join(dir, "libpod")))
		}},
	} {
		dir := t.TempDir()
		c.make(dir)
		answered := make(chan bool, 1)
		go func() { answered <- namespaceUp(dir, proc, me) }()
		select {
		case got := <-answered:
			if got {
				t.Errorf("%s: namespaceUp = true", c.name)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the host is still waiting on the file after 10 seconds", c.name)
		}
	}

	// A long file costs the host what a short one does: it is refused at the
	// first bytes past a number's length, and the rest is never read.
	long := t.TempDir()
	must(os.MkdirAll(filepath.Join(long, "libpod", "tmp"), 0o755))
	must(os.WriteFile(filepath.Join(long, "libpod", "tmp", "pause.pid"), []byte("4242\n"), 0o644))
	must(os.Truncate(filepath.Join(long, "libpod", "tmp", "pause.pid"), 64<<20))
	var before, after goruntime.MemStats
	goruntime.ReadMemStats(&before)
	up := namespaceUp(long, proc, me)
	goruntime.ReadMemStats(&after)
	if took := after.TotalAlloc - before.TotalAlloc; up || took > 1<<20 {
		t.Errorf("a file of 64 MiB that starts with the number: namespaceUp = %v, and reading it took %d bytes of memory", up, took)
	}

	// A file of exactly the most a number may take is still read.
	dir := t.TempDir()
	must(os.MkdirAll(filepath.Join(dir, "libpod", "tmp"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "libpod", "tmp", "pause.pid"), []byte("4242"+strings.Repeat("\n", pidFileMax-4)), 0o644))
	if !namespaceUp(dir, proc, me) {
		t.Errorf("a file of %d bytes with the number: namespaceUp = false", pidFileMax)
	}
}

// TestATransientUnitsErrorIsItsCommands: what systemd-run prints around a
// command's own words is left out, and an end for memory is said as one,
// however much the command wrote before it.
func TestATransientUnitsErrorIsItsCommands(t *testing.T) {
	story := "Running as unit: run-u393.service; invocation ID: 42a994c7\n"
	end := "Main processes terminated with: code=killed/status=KILL\nService runtime: 3.964s\nCPU time consumed: 3.576s\nMemory peak: 40.4M\nMemory swap peak: 0B"
	exit := exec.Command("/bin/sh", "-c", "exit 125").Run()
	fails := func(said string) error { return &hostcmd.Failure{Tool: "/usr/sbin/runuser", Err: exit, Said: said} }
	for name, first := range map[string]string{"silent": "", "after many words": strings.Repeat("Copying blob sha256:0123456789\n", 40)} {
		killed := transientError(fails(story+first+"Finished with result: oom-kill\n"+end), []string{"MemoryMax=256M", "MemorySwapMax=0"})
		if !errors.Is(killed, ErrMemory) || !strings.Contains(killed.Error(), "256M") || strings.Contains(killed.Error(), "run-u393") {
			t.Errorf("%s, ended for memory: %v", name, killed)
		}
	}
	failed := transientError(fails(story+"Error: initializing source: manifest unknown\nFinished with result: exit-code\n"+end), nil)
	if code, ok := hostcmd.ExitCode(failed); !ok || code != 125 || errors.Is(failed, ErrMemory) || failed.Error() != "/usr/sbin/runuser: exit status 125: Error: initializing source: manifest unknown" {
		t.Errorf("a command's own error: %q, exit %d %v", failed, code, ok)
	}
	long := transientError(fails(story+"Trying to pull\n"+strings.Repeat("Copying blob\n", 60)+"Error: no space left on device\nFinished with result: exit-code\n"+end), nil)
	if s := long.Error(); !strings.Contains(s, "Trying to pull") || !strings.HasSuffix(s, "Error: no space left on device") || len(s) > 400 {
		t.Errorf("a long error lost its cause: %q", s)
	}
	if err := transientError(fails(""), nil); err.Error() != "/usr/sbin/runuser: exit status 125" {
		t.Errorf("one with no words: %q", err)
	}
	if other := errors.New("no such tool"); transientError(other, nil) != other || transientError(nil, nil) != nil {
		t.Error("an error that is no command's is changed")
	}
}

func TestParseSeen(t *testing.T) {
	images := map[string]string{"shop-web": "example.com/web@sha256:b", "shop-db": "example.com/db@sha256:a", "shop-gone": "example.com/x@sha256:c"}
	ids := map[string]string{"example.com/web@sha256:b": "id-b", "example.com/db@sha256:a": "id-a", "example.com/x@sha256:c": "id-c"}
	got := parseSeen("shop-web\tid-b\tCMD-SHELL curl -f http://127.0.0.1/ \tstarting\nshop-db\tid-old\tNONE \t\nstranger\tid-a\t\t\nError: no such container\n", images, ids)
	want := map[string]services.Seen{"shop-web": {Asked: true, Check: true, Health: "starting"}, "shop-db": {}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseSeen = %+v; want %+v", got, want)
	}
}

func TestKeptName(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	got, ok := keptName("localhost:5055/app@sha256:" + hex)
	if want := "localhost:5055/app:autopanel-kept-" + hex[:32]; !ok || got != want || !isKept(got) {
		t.Errorf("keptName = %q, %v; want %q", got, ok, want)
	}
	for _, ref := range []string{"", "app:1", "@sha256:" + hex, "app@sha256:ab"} {
		if got, ok := keptName(ref); ok {
			t.Errorf("keptName(%q) = %q", ref, got)
		}
	}
	for _, ref := range []string{"localhost:5055/app:live", "<none>:<none>", "autopanel-kept-x/app:1"} {
		if isKept(ref) {
			t.Errorf("%q is taken for a name of ours", ref)
		}
	}
}

func TestAUnitWithAStartQueued(t *testing.T) {
	got := parseShow("Id=a.service\nActiveState=failed\nInvocationID=0f\nJob=812\n\nId=b.service\nActiveState=active\nInvocationID=1f\nJob=\n\nId=c.service\nJob=0\n")
	if a := got["a.service"]; !a.Queued || a.Invocation != "0f" || got["b.service"].Queued || got["c.service"].Queued {
		t.Errorf("parseShow = %+v", got)
	}
}

// TestInstalledTakesPlainFilesOnly: the home is the stack user's, and a FIFO or
// a link in a unit's place is neither read nor waited for.
func TestInstalledTakesPlainFilesOnly(t *testing.T) {
	h := &Host{root: t.TempDir()}
	dir := filepath.Join(h.home("shop"), "units")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, put := range map[string]func(string) error{
		"plain": func(p string) error { return os.WriteFile(p, []byte("[Unit]\n"), 0o600) },
		"fifo":  func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"link":  func(p string) error { return os.Symlink("/etc/hostname", p) },
		"large": func(p string) error { return os.WriteFile(p, make([]byte, unitMax+1), 0o600) },
	} {
		if err := put(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.Installed(context.Background(), "shop", []string{"units/plain", "units/fifo", "units/link", "units/large", "units/none"})
	if err != nil || !reflect.DeepEqual(got, map[string]string{"units/plain": "[Unit]\n"}) {
		t.Errorf("Installed = %v, %v; want the plain file alone", got, err)
	}
}

func TestAuthJSON(t *testing.T) {
	b, err := authJSON("localhost:5000", services.Credential{User: "bob", Secret: `s"3:c`})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Auths map[string]struct{ Auth string }
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(got.Auths["localhost:5000"].Auth)
	if err != nil || string(raw) != `bob:s"3:c` || len(got.Auths) != 1 {
		t.Errorf("the file = %q, %v", raw, err)
	}
}

func TestDropAuthFiles(t *testing.T) {
	dir := t.TempDir()
	for n, age := range map[string]time.Duration{authPrefix + "left.json": pullTime + time.Minute, authPrefix + "used.json": time.Minute, "other.json": 24 * time.Hour} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, time.Time{}, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	dropAuthFiles(dir)
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 2 || left[0].Name() != authPrefix+"used.json" || left[1].Name() != "other.json" {
		t.Errorf("left = %v, %v; want the one in use and the other file", left, err)
	}
}

// TestTheCredentialsFileIsTheStacksAlone: nobody else reads it, each pull has
// one of its own, one that was left is taken away, and a directory that is not
// there is an error.
func TestTheCredentialsFileIsTheStacksAlone(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, authPrefix+"left.json")
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-pullTime - time.Minute)
	if err := os.Chtimes(left, old, old); err != nil {
		t.Fatal(err)
	}
	c := services.Credential{User: "bob", Secret: "s3cret"}
	one, err := writeAuthFile(dir, os.Getuid(), os.Getgid(), "ghcr.io", c)
	if err != nil {
		t.Fatal(err)
	}
	two, err := writeAuthFile(dir, os.Getuid(), os.Getgid(), "ghcr.io", c)
	if err != nil {
		t.Fatal(err)
	}
	if one == two {
		t.Errorf("two pulls share %s", one)
	}
	for _, f := range []string{one, two} {
		fi, err := os.Lstat(f)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != 0o600 || filepath.Dir(f) != dir {
			t.Errorf("%s has mode %v; want a plain file in %s that its owner alone reads", f, fi.Mode(), dir)
		}
		want, err := authJSON("ghcr.io", c)
		if err != nil {
			t.Fatal(err)
		}
		if got := read(t, f); got != string(want) {
			t.Errorf("%s does not hold the registry's credential", f)
		}
	}
	if _, err := os.Lstat(left); !os.IsNotExist(err) {
		t.Errorf("the file that was left: %v; want it gone", err)
	}
	if f, err := writeAuthFile(filepath.Join(dir, "none"), os.Getuid(), os.Getgid(), "ghcr.io", c); err == nil || f != "" {
		t.Errorf("with no directory = %q, %v; want an error and no file", f, err)
	}
}

// TestACredentialForNoStackIsNotWritten: a stack with no user of its own gets
// no file, and nothing is pulled.
func TestACredentialForNoStackIsNotWritten(t *testing.T) {
	err := (&Host{}).pull(context.Background(), "no-such-stack-here", "ghcr.io/a/b:1", &services.Credential{User: "bob", Secret: "s3cret"})
	if err == nil || !strings.Contains(err.Error(), "the credential of ghcr.io/a/b:1") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("err = %v; want which credential, and not its secret", err)
	}
}
