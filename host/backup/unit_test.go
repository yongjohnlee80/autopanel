package backup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

const secretKey = "the-repository's-key"

// fake is a host whose systemd-run answers by restic's command.
type fake struct {
	r     *Repository
	calls []string // "<tool> <restic's words>"
	props []string // the last unit's command line
	files map[string]string
	on    func(words string) ([]byte, error)
}

func newFake(t *testing.T, place Place) *fake {
	t.Helper()
	dir := t.TempDir()
	roots := filepath.Join(dir, "roots.pem")
	if err := os.WriteFile(roots, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "shop")
	if err := os.MkdirAll(filepath.Join(home, "stack"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fake{on: func(string) ([]byte, error) { return []byte("[]"), nil }}
	f.r = &Repository{
		Restic: &Restic{Place: place, Runtime: filepath.Join(dir, "run"), Cache: filepath.Join(dir, "cache"), roots: roots,
			Secrets: func(context.Context) ([]byte, Remote, error) {
				return []byte(secretKey), Remote{KeyID: "AKID", Secret: "s3cr3t"}, nil
			}},
		Stack: func(context.Context, string, string) (Stack, error) {
			return Stack{Home: home, Folders: []string{"stack"}}, nil
		},
		Now: func() time.Time { return time.Unix(1000, 0) },
	}
	f.r.own = func(string) error { return nil }
	f.r.run = func(_ context.Context, tool hostcmd.Tool, args ...string) ([]byte, error) {
		words := strings.Join(args, " ")
		if tool == hostcmd.SystemdRun {
			i := slices.Index(args, "--json")
			f.props, words = args[:i], strings.Join(args[i+1:], " ")
			f.files = map[string]string{}
			for _, n := range []string{"key", "remote"} {
				if b, err := os.ReadFile(filepath.Join(f.r.Runtime, "secrets", n)); err == nil {
					f.files[n] = string(b)
				}
			}
		}
		f.calls = append(f.calls, filepath.Base(tool.Path())+" "+words)
		return f.on(words)
	}
	return f
}

// exit is a run that ended with code and said words.
func exit(t *testing.T, code string, words string) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", "exit "+code).Run()
	return &hostcmd.Failure{Tool: "/usr/bin/systemd-run", Err: err, Said: words}
}

const done = `{"message_type":"summary","snapshot_id":"abc","total_files_processed":3,"total_bytes_processed":9}` + "\n"

// TestTheUnitSeesWhatItCopies and nothing else of the host: its root is empty,
// the secrets are files of its own, and no command line has them.
func TestTheUnitSeesWhatItCopies(t *testing.T) {
	ctx := context.Background()
	for _, place := range []Place{{Folder: "/mnt/disk/backups"}, {Endpoint: "https://s3.example.com", Bucket: "copies", Prefix: "host-a", Region: "eu-1"}} {
		f := newFake(t, place)
		f.on = func(string) ([]byte, error) { return []byte(done), nil }
		c, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r1"})
		if err != nil || c != (backup.Copy{Snapshot: "abc", At: 1000, Bytes: 9, Files: 3}) {
			t.Fatalf("%+v, %v", c, err)
		}
		home := filepath.Dir(f.r.Runtime) + "/shop"
		if want := "systemd-run backup --host shop --group-by host --tag kept,night,run=r1 -- " + home + "/stack"; !slices.Equal(f.calls, []string{want}) {
			t.Errorf("it ran %q", f.calls)
		}
		var bound []string
		for _, p := range f.props {
			if b, ok := strings.CutPrefix(p, "--property=Bind"); ok {
				bound = append(bound, b)
			}
		}
		want := []string{"ReadOnlyPaths=" + Program, "ReadOnlyPaths=" + home, "Paths=" + f.r.Cache}
		if place.Folder != "" {
			want = append(want, "Paths=/mnt/disk/backups")
		} else {
			want = append([]string{"ReadOnlyPaths=" + f.r.roots + ":/etc/ssl/certs/ca-certificates.crt", "ReadOnlyPaths=/etc/resolv.conf", "ReadOnlyPaths=-/etc/hosts"}, want...)
		}
		if !slices.Equal(bound, want) {
			t.Errorf("%s: bound %q\nwant %q", place, bound, want)
		}
		has := func(p string) bool { return slices.Contains(f.props, p) }
		if !has("--property=TemporaryFileSystem=/:ro") || !has("--property=CapabilityBoundingSet=CAP_DAC_READ_SEARCH") || !has("--property=MemoryMax=256M") || !has("--unit="+Unit) ||
			!has("--setenv=RESTIC_REPOSITORY="+place.String()) || has("--property=PrivateNetwork=yes") != (place.Folder != "") {
			t.Errorf("%s: %q", place, f.props)
		}
		line := strings.Join(f.props, " ")
		if strings.Contains(line, secretKey) || strings.Contains(line, "s3cr3t") || strings.Contains(line, "AKID") {
			t.Error("a secret is on the command line")
		}
		if f.files["key"] != secretKey || (f.files["remote"] != "") != (place.Folder == "") {
			t.Errorf("%s: the secrets it loads: %q", place, f.files)
		}
		if _, err := os.Stat(filepath.Join(f.r.Runtime, "secrets")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the secrets are left: %v", err)
		}
	}
}

// TestALiveCopyIsMarkedAndGoes: it may miss a file, a kept one may not.
func TestALiveCopyIsMarkedAndGoes(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.on = func(words string) ([]byte, error) {
		switch {
		case strings.HasPrefix(words, "backup"):
			return []byte(done), exit(t, "3", `{"message_type":"error","error":{"message":"open x: permission denied"}}`+"\nFinished with result: exit-code")
		case strings.HasPrefix(words, "snapshots"):
			return []byte(`[{"id":"a1"},{"id":"b2"}]`), nil
		}
		return nil, nil
	}
	if err := f.r.Live(ctx, "shop", "r1"); err != nil || !strings.Contains(f.calls[0], "--tag live,run=r1") {
		t.Errorf("a live copy: %q, %v", f.calls, err)
	}
	f.calls = nil
	if _, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r1"}); !errors.Is(err, errUnread) || !strings.Contains(err.Error(), "permission denied") || f.calls[1] != "systemd-run forget -- abc" {
		t.Errorf("a kept copy that lacks a file: %q, %v", f.calls, err)
	}
	f.calls = nil
	if err := f.r.Ready(ctx); err != nil || !slices.Equal(f.calls, []string{"systemctl stop -- " + Unit, "systemd-run unlock", "systemd-run snapshots --tag live", "systemd-run forget -- a1 b2"}) {
		t.Errorf("made ready: %q, %v", f.calls, err)
	}
	f.calls = nil
	if err := f.r.DropLive(ctx, "shop"); err != nil || !slices.Equal(f.calls, []string{"systemd-run snapshots --tag live --host shop", "systemd-run forget -- a1 b2"}) {
		t.Errorf("dropped: %q, %v", f.calls, err)
	}
}

