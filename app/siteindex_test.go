package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// indexOf runs --site-index's work on docs, by their source's name.
func indexOf(t *testing.T, docs []coresite.InputDoc, files map[string]string) coresite.SearchIndex {
	t.Helper()
	p := kitPaths{Content: t.TempDir(), Out: t.TempDir()}
	raw, err := json.Marshal(coresite.BuildInput{Host: "blog.example.com", Docs: docs})
	if err != nil {
		t.Fatal(err)
	}
	files["build.json"] = string(raw)
	for name, data := range files {
		to := filepath.Join(p.Content, name)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSearchIndex(p); err != nil {
		t.Fatal(err)
	}
	checked, err := coresite.CheckIndex(p.Out, docs) // as the core does
	if err != nil {
		t.Fatal(err)
	}
	var x coresite.SearchIndex
	if err := json.Unmarshal(checked, &x); err != nil {
		t.Fatal(err)
	}
	return x
}

// TestADocumentsWords, for each format a site takes: what its page shows a reader,
// a line a block, and no markup, no diagram's source and no script.
func TestADocumentsWords(t *testing.T) {
	doc := func(slug, format, source string) coresite.InputDoc {
		return coresite.InputDoc{Slug: slug, Path: slug, Format: format, Source: "docs/" + slug + "/" + source, Dir: "docs/" + slug, Page: slug + "/index.html"}
	}
	md := doc("notes", coresite.Markdown, "index.md")
	md.Meta = json.RawMessage(`{"title":"My <notes>"}`)
	active := doc("game", coresite.HTML, "index.html")
	active.Active = true
	x := indexOf(t, []coresite.InputDoc{md, doc("book", coresite.XMD, "index.x.md"), doc("page", coresite.HTML, "index.html"), active}, map[string]string{
		"docs/notes/index.md":  "---\ntitle: My <notes>\n---\n# First *part*\n\nSome **bold** words, `code()` and a [link](/book/).\n\n## Second\n\n- an item\n- <b>raw</b>\n\n| head | two |\n|---|---|\n| cell | 2 |\n\n```go\nfunc main() {}\n```\n\n```mermaid\ngraph TD; hidden-->too\n```\n\n![numbers](data.csv)\n",
		"docs/notes/data.csv":  "town,people\nOslo,7\n",
		"docs/book/index.x.md": "# A book\n\nIts words.\n",
		"docs/page/index.html": "<!doctype html><title>t</title><style>.hidden{}</style><h2>An inert page</h2><p>read <i>me</i></p><script>hidden()</script>",
		"docs/game/index.html": "<h1>hidden</h1><script>play()</script>",
	})
	if len(x.Docs) != 4 {
		t.Fatalf("%+v", x)
	}
	notes := x.Docs[0]
	if notes.Title != "My <notes>" || !slices.Equal(notes.Headings, []string{"First part", "Second"}) {
		t.Errorf("title %q, headings %q", notes.Title, notes.Headings)
	}
	for _, line := range []string{"First part", "Some bold words, code() and a link.", "an item", "<b>raw</b>", "head", "cell", "func main() {}", "Oslo"} {
		if !slices.Contains(strings.Split(notes.Text, "\n"), line) {
			t.Errorf("no line %q in %q", line, notes.Text)
		}
	}
	if x.Docs[1].Text != "A book\nIts words." || x.Docs[1].Title != "book" {
		t.Errorf("the xmd: %+v", x.Docs[1])
	}
	if got := x.Docs[2]; got.Text != "An inert page\nread me" || !slices.Equal(got.Headings, []string{"An inert page"}) {
		t.Errorf("the html: %+v", got)
	}
	if got := x.Docs[3]; got.Title != "game" || got.Text != "" || got.Headings != nil {
		t.Errorf("one that runs its scripts: %+v", got)
	}
	all, _ := x.JSON()
	if strings.Contains(string(all), "hidden") {
		t.Errorf("it holds what no page shows: %s", all)
	}
}

// TestAnIndexWithinItsBound: a long document is cut at a whole letter and says so,
// and when they do not all fit the newest are kept, in the build's order.
func TestAnIndexWithinItsBound(t *testing.T) {
	var docs []coresite.InputDoc
	files := map[string]string{}
	for i := range 80 {
		slug := fmt.Sprintf("d%02d", i)
		docs = append(docs, coresite.InputDoc{Slug: slug, Path: slug, Format: coresite.Markdown, Source: "docs/" + slug + ".md", Meta: json.RawMessage(fmt.Sprintf(`{"date":"2026-%02d-%02d"}`, i%12+1, i%28+1))})
		files["docs/"+slug+".md"] = strings.Repeat("é", coresite.SearchDocText)
	}
	x := indexOf(t, docs, files)
	if x.Left == 0 || x.Left+len(x.Docs) != 80 {
		t.Fatalf("%d in it, %d left out", len(x.Docs), x.Left)
	}
	kept := map[string]bool{}
	for i, d := range x.Docs {
		kept[d.Path] = true
		if !d.Cut || len(d.Text) != coresite.SearchDocText || strings.Trim(d.Text, "é") != "" {
			t.Fatalf("%s: cut %v, %d bytes", d.Path, d.Cut, len(d.Text))
		}
		if i > 0 && x.Docs[i-1].Path > d.Path {
			t.Errorf("%s comes after %s", d.Path, x.Docs[i-1].Path)
		}
	}
	date := func(d coresite.InputDoc) string {
		var m struct{ Date string }
		_ = json.Unmarshal(d.Meta, &m)
		return m.Date
	}
	oldestKept, newestLeft := "9", ""
	for _, d := range docs {
		if kept[d.Path] {
			oldestKept = min(oldestKept, date(d))
		} else {
			newestLeft = max(newestLeft, date(d))
		}
	}
	if newestLeft > oldestKept {
		t.Errorf("one of %s is left out, and one of %s is kept", newestLeft, oldestKept)
	}
}
