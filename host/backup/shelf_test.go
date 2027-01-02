package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

func newShelf(t *testing.T) (*Shelf, backup.Restore, func(where, path string) string) {
	t.Helper()
	root := t.TempDir()
	s := &Shelf{Root: root}
	r := backup.Restore{ID: "abc1", Stack: "shop"}
	for p, text := range map[string]string{"shop/stack/db/x": "own", ".restore/abc1/home/stack/db/x": "copy", ".restore/abc1/home/stack/a/new": "copy", "mail/stack/db/x": "mail's"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o700), os.WriteFile(filepath.Join(root, p), []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return s, r, func(where, path string) string {
		dir, name, err := s.place(r, where, path)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(root, dir, name))
		if err != nil {
			b, _ = os.ReadFile(filepath.Join(root, dir, name, "x"))
		}
		return string(b)
	}
}

// TestEachMoveIsOneRename there and back, over nothing that is there.
func TestEachMoveIsOneRename(t *testing.T) {
	ctx := context.Background()
	s, r, at := newShelf(t)
	look := func(path string, want backup.Where) {
		t.Helper()
		if w, err := s.Look(ctx, r, path); err != nil || w != want {
			t.Fatalf("%s: %+v, %v; want %+v", path, w, err, want)
		}
	}
	look("stack/db", backup.Where{Staged: true, Live: true})
	if err := s.Place(ctx, r, "stack/db"); err == nil || at("live", "stack/db") != "own" {
		t.Fatalf("a copy goes over what is there: %v", err)
	}
	for _, step := range []struct {
		do   func(context.Context, backup.Restore, string) error
		want backup.Where
		live string
	}{{s.Keep, backup.Where{Staged: true, Kept: true}, ""}, {s.Place, backup.Where{Live: true, Kept: true}, "copy"}, {s.Unplace, backup.Where{Kept: true}, ""}, {s.Return, backup.Where{Live: true}, "own"}} {
		if err := step.do(ctx, r, "stack/db"); err != nil {
			t.Fatal(err)
		}
		look("stack/db", step.want)
		if got := at("live", "stack/db"); got != step.live {
			t.Fatalf("%q is in its place, want %q", got, step.live)
		}
	}
	// One whose folder is not there yet.
	if err := s.Place(ctx, r, "stack/a/new"); err != nil || at("live", "stack/a/new") != "copy" {
		t.Errorf("a new one: %v", err)
	}
	if err := s.Keep(ctx, r, "stack/db"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Drop(ctx, r), s.Forget(ctx, r)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".restore/abc1", ".kept/shop"} {
		if _, err := os.Stat(filepath.Join(s.Root, d)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left: %v", d, err)
		}
	}
}

