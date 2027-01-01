//go:build linux

package site

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"

	"golang.org/x/sys/unix"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// ReadTheme answers the files of the theme in dir, or why it is none
// (coresite.ErrThemeBad, naming the file). The folder is a stranger's: each
// entry is opened by its name in the folder that is open, without following a
// link or waiting for a pipe's writer, and is judged as it was opened.
//
// NOTE: not through os.Root, which follows a link that stays in the root
// whatever O_NOFOLLOW says.
func ReadTheme(dir string) ([]coresite.ThemeFile, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, coresite.BadTheme("%s is no full path of a folder", dir)
	}
	root, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, coresite.BadTheme("%s is no folder that can be read: %v", dir, err)
	}
	defer root.Close()
	t := themeReader{}
	if err := t.folder(root, ""); err != nil {
		return nil, err
	}
	return t.files, nil
}

type themeReader struct {
	files []coresite.ThemeFile
	bytes int64
}

// openIn opens name in the open folder d, and nothing that it links to.
func openIn(d *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(d.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// folder reads d, at the path at in the theme: the theme itself (""), which
// holds folders and a README.md that is the owner's to read and no part of it,
// or one of those.
func (t *themeReader) folder(d *os.File, at string) error {
	for {
		entries, err := d.ReadDir(256)
		for _, e := range entries {
			name := path.Join(at, e.Name())
			switch {
			case name == "README.md" && e.Type().IsRegular():
			case at == "" && e.IsDir():
				if err := coresite.ThemeFolder(name); err != nil {
					return err
				}
				sub, err := openIn(d, e.Name(), unix.O_DIRECTORY)
				if err != nil {
					return coresite.BadTheme("%s is no folder: %v", name, err)
				}
				err = t.folder(sub, name)
				sub.Close()
				if err != nil {
					return err
				}
			default:
				if err := t.file(d, e.Name(), name); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return coresite.BadTheme("%s: %v", at, err)
		}
	}
}

// file reads the file name of d, at the path at in the theme.
func (t *themeReader) file(d *os.File, name, at string) error {
	if err := coresite.ThemePath(at); err != nil {
		return err
	}
	if len(t.files) >= coresite.MaxThemeFiles {
		return coresite.BadTheme("it holds more than %d files", coresite.MaxThemeFiles)
	}
	f, err := openIn(d, name, 0)
	if err != nil {
		return coresite.BadTheme("%s is no plain file: %v", at, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return coresite.BadTheme("%s is no plain file", at)
	}
	data, err := io.ReadAll(io.LimitReader(f, coresite.MaxThemeFile+1))
	if err != nil {
		return coresite.BadTheme("%s: %v", at, err)
	}
	if len(data) > coresite.MaxThemeFile {
		return coresite.BadTheme("%s is larger than %d bytes", at, coresite.MaxThemeFile)
	}
	if t.bytes += int64(len(data)); t.bytes > coresite.MaxThemeBytes {
		return coresite.BadTheme("it holds more than %d bytes", coresite.MaxThemeBytes)
	}
	t.files = append(t.files, coresite.ThemeFile{Path: at, Data: data})
	return nil
}