// TestALinkInTheWayIsNoCopy: the stack's user can put one there at any time.
func TestALinkInTheWayIsNoCopy(t *testing.T) {
	home := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(home, "stack"), 0o700), os.MkdirAll(filepath.Join(home, "v/one/_data"), 0o700),
		os.Symlink("/etc", filepath.Join(home, "etc")), os.Symlink("v", filepath.Join(home, "w")), os.WriteFile(filepath.Join(home, "file"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := plain(home, []string{"stack", "v/one/_data"}); err != nil {
		t.Errorf("plain folders: %v", err)
	}
	for _, f := range []string{"etc", "w/one/_data", "file", "file/x"} {
		if err := plain(home, []string{"stack", f}); !errors.Is(err, ErrLink) {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, f := range []string{"none", "v/none/_data", "..", "../x", "/etc", "stack/", "."} {
		if err := plain(home, []string{f}); err == nil {
			t.Errorf("%q is taken for a folder", f)
		}
	}
	if err := plain(home+"/w", nil); err == nil {
		t.Error("a home that is a link is taken")
	}
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.r.Stack = func(context.Context, string, string) (Stack, error) {
		return Stack{Home: home, Folders: []string{"etc"}}, nil
	}
	if _, err := f.r.Keep(context.Background(), "shop", backup.Run{ID: "r"}); !errors.Is(err, ErrLink) || len(f.calls) != 0 {
		t.Errorf("%v, after %q", err, f.calls)
	}
}

// TestWhatResticSaysIsSaid: its exit codes, its words without systemd's, and
// that it was ended for memory.
func TestWhatResticSaysIsSaid(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	for want, err := range map[error]error{
		ErrNoRepository: exit(t, "10", `{"message_type":"exit_error","code":10,"message":"Fatal: repository does not exist"}`),
		ErrLocked:       exit(t, "11", ""),
		ErrKey:          exit(t, "12", "Running as unit: x"),
		ErrMemory:       exit(t, "1", "Running as unit: x\nFinished with result: oom-kill"),
	} {
		f.on = func(string) ([]byte, error) { return nil, err }
		if _, got := f.r.do(ctx, job{args: []string{"check"}, most: time.Minute}); !errors.Is(got, want) || strings.Contains(got.Error(), "Running as") {
			t.Errorf("%v, want %v", got, want)
		}
	}
	f.on = func(string) ([]byte, error) {
		return nil, exit(t, "1", "Running as unit: x\n"+`{"message_type":"exit_error","message":"Fatal: no space"}`+"\nMemory peak: 1M")
	}
	if err := f.r.DropLive(ctx, "shop"); err == nil || !strings.HasSuffix(err.Error(), ": Fatal: no space") {
		t.Errorf("another failure: %v", err)
	}
	f.on = func(string) ([]byte, error) { return []byte("none of it"), nil }
	if err := f.r.DropLive(ctx, "shop"); err == nil {
		t.Error("a list that is none is read")
	}
	if _, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r"}); err == nil {
		t.Error("a copy with no name is taken")
	}

	// Made once; one that is there is this host's or another's; and a place that
	// cannot be used is told by what the making said.
	there, other := exit(t, "1", "config already exists"), exit(t, "12", "")
	for _, c := range []struct {
		init, look error
		made       bool
		want       string
	}{{nil, nil, true, ""}, {there, nil, false, ""}, {there, other, false, ErrKey.Error()}, {exit(t, "1", "no such host"), exit(t, "1", "timeout"), false, "no such host"}} {
		f.on = func(w string) ([]byte, error) {
			if w == "init" {
				return nil, c.init
			}
			return nil, c.look
		}
		made, err := f.r.Make(ctx)
		if made != c.made || (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("init %v, look %v: %v, %v", c.init, c.look, made, err)
		}
	}
}

// TestACopyThatIsGivenUpIsEnded: by ending its unit, for systemd-run does not
// return before restic has closed what it was given; and a unit that had not
// begun at the first stop is ended by another.
func TestACopyThatIsGivenUpIsEnded(t *testing.T) {
	f := newFake(t, Place{Folder: "/mnt/b"})
	ctx, cancel := context.WithCancel(context.Background())
	unit, stops := make(chan struct{}), 0
	f.r.run = func(own context.Context, tool hostcmd.Tool, args ...string) ([]byte, error) {
		if tool == hostcmd.Systemctl {
			if stops++; stops == 2 {
				close(unit)
			}
			return nil, nil
		}
		cancel()
		<-unit // it is there until its unit ends
		if own.Err() != nil {
			t.Error("systemd-run is ended, and its unit is not")
		}
		return []byte(done), nil
	}
	if _, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r"}); !errors.Is(err, context.Canceled) || stops != 2 {
		t.Errorf("%v after %d stops", err, stops)
	}
	for code, ok := range map[string]bool{"5": true, "1": false} {
		f.r.run = func(context.Context, hostcmd.Tool, ...string) ([]byte, error) { return nil, exit(t, code, "") }
		if err := f.r.stop(context.Background()); (err == nil) != ok {
			t.Errorf("systemctl's %s: %v", code, err)
		}
	}
}

// TestNothingRunsOnWhatCannotBeGiven: a place, a path or a credential that a
// unit would read otherwise than it is meant.
func TestNothingRunsOnWhatCannotBeGiven(t *testing.T) {
	ctx := context.Background()
	for _, p := range []Place{{}, {Folder: "backups"}, {Folder: "/a b"}, {Folder: "/a:b"}, {Folder: "/a/../b"}, {Folder: "/a%n"}, {Folder: "/a", Bucket: "b"},
		{Endpoint: "http://s3.example.com", Bucket: "copies"}, {Endpoint: "https://u:p@s3.example.com", Bucket: "copies"}, {Endpoint: "https://s3.example.com/x", Bucket: "copies"},
		{Endpoint: "https://s3.example.com", Bucket: "a/b"}, {Endpoint: "https://s3.example.com", Bucket: "copies", Prefix: "../x"}, {Endpoint: "https://s3.example.com", Bucket: "copies", Prefix: "x/./y"},
		{Endpoint: "https://s3.example.com", Bucket: "copies", Region: "a b"}} {
		f := newFake(t, p)
		if err := f.r.DropLive(ctx, "shop"); !errors.Is(err, errPlace) || len(f.calls) != 0 {
			t.Errorf("%+v: %v", p, err)
		}
	}
	bucket := Place{Endpoint: "https://s3.example.com", Bucket: "copies"}
	for what, spoil := range map[string]func(*fake){
		"a key with a line's end": func(f *fake) {
			f.r.Secrets = func(context.Context) ([]byte, Remote, error) { return nil, Remote{KeyID: "a", Secret: "b\nc"}, nil }
		},
		"a locked vault": func(f *fake) {
			f.r.Secrets = func(context.Context) ([]byte, Remote, error) { return nil, Remote{}, errors.New("locked") }
		},
		"no certificates": func(f *fake) { f.r.roots = "/nowhere" },
		"a cache's path":  func(f *fake) { f.r.Cache += "/a b" },
		"a stack's answer": func(f *fake) {
			f.r.Stack = func(context.Context, string, string) (Stack, error) { return Stack{}, errors.New("gone") }
		},
		"nothing to copy": func(f *fake) {
			f.r.Stack = func(context.Context, string, string) (Stack, error) {
				return Stack{Home: filepath.Dir(f.r.Runtime)}, nil
			}
		},
	} {
		f := newFake(t, bucket)
		spoil(f)
		if _, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r"}); err == nil || len(f.calls) != 0 {
			t.Errorf("%s: %v, %q", what, err, f.calls)
		}
	}
}

