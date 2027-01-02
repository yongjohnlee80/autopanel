package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ErrBusy is another that works with the repository on this host: a run of the
// core's, or a setting up at a terminal.
var ErrBusy = errors.New("backup: a run is going on, or backups are being set up at a terminal")

// Lock keeps every other process of this host from restic's unit and its
// secrets until release. It is the kernel's, and goes with the process.
func Lock(file string) (release func(), err error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if err == unix.EWOULDBLOCK {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

// RootsOwn is nil when folder is there, is root's and written by nobody else,
// and so is every folder above it. Somebody who may write in one of them could
// put a link in the place of the next, and root's unit would write where it
// leads.
func RootsOwn(folder string) error { return ownedBy(0, folder) }

func ownedBy(uid uint32, folder string) error {
	if !plainPath(folder) {
		return fmt.Errorf("%w: %q: an absolute path of letters, digits and . _ @ + - alone", errPlace, folder)
	}
	at := ""
	for _, step := range append([]string{""}, strings.Split(folder[1:], "/")...) {
		if at = filepath.Join("/", at, step); step == "" {
			at = "/"
		}
		fi, err := os.Lstat(at)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s is not there. Make it first: a disk that is not mounted would look the same", errPlace, at)
		}
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		switch {
		case !fi.IsDir():
			return fmt.Errorf("%w: %s is no folder, or a link to one", errPlace, at)
		case !ok || st.Uid != uid && st.Uid != 0 || fi.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%w: %s can be written by others than root, who could put something else in the place of what is in it", errPlace, at)
		}
	}
	return nil
}

// there has restic in its place, fetched when it is not: another AutoPanel may
// come with another.
func (r *Restic) there(ctx context.Context) error {
	if r.Get == nil {
		return nil
	}
	if _, err := os.Stat(r.path()); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := r.Get(ctx); err != nil {
		return fmt.Errorf("restic %s is not there and could not be fetched (sudo autopanel --backups set --restic <file> takes it from a file): %w", Version, err)
	}
	return nil
}
