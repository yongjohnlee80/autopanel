//go:build linux

package app

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	hostsite "github.com/yongjohnlee80/autopanel/host/site"
)

// TestAStarterIsATheme: the folder it writes is one that AutoPanel takes, with the
// kit's own layouts, which import nothing that a theme cannot. A folder that is
// there is left as it is.
func TestAStarterIsATheme(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "mine")
	var out, errs bytes.Buffer
	if code := siteThemeNew(folder, &out, &errs); code != 0 || !strings.Contains(out.String(), folder) {
		t.Fatalf("%d, %q, %q", code, out.String(), errs.String())
	}
	files, err := hostsite.ReadTheme(folder)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Path)
		own, err := os.ReadFile(filepath.Join("..", "site", "src", f.Path))
		if err != nil || !bytes.Equal(own, f.Data) {
			t.Errorf("%s is not the kit's: %v", f.Path, err)
		}
		for _, line := range strings.Split(string(f.Data), "\n") {
			if _, from, ok := strings.Cut(line, " from '"); ok && !strings.HasPrefix(from, "kit:") {
				t.Errorf("%s imports %s, which is not there for a theme", f.Path, from)
			}
		}
	}
	slices.Sort(names)
	if want := []string{"layouts/Article.astro", "layouts/Home.astro", "layouts/List.astro", "layouts/Search.astro"}; !slices.Equal(names, want) {
		t.Errorf("it holds %q, want %q", names, want)
	}

	mark := filepath.Join(folder, "layouts", "Home.astro")
	if err := os.WriteFile(mark, []byte("mine now"), 0o644); err != nil {
		t.Fatal(err)
	}
	errs.Reset()
	if code := siteThemeNew(folder, &out, &errs); code != 1 || !strings.Contains(errs.String(), "is there already") {
		t.Errorf("over a folder that is there: %d, %q", code, errs.String())
	}
	if got, err := os.ReadFile(mark); err != nil || string(got) != "mine now" {
		t.Errorf("it was written over: %q, %v", got, err)
	}
	if code := siteThemeNew(filepath.Join(t.TempDir(), "no", "such"), &out, &errs); code != 1 {
		t.Error("a folder in none was made")
	}
}

// TestAStarterLeavesWhatIsSomebodys: the folder is filled by somebody while it is
// written. Nothing of theirs is deleted or written over.
func TestAStarterLeavesWhatIsSomebodys(t *testing.T) {
	for _, theirs := range []string{"README.md", "layouts/Home.astro"} {
		folder := filepath.Join(t.TempDir(), "mine")
		if err := os.MkdirAll(filepath.Dir(filepath.Join(folder, theirs)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, theirs), []byte("theirs"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fillStarter(folder); err == nil {
			t.Errorf("%s: it was written", theirs)
		}
		if got, err := os.ReadFile(filepath.Join(folder, theirs)); err != nil || string(got) != "theirs" {
			t.Errorf("%s holds %q now, %v", theirs, got, err)
		}
	}
	old := filepath.Join(t.TempDir(), "a")
	if err := errors.Join(writeNew(old, []byte("theirs")), writeNew(old, []byte("x"))); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a file that is there: %v", err)
	}
	if got, err := os.ReadFile(old); err != nil || string(got) != "theirs" {
		t.Errorf("it holds %q, %v", got, err)
	}
}