// TestAutoPanelsOwnCopyIsAGeneration: its store's copy, the settings and the
// definitions named one by one, and a sheet that says which copy each stack has;
// nothing of it is left on the disk.
func TestAutoPanelsOwnCopyIsAGeneration(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	var sheet backup.HostSheet
	f.r.Self = Self{Dir: filepath.Join(t.TempDir(), "self"), Paths: []string{"/etc/autopanel/autopanel.env", "/etc/autopanel/stacks"},
		Store: func(_ context.Context, dir string) error {
			return os.WriteFile(filepath.Join(dir, "store.db"), []byte("rows"), 0o600)
		},
		Sheet: func(context.Context) (backup.HostSheet, error) {
			return backup.HostSheet{AutoPanel: "v1", Engine: "sqlite", Script: "000022_x.sql"}, nil
		}}
	f.on = func(words string) ([]byte, error) {
		if strings.HasPrefix(words, "snapshots") {
			return []byte(`[{"id":"b1","hostname":"b","time":"2027-01-01T00:00:00Z"},{"id":"b2","hostname":"b","time":"2027-01-02T00:00:00.5Z"},{"id":"a0","hostname":"a","time":"2027-01-01T00:00:00Z"}]`), nil
		}
		b, err := os.ReadFile(filepath.Join(f.r.Self.Dir, backup.HostSheetFile))
		if err == nil {
			err = json.Unmarshal(b, &sheet)
		}
		if _, serr := os.Stat(filepath.Join(f.r.Self.Dir, "store.db")); err != nil || serr != nil {
			t.Errorf("what is copied: %v, %v", err, serr)
		}
		return []byte(done), nil
	}
	for range 2 { // a folder that is left is made anew
		if err := f.r.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
	}
	parts := []backup.Part{{Stack: "a", Outcome: backup.Whole, Copy: backup.Copy{Snapshot: "a1", At: 5}}, {Stack: "b", Outcome: backup.Failed, Why: "no"}}
	if _, err := f.r.KeepHost(ctx, "r1", parts); err != nil {
		t.Fatal(err)
	}
	want := backup.HostSheet{Version: 1, Run: "r1", At: 1000, AutoPanel: "v1", Engine: "sqlite", Script: "000022_x.sql", Stacks: []backup.InSheet{
		{Stack: "a", Snapshot: "a1", At: 5}, {Stack: "b", Snapshot: "b2", At: 1798848000, Older: true, Why: "no"}}}
	if !reflect.DeepEqual(sheet, want) {
		t.Errorf("the sheet %+v\nwant %+v", sheet, want)
	}
	if got := f.calls[len(f.calls)-1]; !strings.HasPrefix(got, "systemd-run backup --host .host ") || !strings.HasSuffix(got, " -- "+f.r.Self.Dir+" /etc/autopanel/autopanel.env /etc/autopanel/stacks") {
		t.Errorf("it ran %q", got)
	}
	if strings.Contains(strings.Join(f.props, " "), "BindReadOnlyPaths=/etc/autopanel ") {
		t.Error("the unit sees the folder that has the keyfile")
	}
	if _, err := os.Stat(f.r.Self.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the store's copy is left: %v", err)
	}
	// No generation without the sheet, or without knowing the copies before.
	f.r.Self.Sheet = func(context.Context) (backup.HostSheet, error) { return backup.HostSheet{}, errors.New("no") }
	if _, err := f.r.KeepHost(ctx, "r1", nil); err == nil {
		t.Error("kept without a sheet")
	}
}

