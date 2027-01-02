package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/internal/budget"
)

// Shelf is core/backup's: the three places of a stack's data, on the one disk
// that the stacks' homes are on.
//
//	<root>/<stack>/<path>                       where it lives, in its user's home
//	<root>/.kept/<stack>/<restore>/<path>       what a restore replaced, root's alone
//	<root>/.restore/<restore>/data/…            what was fetched, root's alone
//
// A stack's user owns everything in its home, so each folder on the way is
// opened by itself and through no link, and a rename goes from one opened folder
// to another and over nothing.
type Shelf struct {
	*Restic
	Root string
	// Owner is who the stack's files belong to on this host.
	Owner func(stack string) (backup.Owner, error)

	synced func(root string) error // nil but in a test
}

const (
	shelfKept  = ".kept"
	shelfFetch = ".restore"
)

// Sheet is the stack's sheet in that copy.
func (r *Restic) Sheet(ctx context.Context, snapshot string) (s backup.StackSheet, err error) {
	b, err := r.do(ctx, job{args: []string{"dump", "--", snapshot, filepath.Join(r.Runtime, "sheet", backup.StackSheetFile)}, most: quick})
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("backup: the copy's sheet: %w", err)
	}
	if s.Version != backup.SheetVersion {
		return s, fmt.Errorf("backup: the copy's sheet is of version %d, which this AutoPanel does not know", s.Version)
	}
	return s, nil
}

// plainID reports whether id is what a restore or a copy is named by: no path, and no option.
func plainID(id string) bool { return secretRE.MatchString(id) && !strings.ContainsAny(id, "/.-") }

func (s *Shelf) fetched(r backup.Restore) string { return filepath.Join(s.Root, shelfFetch, r.ID) }

// Fetch writes the paths of the copy to the restore's folder, and gives each
// file the owner it has on this host.
func (s *Shelf) Fetch(ctx context.Context, r backup.Restore) error {
	if !plainID(r.ID) || !plainID(r.Snapshot) {
		return errors.New("backup: no name of a restore or a copy")
	}
	sheet, err := s.Sheet(ctx, r.Snapshot)
	if err != nil {
		return err
	}
	if !plainPath(sheet.Home) {
		return fmt.Errorf("backup: the copy's sheet names %q as the stack's home", sheet.Home)
	}
	here, err := s.Owner(r.Stack)
	if err != nil {
		return err
	}
	to := filepath.Join(s.fetched(r), "data")
	if err := errors.Join(os.RemoveAll(s.fetched(r)), os.MkdirAll(to, 0o700)); err != nil {
		return err
	}
	args := []string{"restore", r.Snapshot, "--target", to, "--sparse"}
	for _, p := range r.Paths {
		if !filepath.IsLocal(p.Path) {
			return fmt.Errorf("backup: %q is no path in a stack's home", p.Path)
		}
		args = append(args, "--include", filepath.Join(sheet.Home, p.Path))
	}
	if _, err := s.do(ctx, job{args: args, write: []string{to}, back: true, limits: budget.Restore(r.Files), most: long}); err != nil {
		return err
	}
	// From here on it lies by its path from the home, wherever that was.
	if err := os.Rename(filepath.Join(to, sheet.Home), filepath.Join(s.fetched(r), "home")); err != nil {
		return fmt.Errorf("backup: the copy has nothing of %s: %w", sheet.Home, err)
	}
	for _, p := range r.Paths {
		at := filepath.Join(s.fetched(r), "home", p.Path)
		if _, err := os.Lstat(at); err != nil {
			return fmt.Errorf("backup: the copy has no %s", p.Path)
		}
		if err := moveOwners(at, sheet.Owner, here); err != nil {
			return err
		}
	}
	return s.sync()
}

// sync has all that was written below root on the disk: restic does not, and a
// row that says it is in place must not outlive it.
func (s *Shelf) sync() error {
	if s.synced != nil {
		return s.synced(s.Root)
	}
	fd, err := unix.Open(s.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: s.Root, Err: err}
	}
	defer unix.Close(fd)
	if err := unix.Syncfs(fd); err != nil {
		return &fs.PathError{Op: "syncfs", Path: s.Root, Err: err}
	}
	return nil
}

