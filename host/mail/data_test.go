package mail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coremail "github.com/yongjohnlee80/autopanel/core/mail"
)

// dataHost is a host whose stack user's home is a folder of the test's, and
// whose copies are made by the test.
func dataHost(t *testing.T) (*Host, func(p string) string) {
	t.Helper()
	h := New(t.TempDir(), t.TempDir(), "autopanel")
	home := filepath.Join(h.Services, coremail.Stack)
	for _, p := range []string{"stack/data/1.sst", "stack/etc/config.json"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, p), []byte("old "+p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.copies = func(_ context.Context, from, to string) error {
		return os.CopyFS(filepath.Join(home, to), os.DirFS(filepath.Join(home, from)))
	}
	return h, func(p string) string {
		b, err := os.ReadFile(filepath.Join(home, p))
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func TestTheDataIsCopiedAndPutInPlace(t *testing.T) {
	ctx := context.Background()
	h, read := dataHost(t)
	size, free, err := h.DataSize(ctx)
	if err != nil || size != int64(len("old stack/data/1.sst")+len("old stack/etc/config.json")) || free <= 0 {
		t.Errorf("DataSize = %d, %d, %v", size, free, err)
	}
	if err := h.SwapData(ctx); err == nil {
		t.Error("with no copy, something was put in place")
	}
	if err := h.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	if read("stack.next/data/1.sst") != "old stack/data/1.sst" || read("stack/data/1.sst") == "" {
		t.Error("the copy is not the folder's")
	}
	home := filepath.Join(h.Services, coremail.Stack)
	if err := os.WriteFile(filepath.Join(home, "stack.next/data/1.sst"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time it is done already
		if err := h.SwapData(ctx); err != nil {
			t.Fatal(err)
		}
		if read("stack/data/1.sst") != "new" || read("stack.before/data/1.sst") != "old stack/data/1.sst" || read("stack.next/data/1.sst") != "" {
			t.Error("the folders are not in their places")
		}
	}
	// The next move's copy takes the room of the one that was kept.
	if err := h.CopyData(ctx); err != nil || read("stack.before/data/1.sst") != "" || read("stack.next/data/1.sst") != "new" {
		t.Errorf("a second copy: %v", err)
	}
	for range 2 {
		if err := h.DropCopy(ctx); err != nil || read("stack.next/data/1.sst") != "" || read("stack/data/1.sst") != "new" {
			t.Errorf("DropCopy: %v", err)
		}
	}
}

// TestASwapThatWasCutInTwoGoesOn: the folder was moved away, and the copy not
// yet put in its place.
func TestASwapThatWasCutInTwoGoesOn(t *testing.T) {
	ctx := context.Background()
	h, read := dataHost(t)
	if err := h.CopyData(ctx); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(h.Services, coremail.Stack)
	if err := os.Rename(filepath.Join(home, "stack"), filepath.Join(home, "stack.before")); err != nil {
		t.Fatal(err)
	}
	if err := h.SwapData(ctx); err != nil || read("stack/data/1.sst") == "" || read("stack.before/data/1.sst") == "" {
		t.Errorf("SwapData = %v", err)
	}
}

func TestACopyThatIsNotWholeIsNotUsed(t *testing.T) {
	ctx := context.Background()
	for name, copies := range map[string]func(home string) func(context.Context, string, string) error{
		"a file is missing": func(home string) func(context.Context, string, string) error {
			return func(_ context.Context, from, to string) error {
				if err := os.CopyFS(filepath.Join(home, to), os.DirFS(filepath.Join(home, from))); err != nil {
					return err
				}
				return os.Remove(filepath.Join(home, to, "data/1.sst"))
			}
		},
		"a file is short": func(home string) func(context.Context, string, string) error {
			return func(_ context.Context, from, to string) error {
				if err := os.CopyFS(filepath.Join(home, to), os.DirFS(filepath.Join(home, from))); err != nil {
					return err
				}
				return os.Truncate(filepath.Join(home, to, "data/1.sst"), 1)
			}
		},
	} {
		h, _ := dataHost(t)
		h.copies = copies(filepath.Join(h.Services, coremail.Stack))
		if err := h.CopyData(ctx); err == nil || !strings.Contains(err.Error(), "1.sst") {
			t.Errorf("%s: %v", name, err)
		}
	}
	h, _ := dataHost(t)
	full := errors.New("no space left on device")
	h.copies = func(context.Context, string, string) error { return full }
	if err := h.CopyData(ctx); !errors.Is(err, full) {
		t.Errorf("a full disk: %v", err)
	}
}

// TestNoLinkOfTheStackUsersIsFollowed: the home is that user's, and a link in
// a folder's place leads root nowhere.
func TestNoLinkOfTheStackUsersIsFollowed(t *testing.T) {
	ctx := context.Background()
	h, _ := dataHost(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "theirs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(h.Services, coremail.Stack)
	if err := os.Symlink(outside, filepath.Join(home, "stack.next")); err != nil {
		t.Fatal(err)
	}
	if err := h.DropCopy(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "theirs")); err != nil {
		t.Errorf("what the link named is gone: %v", err)
	}
}

func TestWhatCannotBeWrittenOutIsSaid(t *testing.T) {
	h, _ := dataHost(t)
	if err := h.Settled(context.Background()); err != nil {
		t.Errorf("both folders are there: %v", err)
	}
	h.Stacks = filepath.Join(h.Stacks, "gone")
	if err := h.Settled(context.Background()); err == nil {
		t.Error("a folder that cannot be written out was taken for written")
	}
}

// TestTheFileAServerStartsWith is read and replaced whole, its mode kept, and
// through no link the stack's user put there.
func TestTheFileAServerStartsWith(t *testing.T) {
	ctx := context.Background()
	h, read := dataHost(t)
	home := filepath.Join(h.Services, coremail.Stack)
	p := filepath.Join(home, "stack/etc/config.json")
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := h.StartFile(ctx, "stack", "etc/config.json"); err != nil || string(got) != "old stack/etc/config.json" {
		t.Errorf("read: %q, %v", got, err)
	}
	if got, err := h.StartFile(ctx, "stack", "etc/none"); err != nil || got != nil {
		t.Errorf("none: %q, %v", got, err)
	}
	// what a write that was cut off left does not stop the next
	if err := os.WriteFile(p+".autopanel-new", []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.PutStartFile(ctx, "stack", "etc/config.json", []byte("new")); err != nil || read("stack/etc/config.json") != "new" {
		t.Errorf("put: %v, %q", err, read("stack/etc/config.json"))
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("its mode: %v, %v", fi.Mode(), err)
	}
	if left, _ := filepath.Glob(p + ".*"); len(left) != 0 {
		t.Errorf("left: %v", left)
	}

	outside := filepath.Join(t.TempDir(), "theirs")
	if err := os.WriteFile(outside, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(home, "stack/data/1.sst")
	// A relative link that stays in the home is one that os.Root follows.
	if err := os.WriteFile(filepath.Join(home, "stack/etc/other.json"), []byte("another of its files"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{outside, inside, "other.json", "../data/1.sst"} {
		_ = os.Remove(p)
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
		if got, err := h.StartFile(ctx, "stack", "etc/config.json"); err == nil {
			t.Errorf("a link to %s was read: %q", to, got)
		}
		if err := h.PutStartFile(ctx, "stack", "etc/config.json", []byte("new")); err == nil {
			t.Errorf("a link to %s was written", to)
		}
	}
	_ = os.Remove(p)
	if err := os.WriteFile(p, make([]byte, maxStartFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.StartFile(ctx, "stack", "etc/config.json"); err == nil {
		t.Error("a file of any size was read")
	}

	// Nor is one on the way to it followed.
	if err := os.Rename(filepath.Join(home, "stack/etc"), filepath.Join(home, "stack/etc.real")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Symlink("etc.real", filepath.Join(home, "stack/etc")), os.WriteFile(filepath.Join(home, "stack/etc.real/config.json"), []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, err := h.StartFile(ctx, "stack", "etc/config.json"); err == nil {
		t.Errorf("a link in the folder's place was followed: %q", got)
	}
	if err := h.PutStartFile(ctx, "stack", "etc/config.json", []byte("new")); err == nil {
		t.Error("and written through")
	}
	if got, err := h.StartFile(ctx, "stack.none", "etc/config.json"); err != nil || got != nil {
		t.Errorf("no folder: %q, %v", got, err)
	}
	if _, err := h.StartFile(ctx, "..", "x"); err == nil {
		t.Error("a path out of the home was read")
	}
}

func TestTheHostsMemory(t *testing.T) {
	h, _ := dataHost(t)
	h.MemInfo = filepath.Join(t.TempDir(), "meminfo")
	if _, err := h.Memory(context.Background()); err == nil {
		t.Error("no file, and an answer")
	}
	for content, want := range map[string]int64{"MemTotal:  2048 kB\nMemFree: 1 kB\n": 2 << 20, "MemFree: 1 kB\n": 0} {
		if err := os.WriteFile(h.MemInfo, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := h.Memory(context.Background()); got != want || (err == nil) != (want != 0) {
			t.Errorf("%q: %d, %v", content, got, err)
		}
	}
}