// TestTheRecoveryKeyIsReplaced: the new one is added, and the others go only
// when that is asked for.
func TestTheRecoveryKeyIsReplaced(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	list := `[{"id":"h1","hostName":"host","current":true},{"id":"old","hostName":"recovery"}]`
	adds := true
	f.on = func(words string) ([]byte, error) {
		switch {
		case strings.HasPrefix(words, "key list"):
			return []byte(list), nil
		case strings.HasPrefix(words, "key add"):
			if b, err := os.ReadFile(filepath.Join(f.r.Runtime, "secrets", "new")); err != nil || string(b) != "secret" || strings.Contains(words, "secret ") {
				t.Errorf("the new key's file: %q, %v; %q", b, err, words)
			}
			if adds {
				list = strings.TrimSuffix(list, "]") + `,{"id":"new","hostName":"recovery"}]`
			}
		}
		return nil, nil
	}
	if id, err := f.r.AddRecovery(ctx, []byte("secret")); err != nil || id != "new" || strings.Contains(strings.Join(f.calls, " "), "remove") {
		t.Errorf("%q, %v, %q", id, err, f.calls)
	}
	if err := f.r.OnlyRecovery(ctx, "new"); err != nil || f.calls[len(f.calls)-1] != "systemd-run key remove old" || strings.Count(strings.Join(f.calls, " "), "remove") != 1 {
		t.Errorf("%v, %q", err, f.calls)
	}
	f.calls = nil
	for _, id := range []string{"gone", "h1", ""} { // none may be left that opens it
		if err := f.r.OnlyRecovery(ctx, id); err == nil || strings.Contains(strings.Join(f.calls, " "), "remove") {
			t.Errorf("only %q: %v, %q", id, err, f.calls)
		}
	}
	adds = false
	if _, err := f.r.AddRecovery(ctx, []byte("secret")); err == nil {
		t.Error("one that is not there after it is taken for one")
	}
}

