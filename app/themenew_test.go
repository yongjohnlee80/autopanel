//go:build linux

package app

import (
	"bytes"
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
	if want := []string{"layouts/Article.astro", "layouts/Home.astro", "layouts/List.astro"}; !slices.Equal(names, want) {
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

// TestAStarterThatCannotEndDeletesNothing: the folder is taken over while it is
// written. What is in it stays, and the error says that it is not whole.
func TestAStarterThatCannotEndDeletesNothing(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "mine")
	if err := os.MkdirAll(filepath.Join(folder, "layouts", "Home.astro"), 0o755); err != nil { // no file can be written there
		t.Fatal(err)
	}
	if err := fillStarter(folder); err == nil {
		t.Fatal("it was written")
	}
	if _, err := os.Stat(filepath.Join(folder, "layouts", "Home.astro")); err != nil {
		t.Errorf("what was there is gone: %v", err)
	}
}
