package site_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/site"
)

// TestTheIndexHoldsPublicDocumentsAlone: its job is given the public documents and
// no theme, and what it wrote is put into the pages by the core. Of a document that
// is not public there is nothing in it, though public ones link to it.
func TestTheIndexHoldsPublicDocumentsAlone(t *testing.T) {
	f := buildSetup(t)
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err == nil && len(f.pipe.indexed) != 0 {
		t.Error("a site with no public document has an index")
	}
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); err != nil {
		t.Fatal(err)
	}
	f.put(t, "diary", "private", "# Diary of a secret")
	f.put(t, "house", "internal", "# House rules inside")
	f.put(t, "hello", "public", "# Hello\n\n[my diary](/diary/)")
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.pipe.indexed) != 1 {
		t.Fatalf("%d jobs made an index", len(f.pipe.indexed))
	}
	for name, data := range f.pipe.indexed[0] {
		if strings.HasPrefix(name, "theme/") || strings.Contains(data, "Diary of a secret") || strings.Contains(data, "House rules") {
			t.Errorf("the index's job was given %s", name)
		}
	}
	var idx site.SearchIndex
	if err := json.Unmarshal([]byte(f.pipe.placed[site.SearchIndexPath]), &idx); err != nil || len(idx.Docs) != 1 || idx.Docs[0].Path != "hello" || idx.Left != 0 {
		t.Fatalf("the index: %q, %v", f.pipe.placed, err)
	}
}

// TestABadIndexPublishesNothing: what its job wrote is no index, or names what is no
// public document; and a build of the pages writes to its place. The live pages
// stay.
func TestABadIndexPublishesNothing(t *testing.T) {
	f := buildSetup(t)
	f.put(t, "hello", "public", "# Hello")
	f.pipe.index = func(out string) error {
		return os.WriteFile(filepath.Join(out, site.SearchIndexFile), []byte(`{"docs":[{"path":"diary","title":"d"}],"left":1}`), 0o644)
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err == nil || !strings.Contains(err.Error(), `"diary" is no public document`) || len(f.pipe.published) != 0 {
		t.Fatalf("an index of another document: %v, %d published", err, len(f.pipe.published))
	}
	f.pipe.index = nil
	f.pipe.theme = func(content, out string) error {
		if err := kit(content, out); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, site.SearchIndexPath), []byte(`{"docs":[{"path":"hello","title":"Hello"}]}`), 0o644)
	}
	f.put(t, "hello", "public", "# Hello again")
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); !errors.Is(err, site.ErrOutput) || !strings.Contains(err.Error(), site.SearchIndexPath) || len(f.pipe.published) != 0 {
		t.Fatalf("a build that writes an index: %v, %d published", err, len(f.pipe.published))
	}
}

func TestWhatIsNoIndex(t *testing.T) {
	docs := []site.InputDoc{{Path: "hello"}, {Path: "guides/one"}}
	write := func(t *testing.T, files map[string]string) string {
		dir := t.TempDir()
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	const good = `{"docs":[{"path":"guides/one","title":"<b>One</b>","headings":["A"],"text":"words"},{"path":"hello","title":"Hello"}]}`
	got, err := site.CheckIndex(write(t, map[string]string{site.SearchIndexFile: good}), docs)
	if err != nil || strings.ContainsAny(string(got), "<>&") || !strings.Contains(string(got), `\u003cb\u003eOne`) {
		t.Fatalf("a good one: %s, %v", got, err)
	}
	if _, err := site.CheckIndex(write(t, map[string]string{site.SearchIndexFile: `{"docs":[{"path":"hello","title":"h"}],"left":1}`}), docs); err != nil {
		t.Errorf("one that leaves a document out and says so: %v", err)
	}
	long := strings.Repeat("a", site.SearchDocText+1)
	for what, files := range map[string]map[string]string{
		"none":                   {},
		"another file beside it": {site.SearchIndexFile: good, "index.html": "x"},
		"no JSON":                {site.SearchIndexFile: "words"},
		"another shape":          {site.SearchIndexFile: `{"docs":[{"path":"hello","title":"h","html":"<b>"}],"left":1}`},
		"two of them":            {site.SearchIndexFile: good + good},
		"a page that is none":    {site.SearchIndexFile: `{"docs":[{"path":"","title":"home"}],"left":2}`},
		"a document twice":       {site.SearchIndexFile: `{"docs":[{"path":"hello","title":"h"},{"path":"hello","title":"h"}]}`},
		"one left out unsaid":    {site.SearchIndexFile: `{"docs":[{"path":"hello","title":"h"}]}`},
		"too many words":         {site.SearchIndexFile: `{"docs":[{"path":"hello","title":"h","text":"` + long + `"}],"left":1}`},
		"too large":              {site.SearchIndexFile: good + strings.Repeat(" ", site.SearchIndexMax)},
	} {
		if _, err := site.CheckIndex(write(t, files), docs); !errors.Is(err, site.ErrOutput) {
			t.Errorf("%s: %v", what, err)
		}
	}
	dir := t.TempDir()
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, site.SearchIndexFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := site.CheckIndex(dir, docs); !errors.Is(err, site.ErrOutput) {
		t.Errorf("a link: %v", err)
	}
}