// TestTheRuleIsGivenToEachKind: nights and copies of one stack are counted by
// themselves; no copy goes that a sheet names which stays; and no rule lets
// everything go.
func TestTheRuleIsGivenToEachKind(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.r.Self.Dir = "/var/lib/autopanel/backup"
	gone := `[{"remove":[{"id":"h0","hostname":".host"}]},{"remove":[{"id":"s1","hostname":"shop"},{"id":"s2","hostname":"shop"}]},{"remove":null}]`
	f.on = func(w string) ([]byte, error) {
		switch {
		case strings.Contains(w, "--dry-run"):
			return []byte(gone), nil
		case strings.HasPrefix(w, "snapshots"):
			return []byte(`[{"id":"h1","hostname":".host"}]`), nil
		case strings.HasPrefix(w, "dump"):
			return []byte(`{"stacks":[{"stack":"shop","snapshot":"s2"}]}`), nil
		}
		return nil, nil
	}
	const rule = "forget --group-by host --keep-daily 7 --keep-weekly 4 --keep-monthly 6 --tag kept,"
	want := []string{"systemd-run " + rule + "alone", "systemd-run " + rule + "night --host .host", "systemd-run " + rule + "night --dry-run",
		"systemd-run snapshots --tag kept,night --host .host", "systemd-run dump -- h1 /var/lib/autopanel/backup/host.json", "systemd-run forget -- s1"}
	if err := f.r.LetGo(ctx, backup.Rule{Daily: 7, Weekly: 4, Monthly: 6}); err != nil || !slices.Equal(f.calls, want) {
		t.Errorf("%v\n%q\nwant\n%q", err, f.calls, want)
	}
	gone, f.calls = `[{"remove":[{"id":"s2","hostname":"shop"}]}]`, nil
	if err := f.r.LetGo(ctx, backup.Rule{Daily: 7}); err != nil || strings.Contains(strings.Join(f.calls, " "), "forget -- ") {
		t.Errorf("the one that is named goes: %v, %q", err, f.calls)
	}
	f.calls = nil
	if err := f.r.LetGo(ctx, backup.Rule{}); err == nil || len(f.calls) != 0 {
		t.Errorf("a rule that keeps none: %v, %q", err, f.calls)
	}
	f.on = func(string) ([]byte, error) { return []byte(done), nil }
	if _, err := f.r.Keep(ctx, "shop", backup.Run{ID: "r", Stack: "shop"}); err != nil || !strings.Contains(f.calls[0], "--tag kept,alone,run=r ") {
		t.Errorf("one stack alone: %v, %q", err, f.calls)
	}
}

