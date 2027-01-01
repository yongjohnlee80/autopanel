//go:build linux

package site

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

func themeFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "mine")
	for name, data := range map[string]string{"layouts/Home.astro": "home", "styles/a.css": "p{}", "assets/a.png": "png", "README.md": "how to"} {
		to := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAThemesFolderIsRead(t *testing.T) {
	files, err := ReadTheme(themeFolder(t))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path+"="+string(f.Data))
	}
	sort.Strings(got)
	if s := strings.Join(got, " "); s != "assets/a.png=png layouts/Home.astro=home styles/a.css=p{}" {
		t.Errorf("read %s", s)
	}
}

// TestAThemesFolderHoldsPlainFilesAlone: with anything else in it the whole
// folder is refused, and nothing is waited for or followed.
func TestAThemesFolderHoldsPlainFilesAlone(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "a.css")
	if err := os.WriteFile(outside, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	for what, spoil := range map[string]func(dir string) error{
		"a link to a file outside":  func(dir string) error { return os.Symlink(outside, filepath.Join(dir, "styles/b.css")) },
		"a link to a file in it":    func(dir string) error { return os.Symlink("a.css", filepath.Join(dir, "styles/b.css")) },
		"a link to a folder":        func(dir string) error { return os.Symlink(filepath.Dir(outside), filepath.Join(dir, "components")) },
		"a README that is a folder": func(dir string) error { return os.Mkdir(filepath.Join(dir, "styles/README.md"), 0o755) },
		"a README that is a link": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, "README.md")), os.Symlink("layouts/Home.astro", filepath.Join(dir, "README.md")))
		},
		"a pipe":                   func(dir string) error { return unix.Mkfifo(filepath.Join(dir, "styles/b.css"), 0o644) },
		"a folder of another name": func(dir string) error { return os.Mkdir(filepath.Join(dir, "pages"), 0o755) },
		"a folder in a folder":     func(dir string) error { return os.Mkdir(filepath.Join(dir, "styles/deep.css"), 0o755) },
		"a file at its root":       func(dir string) error { return os.WriteFile(filepath.Join(dir, "x.css"), nil, 0o644) },
		"a hidden folder":          func(dir string) error { return os.Mkdir(filepath.Join(dir, ".git"), 0o755) },
		"a file that is too large": func(dir string) error {
			return os.Truncate(filepath.Join(dir, "assets/a.png"), coresite.MaxThemeFile+1)
		},
	} {
		dir := themeFolder(t)
		if err := spoil(dir); err != nil {
			t.Fatal(err)
		}
		if files, err := ReadTheme(dir); !errors.Is(err, coresite.ErrThemeBad) || files != nil {
			t.Errorf("%s: %d files, %v", what, len(files), err)
		}
	}
	for _, dir := range []string{"", "mine", "/srv/../etc", filepath.Join(t.TempDir(), "none"), outside} {
		if _, err := ReadTheme(dir); !errors.Is(err, coresite.ErrThemeBad) {
			t.Errorf("%q: %v", dir, err)
		}
	}
}

// TestABuildsThemeIsItsOwn: a job has the theme it was given, and the next job
// of the same site has none until it is given one.
func TestABuildsThemeIsItsOwn(t *testing.T) {
	me := Owner{UID: os.Getuid(), GID: os.Getgid()}
	f := Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: me, Builder: me}
	w, err := f.Fresh("blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if dir, err := w.Theme(); err != nil || dir != "" {
		t.Fatalf("a fresh job: %q, %v", dir, err)
	}
	if err := f.WriteTheme(w, "layouts/Home.astro", []byte("home")); err != nil {
		t.Fatal(err)
	}
	if err := f.WriteTheme(w, "../content/x", []byte("x")); err == nil {
		t.Error("a file outside the theme was written")
	}
	dir, err := w.Theme()
	if err != nil || dir == "" {
		t.Fatalf("after it was given one: %q, %v", dir, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "layouts/Home.astro")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("the builder can't read it: %v, %v", info, err)
	}
	if w, err = f.Fresh("blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if dir, err := w.Theme(); err != nil || dir != "" {
		t.Errorf("the next job has %q, %v", dir, err)
	}
}