// Elsewhere are those of the stack's paths that are there and lie on another
// disk, or another subvolume, than root: a rename does not reach them.
func (s *Shelf) Elsewhere(stack string, paths []string) (out []string, err error) {
	var root unix.Stat_t
	if err := unix.Stat(s.Root, &root); err != nil {
		return nil, &fs.PathError{Op: "stat", Path: s.Root, Err: err}
	}
	for _, p := range paths {
		dir, name, err := s.place(backup.Restore{ID: "x", Stack: stack}, "live", p)
		if err != nil {
			return nil, err
		}
		fd, err := open(s.Root, dir, false)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var in, at unix.Stat_t
		err = unix.Fstat(fd, &in)
		if err == nil {
			if err = unix.Fstatat(fd, name, &at, unix.AT_SYMLINK_NOFOLLOW); err == unix.ENOENT {
				at, err = in, nil
			}
		}
		unix.Close(fd)
		if err != nil {
			return nil, &fs.PathError{Op: "stat", Path: p, Err: err}
		}
		if in.Dev != root.Dev || at.Dev != root.Dev {
			out = append(out, p)
		}
	}
	return out, nil
}

// moveOwners gives what is below at the ids of to that it had of from. The
// folder is root's alone, and nobody else changes it meanwhile. A file with
// several names is moved at the first: at the others its owner is this host's.
func moveOwners(at string, from, to backup.Owner) error {
	if from == to {
		return nil
	}
	type file struct{ dev, ino uint64 }
	done := map[file]bool{}
	return filepath.WalkDir(at, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return err
		}
		if f := (file{uint64(st.Dev), st.Ino}); st.Nlink > 1 && !d.IsDir() {
			if done[f] {
				return nil
			}
			done[f] = true
		}
		uid, ok := moved(int(st.Uid), from.UID, to.UID, from.SubUID, to.SubUID)
		gid, okg := moved(int(st.Gid), from.GID, to.GID, from.SubGID, to.SubGID)
		if !ok || !okg {
			return fmt.Errorf("backup: %s belongs to %d:%d, which this host has no place for", filepath.Base(p), st.Uid, st.Gid)
		}
		if err := os.Lchown(p, uid, gid); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFLNK && st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 { // a new owner takes them away
			return unix.Chmod(p, st.Mode&0o7777)
		}
		return nil
	})
}

// moved is id on this host: the user's own, or the one as far into its range.
// Root is the same everywhere: a file that the administrator put there stays
// theirs.
func moved(id, from, to int, rangeFrom, rangeTo backup.Range) (int, bool) {
	switch id {
	case from:
		return to, true
	case 0:
		return 0, true
	}
	n := id - rangeFrom.First
	return rangeTo.First + n, n >= 0 && n < rangeFrom.Count && n < rangeTo.Count
}

// place is one of a path's three: the folder it is in, from the root, and its
// name there.
func (s *Shelf) place(r backup.Restore, where, path string) (dir, name string, err error) {
	if !plainID(r.ID) || !plainPath("/"+r.Stack) || strings.HasPrefix(r.Stack, ".") || !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." {
		return "", "", fmt.Errorf("backup: %q is no path of a stack's data", path)
	}
	in := map[string]string{"live": r.Stack, "kept": filepath.Join(shelfKept, r.Stack, r.ID), "staged": filepath.Join(shelfFetch, r.ID, "home"), "out": filepath.Join(shelfFetch, r.ID, "out")}[where]
	full := filepath.Join(in, path)
	return filepath.Dir(full), filepath.Base(full), nil
}

// open opens a folder below root, a step at a time and through no link. With
// make, what is not there is made; made by root, and given the owner of the
// folder it is in.
func open(root, dir string, make bool) (int, error) {
	at, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "open", Path: root, Err: err}
	}
	for _, step := range strings.Split(dir, "/") {
		next, err := unix.Openat(at, step, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && make {
			next, err = makeIn(at, step)
		}
		unix.Close(at)
		switch {
		case err == unix.ELOOP || err == unix.ENOTDIR:
			return -1, &fs.PathError{Op: "open", Path: filepath.Join(root, dir), Err: ErrLink}
		case err != nil:
			return -1, &fs.PathError{Op: "open", Path: filepath.Join(root, dir), Err: err}
		}
		at = next
	}
	return at, nil
}

