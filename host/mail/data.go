package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	coremail "github.com/yongjohnlee80/autopanel/core/mail"
	hostservices "github.com/yongjohnlee80/autopanel/host/services"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// THE MAIL SERVER'S DATA, copied and put in place when the server is moved to
// another version. All of it is in the stack user's home and is that user's,
// so the copying is done as that user, by its own systemd: root follows no
// link that user could plant, and the copy's memory is not the core's.

// dataDir is the stack's folder in its user's home.
const dataDir = "stack"

// Definition is the mail stack's compose.yaml.
func (h *Host) Definition(context.Context) ([]byte, error) {
	return os.ReadFile(filepath.Join(h.Stacks, coremail.Stack, "compose.yaml"))
}

func (h *Host) homeDir() string { return filepath.Join(h.Services, coremail.Stack) }

// home opens the stack user's home as a root no path can leave.
func (h *Host) home() (*os.Root, error) { return os.OpenRoot(h.homeDir()) }

// tree is every file of dir in root by its path, with its size; a folder's is
// -1. total is the files' together.
func tree(root *os.Root, dir string) (files map[string]int64, total int64, err error) {
	files = map[string]int64{}
	sub, err := root.OpenRoot(dir)
	if err != nil {
		return nil, 0, err
	}
	defer sub.Close()
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			files[p] = -1
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		files[p] = fi.Size()
		total += fi.Size()
		return nil
	})
	return files, total, err
}