// TestTheWeeklyLook reads a part, and opens the newest copy of the store.
func TestTheWeeklyLook(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.r.Self.Dir = filepath.Join(t.TempDir(), "self")
	looked, bad := "", error(nil)
	f.r.Self.Look = func(_ context.Context, dir string) error { looked = dir; return bad }
	list := `[{"id":"old","hostname":".host","time":"2027-01-01T00:00:00Z"},{"id":"new","hostname":".host","time":"2027-01-02T00:00:00Z"}]`
	f.on = func(w string) ([]byte, error) { return []byte(list), nil }
	if err := f.r.Check(ctx, 3, 12); err != nil || f.calls[0] != "systemd-run check --read-data-subset 3/12" || !strings.HasPrefix(f.calls[2], "systemd-run restore new --target ") || looked != filepath.Join(f.r.Self.Dir, "look", f.r.Self.Dir) {
		t.Errorf("%v, %q, looked in %s", err, f.calls, looked)
	}
	if !slices.Contains(f.props, "--property=BindPaths="+filepath.Join(f.r.Self.Dir, "look")) {
		t.Errorf("what it may write: %q", f.props)
	}
	bad = errors.New("no")
	if err := f.r.Check(ctx, 3, 12); !errors.Is(err, bad) {
		t.Errorf("a copy that does not open: %v", err)
	}
	list = "[]"
	if err := f.r.Check(ctx, 3, 12); err == nil {
		t.Error("no copy at all is well")
	}
	f.on = func(w string) ([]byte, error) { return nil, exit(t, "1", "damaged") }
	if err := f.r.Check(ctx, 3, 12); err == nil || len(f.calls) == 0 {
		t.Error("a damaged repository is well")
	}
	if err := f.r.Prune(ctx); err == nil {
		t.Error("a prune that failed is well")
	}
}

// TestTheCopiesAreListed with the newest first, and no live one.
func TestTheCopiesAreListed(t *testing.T) {
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.on = func(string) ([]byte, error) {
		return []byte(`[{"id":"a","hostname":"shop","time":"2027-01-01T00:00:00Z","tags":["kept","night","run=r"],"summary":{"total_files_processed":3,"total_bytes_processed":7}},{"id":"b","hostname":"shop","time":"2027-01-02T00:00:00Z","tags":["kept","alone","run=s"]}]`), nil
	}
	got, err := f.r.Copies(context.Background(), "shop")
	want := []backup.Kept{{Stack: "shop", Copy: backup.Copy{Snapshot: "b", At: 1798848000}}, {Stack: "shop", Night: true, Copy: backup.Copy{Snapshot: "a", At: 1798761600, Files: 3, Bytes: 7}}}
	if err != nil || !reflect.DeepEqual(got, want) || f.calls[0] != "systemd-run snapshots --tag kept --host shop" {
		t.Errorf("%+v, %v, %q", got, err, f.calls)
	}
	if _, err := f.r.Copies(context.Background(), ""); err != nil || f.calls[1] != "systemd-run snapshots --tag kept" {
		t.Errorf("all: %v, %q", err, f.calls)
	}
}