func makeIn(at int, name string) (int, error) {
	var st unix.Stat_t
	if err := unix.Fstat(at, &st); err != nil {
		return -1, err
	}
	if err := unix.Mkdirat(at, name, 0o700); err != nil {
		return -1, err
	}
	fd, err := unix.Openat(at, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := errors.Join(unix.Fchown(fd, int(st.Uid), int(st.Gid)), unix.Fsync(at)); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// Look says which of the path's places hold something, a link too.
func (s *Shelf) Look(_ context.Context, r backup.Restore, path string) (w backup.Where, err error) {
	for where, to := range map[string]*bool{"staged": &w.Staged, "live": &w.Live, "kept": &w.Kept} {
		dir, name, err := s.place(r, where, path)
		if err != nil {
			return backup.Where{}, err
		}
		fd, err := open(s.Root, dir, false)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return backup.Where{}, err
		}
		var st unix.Stat_t
		err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		unix.Close(fd)
		if err != nil && err != unix.ENOENT {
			return backup.Where{}, &fs.PathError{Op: "stat", Path: path, Err: err}
		}
		*to = err == nil
	}
	return w, nil
}

// move renames the path from the one place to the other, over nothing, and has
// it on the disk before it answers: the row that tells of it is.
func (s *Shelf) move(r backup.Restore, path, from, to string) error {
	fromDir, name, err := s.place(r, from, path)
	if err != nil {
		return err
	}
	toDir, _, err := s.place(r, to, path)
	if err != nil {
		return err
	}
	a, err := open(s.Root, fromDir, false)
	if err != nil {
		return err
	}
	defer unix.Close(a)
	b, err := open(s.Root, toDir, true)
	if err != nil {
		return err
	}
	defer unix.Close(b)
	if err := unix.Renameat2(a, name, b, name, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "rename", Old: filepath.Join(fromDir, name), New: filepath.Join(toDir, name), Err: err}
	}
	return errors.Join(unix.Fsync(a), unix.Fsync(b))
}

// Keep moves what is in the path's place to what is kept.
func (s *Shelf) Keep(_ context.Context, r backup.Restore, path string) error {
	return s.move(r, path, "live", "kept")
}

// Place moves the fetched copy to its place.
func (s *Shelf) Place(_ context.Context, r backup.Restore, path string) error {
	return s.move(r, path, "staged", "live")
}

// Return moves what is kept back.
func (s *Shelf) Return(_ context.Context, r backup.Restore, path string) error {
	return s.move(r, path, "kept", "live")
}

// Unplace takes the copy out of its place in one rename, into the restore's own
// folder, and then away. One that was taken out before, and not away, goes first.
func (s *Shelf) Unplace(_ context.Context, r backup.Restore, path string) error {
	if !plainID(r.ID) {
		return errors.New("backup: no name of a restore")
	}
	out := filepath.Join(s.fetched(r), "out")
	if err := errors.Join(os.RemoveAll(out), os.MkdirAll(out, 0o700)); err != nil {
		return err
	}
	if err := s.move(r, path, "live", "out"); err != nil {
		return err
	}
	return os.RemoveAll(out)
}

// Drop removes the restore's own folder.
func (s *Shelf) Drop(_ context.Context, r backup.Restore) error {
	if !plainID(r.ID) {
		return errors.New("backup: no name of a restore")
	}
	return os.RemoveAll(s.fetched(r))
}

// Forget removes what a restore replaced, for good.
func (s *Shelf) Forget(_ context.Context, r backup.Restore) error {
	if !plainID(r.ID) || !plainPath("/"+r.Stack) || strings.HasPrefix(r.Stack, ".") {
		return errors.New("backup: no name of a restore")
	}
	dir := filepath.Join(s.Root, shelfKept, r.Stack)
	if err := os.RemoveAll(filepath.Join(dir, r.ID)); err != nil {
		return err
	}
	_ = os.Remove(dir) // when it was the last
	return nil
}

// Room is how much is free on the disk of the stacks' homes, and how much memory
// the host has for a program more.
func (s *Shelf) Room() (disk, memory int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(s.Root, &st); err != nil {
		return 0, 0, &fs.PathError{Op: "statfs", Path: s.Root, Err: err}
	}
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemAvailable:" {
			kib, err := strconv.ParseInt(f[1], 10, 64)
			return int64(st.Bavail) * st.Bsize, kib << 10, err
		}
	}
	return 0, 0, errors.New("backup: the kernel does not say how much memory there is")
}
