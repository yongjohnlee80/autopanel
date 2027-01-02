package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrLink is a link, or what is no folder, in the place of a folder that is
// copied or of one above it. A stack's user can put one there at any time.
var ErrLink = errors.New("backup: a link or a file is in the place of a folder")

// plain opens each folder of home, a step at a time and through no link, and
// refuses what is none. restic follows none either: this tells of a copy that
// would hold a link where the data should be.
func plain(home string, folders []string) error {
	top, err := unix.Open(home, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: home, Err: err}
	}
	defer unix.Close(top)
	for _, f := range folders {
		if !filepath.IsLocal(f) || filepath.Clean(f) != f || f == "." {
			return fmt.Errorf("backup: %q is no folder in %s", f, home)
		}
		if err := plainOne(top, f); err != nil {
			return &fs.PathError{Op: "open", Path: filepath.Join(home, f), Err: err}
		}
	}
	return nil
}

func plainOne(top int, folder string) error {
	at := top
	for _, step := range strings.Split(folder, "/") {
		next, err := unix.Openat(at, step, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if at != top {
			unix.Close(at)
		}
		switch {
		case err == unix.ELOOP || err == unix.ENOTDIR:
			return ErrLink
		case err != nil:
			return err
		}
		at = next
	}
	return unix.Close(at)
}