// DataSize is what the stack's folder holds, and what its disk has free with
// the copy of an earlier move gone.
func (h *Host) DataSize(context.Context) (size, free int64, err error) {
	root, err := h.home()
	if err != nil {
		return 0, 0, err
	}
	defer root.Close()
	if _, size, err = tree(root, dataDir); err != nil {
		return 0, 0, err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(h.homeDir(), &st); err != nil {
		return 0, 0, err
	}
	free = int64(st.Bavail) * int64(st.Bsize)
	if _, kept, err := tree(root, coremail.KeptDir); err == nil {
		free += kept
	}
	return size, free, nil
}

// run runs a tool of the host's as the stack's user, in its home.
func (h *Host) run(ctx context.Context, argv ...string) error {
	_, err := hostservices.New(h.Services, h.Stacks).Transient(ctx, coremail.Stack, nil, argv...)
	return err
}

// CopyData copies the stopped stack's folder beside it. The copy is on the
// disk, and has every file at its size, when this answers.
func (h *Host) CopyData(ctx context.Context) error {
	root, err := h.home()
	if err != nil {
		return err
	}
	defer root.Close()
	for _, old := range []string{coremail.TrialDir, coremail.KeptDir} {
		if err := root.RemoveAll(old); err != nil {
			return err
		}
	}
	if err := h.copies(ctx, dataDir, coremail.TrialDir); err != nil {
		return err
	}
	want, _, err := tree(root, dataDir)
	if err != nil {
		return err
	}
	got, _, err := tree(root, coremail.TrialDir)
	if err != nil {
		return err
	}
	for p, n := range want {
		if m, ok := got[p]; !ok || m != n {
			return fmt.Errorf("the copy of %q is not whole", p)
		}
	}
	return nil
}

func (h *Host) copyAsUser(ctx context.Context, from, to string) error {
	// A file system that can share the blocks takes no time and no room.
	if err := h.run(ctx, "/usr/bin/cp", "--archive", "--reflink=auto", from, to); err != nil {
		return err
	}
	return h.run(ctx, "/usr/bin/sync", "--file-system", to)
}

// maxStartFile bounds the file of settings a mail server starts with.
const maxStartFile = 64 << 10

// openIn opens name in the open folder d, and nothing that it links to.
//
// NOTE: not through os.Root, which follows a link that stays in the root
// whatever O_NOFOLLOW says.
func openIn(d *os.File, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := unix.Openat(int(d.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, mode)
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// startFolder opens the folder that dir's file path is in, each on the way by
// its name in the one before: a link in the place of any is refused. base is
// the file's name in it.
func (h *Host) startFolder(dir, path string) (in *os.File, base string, err error) {
	at := filepath.Join(dir, path)
	if !filepath.IsLocal(at) {
		return nil, "", fmt.Errorf("%s is no path in the stack's home", at)
	}
	if in, err = os.OpenFile(h.homeDir(), os.O_RDONLY|unix.O_DIRECTORY, 0); err != nil {
		return nil, "", err
	}
	names := strings.Split(at, string(filepath.Separator))
	for _, name := range names[:len(names)-1] {
		next, err := openIn(in, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		in.Close()
		if err != nil {
			return nil, "", err
		}
		in = next
	}
	return in, names[len(names)-1], nil
}

// openStartFile opens the file name in the folder in: a plain file of the stack
// user's, and no link or pipe of that user's in its place.
func openStartFile(in *os.File, name string) (*os.File, os.FileInfo, error) {
	f, err := openIn(in, name, unix.O_RDONLY, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && (!fi.Mode().IsRegular() || fi.Size() > maxStartFile) {
		err = fmt.Errorf("%s is no small file", name)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// StartFile reads dir's file path; nil when there is none.
func (h *Host) StartFile(_ context.Context, dir, path string) ([]byte, error) {
	in, name, err := h.startFolder(dir, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer in.Close()
	f, _, err := openStartFile(in, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxStartFile))
}

// PutStartFile puts content in the place of dir's file path, which is there.
// It is written beside it, and has its owner and mode before it has its name.
func (h *Host) PutStartFile(_ context.Context, dir, path string, content []byte) (err error) {
	in, name, err := h.startFolder(dir, path)
	if err != nil {
		return err
	}
	defer in.Close()
	old, fi, err := openStartFile(in, name)
	if err != nil {
		return err
	}
	old.Close()
	tmp := name + ".autopanel-new"
	if err := unix.Unlinkat(int(in.Fd()), tmp, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := openIn(in, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = unix.Unlinkat(int(in.Fd()), tmp, 0)
		}
	}()
	_, err = f.Write(content)
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && err == nil {
		err = f.Chown(int(st.Uid), int(st.Gid))
	}
	if err == nil {
		err = f.Chmod(fi.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return unix.Renameat(int(in.Fd()), tmp, int(in.Fd()), name)
}

// Memory is the host's, in bytes.
func (h *Host) Memory(context.Context) (int64, error) {
	f, err := os.Open(h.MemInfo)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	total, _ := sysinfo.ParseMeminfo(f)
	if total == 0 {
		return 0, fmt.Errorf("%s does not say how much memory there is", h.MemInfo)
	}
	return int64(total), nil
}

// DropCopy removes the copy; none there is no error.
func (h *Host) DropCopy(context.Context) error {
	root, err := h.home()
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(coremail.TrialDir)
}

// Settled has what a move wrote on its disks: the folders and the units are in
// the stack user's home, the definition is with the stacks', and the two may be
// on different disks. A disk that could not take it is an error, which sync(2)
// would not say.
func (h *Host) Settled(context.Context) error {
	for _, dir := range []string{h.homeDir(), h.Stacks} {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		err = unix.Syncfs(int(d.Fd()))
		if err = errors.Join(err, d.Close()); err != nil {
			return fmt.Errorf("writing %s out to its disk: %w", dir, err)
		}
	}
	return nil
}

// SwapData puts the copy in the folder's place, the folder kept beside it.
// Ended between its two renames it goes on from there, and run again when it
// is done it does nothing.
func (h *Host) SwapData(context.Context) error {
	root, err := h.home()
	if err != nil {
		return err
	}
	defer root.Close()
	there := func(p string) (bool, error) {
		_, err := root.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	next, err := there(coremail.TrialDir)
	if err != nil {
		return err
	}
	kept, err := there(coremail.KeptDir)
	if err != nil {
		return err
	}
	now, err := there(dataDir)
	if err != nil {
		return err
	}
	switch {
	case !next && kept && now:
		return nil // done
	case !next:
		return errors.New("there is no copy to put in place")
	case now && kept: // neither is anyone's but this move's: nothing was swapped with a kept one there
		return errors.New("a folder kept from an earlier move is in the way")
	case now:
		if err := root.Rename(dataDir, coremail.KeptDir); err != nil {
			return err
		}
	}
	if err := root.Rename(coremail.TrialDir, dataDir); err != nil {
		return err
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
