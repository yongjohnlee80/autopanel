package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAFolderIsRootsWithAllAboveIt: who may write above it can put another in
// its place.
func TestAFolderIsRootsWithAllAboveIt(t *testing.T) {
	dir := t.TempDir()
	base, err := os.MkdirTemp(".", "guard")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if base, err = filepath.Abs(base); err != nil {
		t.Fatal(err)
	}
	me := uint32(os.Getuid())
	if err := ownedBy(me, base); err != nil {
		t.Skipf("the tree of this test is not this user's alone: %v", err)
	}
	mine := filepath.Join(base, "a", "b")
	if err := errors.Join(os.MkdirAll(mine, 0o700), os.Symlink(mine, filepath.Join(base, "link")), os.WriteFile(filepath.Join(base, "file"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := ownedBy(me, mine); err != nil {
		t.Errorf("a good one: %v", err)
	}
	for p, words := range map[string]string{base + "/none": "is not there", base + "/link": "a link", base + "/link/x": "a link", base + "/file": "no folder", "a/b": "an absolute path", dir: "can be written by others"} {
		if err := ownedBy(me, p); err == nil || !errors.Is(err, errPlace) || !strings.Contains(err.Error(), words) {
			t.Errorf("%s: %v, want %q", p, err, words)
		}
	}
	if err := os.Chmod(filepath.Join(base, "a"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := ownedBy(me, mine); err == nil {
		t.Error("one below a folder that anybody may write in")
	}
	// Each command asks, and runs nothing where it is not so.
	f := newFake(t, Place{Folder: mine})
	f.r.own = nil
	if err := f.r.DropLive(context.Background(), "shop"); err == nil || len(f.calls) != 0 {
		t.Errorf("%v, %q", err, f.calls)
	}
}

func TestTwoDoNotWorkWithItAtOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "lock")
	release, err := Lock(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(file); !errors.Is(err, ErrBusy) {
		t.Errorf("a second: %v", err)
	}
	release()
	again, err := Lock(file)
	if err != nil {
		t.Fatal(err)
	}
	again()
	if _, err := Lock(filepath.Join(file, "x")); err == nil {
		t.Error("a lock where there can be none")
	}
}

// TestResticIsFetchedWhenItIsNotThere: another AutoPanel may come with another.
func TestResticIsFetchedWhenItIsNotThere(t *testing.T) {
	f := newFake(t, Place{Folder: "/mnt/b"})
	f.r.program = filepath.Join(t.TempDir(), "restic")
	got, no := 0, error(nil)
	f.r.Get = func(context.Context) error {
		if got++; no != nil {
			return no
		}
		return os.WriteFile(f.r.program, nil, 0o700)
	}
	no = errors.New("no way out")
	if err := f.r.DropLive(context.Background(), "shop"); !errors.Is(err, no) || len(f.calls) != 0 {
		t.Errorf("%v, %q", err, f.calls)
	}
	no = nil
	for range 2 {
		if err := f.r.DropLive(context.Background(), "shop"); err != nil {
			t.Fatal(err)
		}
	}
	if got != 2 {
		t.Errorf("fetched %d times", got)
	}
	// What a killed core left of the secrets goes at the next start.
	left := filepath.Join(f.r.Runtime, "secrets", "key")
	if err := errors.Join(os.MkdirAll(filepath.Dir(left), 0o700), os.WriteFile(left, nil, 0o600), f.r.End(context.Background())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the key is left in /run: %v", err)
	}
}