// TestAStacksLinkLeadsNowhere: put in the place of a folder above its data, it
// would have another stack's data moved.
func TestAStacksLinkLeadsNowhere(t *testing.T) {
	ctx := context.Background()
	s, r, _ := newShelf(t)
	stack := filepath.Join(s.Root, "shop", "stack")
	if err := errors.Join(os.RemoveAll(stack), os.Symlink("../mail/stack", stack)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Look(ctx, r, "stack/db"); !errors.Is(err, ErrLink) {
		t.Errorf("looked through it: %v", err)
	}
	for what, do := range map[string]func(context.Context, backup.Restore, string) error{"kept": s.Keep, "placed": s.Place, "taken away": s.Unplace} {
		if err := do(ctx, r, "stack/db"); !errors.Is(err, ErrLink) {
			t.Errorf("%s through it: %v", what, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.Root, "mail/stack/db/x")); err != nil || string(b) != "mail's" {
		t.Errorf("mail's data: %q, %v", b, err)
	}
	// A link that is the data itself is moved as a link.
	if err := errors.Join(os.Remove(stack), os.Mkdir(stack, 0o700), os.Symlink("../../mail/stack/db", filepath.Join(stack, "db"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Keep(ctx, r, "stack/db"); err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(filepath.Join(s.Root, ".kept/shop/abc1/stack/db")); err != nil || to != "../../mail/stack/db" {
		t.Errorf("%q, %v", to, err)
	}
	for _, p := range []string{"", ".", "..", "../mail/stack/db", "/etc", "stack/../../mail"} {
		if _, err := s.Look(ctx, r, p); err == nil {
			t.Errorf("%q is a path of its data", p)
		}
	}
	for _, r := range []backup.Restore{{ID: "../x", Stack: "shop"}, {ID: "abc1", Stack: "../x"}, {ID: "abc1", Stack: ".kept"}, {ID: "", Stack: "shop"}} {
		if err := s.Keep(ctx, r, "stack/db"); err == nil {
			t.Errorf("%+v moves", r)
		}
		if r.Stack != "shop" {
			if err := s.Forget(ctx, r); err == nil {
				t.Errorf("%+v is forgotten", r)
			}
		} else if err := errors.Join(s.Drop(ctx, r)); err == nil {
			t.Errorf("%+v is dropped", r)
		}
	}
}

// TestOwnersAreMovedEachByItsOwnRange, and one that has no place is refused.
func TestOwnersAreMovedEachByItsOwnRange(t *testing.T) {
	from, to := backup.Range{First: 100000, Count: 65536}, backup.Range{First: 300000, Count: 1000}
	for id, want := range map[int]int{2001: 2007, 100000: 300000, 100999: 300999, 101000: -1, 99999: -1, 0: 0, 1: -1} {
		got, ok := moved(id, 2001, 2007, from, to)
		if ok != (want >= 0) || ok && got != want {
			t.Errorf("%d becomes %d, %v; want %d", id, got, ok, want)
		}
	}
	dir := t.TempDir()
	o := backup.Owner{UID: os.Getuid(), GID: os.Getgid(), SubUID: from, SubGID: from}
	here := o
	here.SubUID = to // the ids there are, which anybody may set, stay
	if err := os.WriteFile(filepath.Join(dir, "suid"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(filepath.Join(dir, "suid"), 0o755|os.ModeSetuid), os.Symlink("/nowhere", filepath.Join(dir, "l"))); err != nil {
		t.Fatal(err)
	}
	if err := moveOwners(dir, o, here); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "suid")); err != nil || st.Mode()&os.ModeSetuid == 0 {
		t.Errorf("its bit is gone: %v, %v", st.Mode(), err)
	}
	o.UID++               // not this one's
	if os.Getuid() == 0 { // whose files may be anywhere: it is given somebody else's
		if err := os.Lchown(filepath.Join(dir, "suid"), 4242, 4242); err != nil {
			t.Fatal(err)
		}
	}
	if err := moveOwners(dir, o, here); err == nil {
		t.Error("a file of somebody that the sheet does not know is taken")
	}
}

// TestACopyIsFetchedByItsSheet: only the paths that are asked for, with the
// rights to give them their owners, into the restore's own folder.
func TestACopyIsFetchedByItsSheet(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, Place{Folder: "/mnt/b"})
	root := t.TempDir()
	me := backup.Owner{UID: os.Getuid(), GID: os.Getgid()}
	s := &Shelf{Restic: f.r.Restic, Root: root, Owner: func(string) (backup.Owner, error) { return me, nil }}
	sheet := `{"version":1,"home":"/old/shop"}`
	r := backup.Restore{ID: "abc1", Stack: "shop", Snapshot: "ffee", Files: 600_000, Paths: []backup.Path{{Path: "stack/db"}}}
	data := filepath.Join(root, ".restore/abc1/data")
	f.on = func(w string) ([]byte, error) {
		if strings.HasPrefix(w, "dump") {
			return []byte(sheet), nil
		}
		return nil, os.MkdirAll(filepath.Join(data, "old/shop/stack/db"), 0o700)
	}
	if err := s.Fetch(ctx, r); err == nil { // its owner is not the sheet's 0:0, unless this is root
		if me.UID != 0 {
			t.Error("files of an owner that the sheet does not know are taken")
		}
	}
	if f.calls[0] != "systemd-run dump -- ffee "+f.r.Runtime+"/sheet/stack.json" || f.calls[1] != "systemd-run restore ffee --target "+data+" --sparse --include /old/shop/stack/db" {
		t.Errorf("%q", f.calls)
	}
	for _, p := range []string{"--property=MemoryHigh=512M", "--property=MemoryMax=1024M", "--property=BindPaths=" + data, "--property=CapabilityBoundingSet=CAP_DAC_OVERRIDE CAP_CHOWN CAP_FOWNER CAP_FSETID CAP_SETFCAP CAP_MKNOD"} {
		if !slices.Contains(f.props, p) {
			t.Errorf("the unit lacks %s: %q", p, f.props)
		}
	}
	// One whose files are this user's: on the disk before it is said to be there.
	sheet = fmt.Sprintf(`{"version":1,"home":"/old/shop","owner":{"uid":%d,"gid":%d}}`, me.UID, me.GID)
	there := false
	s.synced = func(at string) error {
		_, err := os.Stat(filepath.Join(root, ".restore/abc1/home/stack/db"))
		there = at == root && err == nil
		return err
	}
	if err := s.Fetch(ctx, r); err != nil || !there {
		t.Errorf("fetched: %v, and on the disk %v", err, there)
	}
	s.synced = func(string) error { return errors.New("the disk is full") }
	if err := s.Fetch(ctx, r); err == nil {
		t.Error("what is not on the disk is there")
	}
	for what, spoil := range map[string]func(){"a sheet of another version": func() { sheet = `{"version":2,"home":"/old/shop"}` }, "no sheet": func() { sheet = "{" }, "a home that is none": func() { sheet = `{"version":1,"home":"../x"}` },
		"another home than the copy's": func() { sheet = `{"version":1,"home":"/other"}` }, "a name that is an option": func() { r.Snapshot = "--x" }} {
		spoil()
		if err := s.Fetch(ctx, r); err == nil {
			t.Errorf("%s is fetched", what)
		}
	}
	if disk, memory, err := s.Room(); err != nil || disk <= 0 || memory <= 0 {
		t.Errorf("%d, %d, %v", disk, memory, err)
	}
}

// TestWhatIsADiskOfItsOwnIsNamed: no rename reaches it.
func TestWhatIsADiskOfItsOwnIsNamed(t *testing.T) {
	s := &Shelf{Root: "/"}
	if got, err := s.Elsewhere("proc", []string{"sys"}); err != nil || !slices.Equal(got, []string{"sys"}) {
		t.Errorf("%q, %v", got, err)
	}
	if got, err := s.Elsewhere("usr", []string{"bin", "not-there/x"}); err != nil || len(got) != 0 {
		t.Errorf("what is on the one disk: %q, %v", got, err)
	}
	if _, err := s.Elsewhere("usr", []string{"../etc"}); err == nil {
		t.Error("a path out of it is looked at")
	}
}

// TestAFileWithTwoNamesIsMovedOnce: at its second name its owner is this host's
// already. Only root can give a file away. The ids are small: a container
// without root has 65,536.
func TestAFileWithTwoNamesIsMovedOnce(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only root gives files away")
	}
	dir := t.TempDir()
	one := filepath.Join(dir, "one")
	if err := errors.Join(os.WriteFile(one, nil, 0o600), os.Chown(one, 2005, 2006), os.Link(one, filepath.Join(dir, "two"))); err != nil {
		t.Fatal(err)
	}
	from := backup.Owner{SubUID: backup.Range{First: 2000, Count: 100}, SubGID: backup.Range{First: 2000, Count: 100}}
	to := backup.Owner{SubUID: backup.Range{First: 4000, Count: 100}, SubGID: backup.Range{First: 5000, Count: 100}}
	if err := moveOwners(dir, from, to); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(one); err != nil || st.Sys().(*syscall.Stat_t).Uid != 4005 || st.Sys().(*syscall.Stat_t).Gid != 5006 {
		t.Errorf("%+v, %v", st.Sys(), err)
	}
}
