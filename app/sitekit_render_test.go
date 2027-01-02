package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

const renderDoc = "# Install\n\nRun `make`, then see [the guide](../guide/) and [the source](https://example.org/x).\n\n" +
	"[a trap](javascript:alert(1)) and [another](data:text/html,x) and [a third](//evil.example.net/)\n\n" +
	"<script>alert(1)</script> and <img src=x onerror=alert(1)>\n\n" +
	"- [x] done\n- [ ] not yet\n\n" +
	"| a | b |\n|---|---|\n| 1 | 2 |\n\n" +
	"```go\nfunc main() {}\n```\n\n" +
	"![the flow](img/flow.png)\n\n" +
	"```vega-lite\n{\"data\":{\"values\":[{\"a\":\"x\",\"b\":1},{\"a\":\"y\",\"b\":3}]},\"mark\":\"bar\",\"encoding\":{\"x\":{\"field\":\"a\",\"type\":\"nominal\"},\"y\":{\"field\":\"b\",\"type\":\"quantitative\"}}}\n```\n"

// renderKit writes a build's input of one document and renders it.
func renderKit(t *testing.T, source string) (string, error) {
	t.Helper()
	base := t.TempDir()
	p := kitPaths{Content: filepath.Join(base, "input"), Fragments: filepath.Join(base, "fragments")}
	dir := filepath.Join(p.Content, "docs", "1")
	if err := os.MkdirAll(filepath.Join(dir, "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.md"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "img", "flow.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644)
	in := coresite.BuildInput{Build: 1, Host: "blog.example.com", Docs: []coresite.InputDoc{{Slug: "install", Path: "guides/install", Folder: "guides",
		Format: coresite.Markdown, Source: "docs/1/index.md", Dir: "docs/1", Page: "guides/install/index.html"}}}
	raw, _ := json.Marshal(in)
	if err := os.WriteFile(filepath.Join(p.Content, "build.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renderFragments(p); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(p.Fragments, "guides", "install.html"))
	return string(b), err
}

// TestTheBodyIsRenderedAndPassesTheCheck: Markdown becomes markup, with a
// chart as inline SVG; no script and no link of a kind the site refuses
// survives; and the page around it passes the core's output check.
func TestTheBodyIsRenderedAndPassesTheCheck(t *testing.T) {
	body, err := renderKit(t, renderDoc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<h1", "Install</h1>", "<code>make</code>", `href="../guide/"`, `href="https://example.org/x"`,
		"<table", `type="checkbox"`, `src="img/flow.png"`, "<svg", "&lt;script&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lacks %q", want)
		}
	}
	for _, bad := range []string{"<script", "javascript:", "data:text", "//evil.example.net", "<img src=x", `<img src="x"`} {
		if strings.Contains(body, bad) {
			t.Errorf("the body holds %q", bad)
		}
	}
	out := t.TempDir()
	page := "<!DOCTYPE html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>Install</title></head><body>" + body + "</body></html>\n"
	if err := os.MkdirAll(filepath.Join(out, "guides", "install", "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(out, "guides", "install", "index.html"), []byte(page), 0o644)
	_ = os.WriteFile(filepath.Join(out, "guides", "install", "img", "flow.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644)
	if _, err := coresite.CheckOutput(out, coresite.CheckOptions{MaxBytes: 64 << 20}); err != nil {
		t.Fatalf("the rendered page fails the output check: %v", err)
	}
}

// TestTheRendersBounds: too many diagrams, or one too large, refuse the
// build, which says which document.
func TestTheRendersBounds(t *testing.T) {
	if _, err := renderKit(t, strings.Repeat("```mermaid\ngraph TD; A-->B\n```\n\n", maxDiagrams+1)); err == nil || !strings.Contains(err.Error(), "guides/install") {
		t.Fatalf("too many diagrams: %v", err)
	}
	if _, err := renderKit(t, "```mermaid\ngraph TD;\n"+strings.Repeat("A-->B\n", maxDiagramSource/6+1)+"```\n"); err == nil {
		t.Fatal("a diagram over its bound was rendered")
	}
	if _, err := chartSVG(make([]byte, maxChartSpec+1), renderTheme); err == nil {
		t.Fatal("a chart spec over its bound was drawn")
	}
}

func TestTheSitesLinkRule(t *testing.T) {
	for href, want := range map[string]bool{
		"#top": true, "img/a.png": true, "../guide/": true, "/blog/": true, "https://example.org/": true, "http://example.org": true,
		"mailto:a@example.org": true, "javascript:alert(1)": false, "JavaScript:alert(1)": false, "data:image/png;base64,x": false,
		"//evil.example.net/x": false, "vbscript:x": false, "file:///etc/passwd": false, "a\\b": false, "": false, "a\x00b": false, " javascript:x": false, "java\tscript:x": false, "a b": false, "\x7f": false,
	} {
		if _, ok := siteLink(href); ok != want {
			t.Errorf("siteLink(%q) = %v", href, ok)
		}
	}
}

// TestAnActiveHTMLDocumentIsAFrameOnTheContentHost: its body is a frame of
// the content host that allows scripts and not the site's origin; its source
// is put under the active directory byte for byte; and without a content
// host it is refused.
func TestAnActiveHTMLDocumentIsAFrameOnTheContentHost(t *testing.T) {
	base := t.TempDir()
	p := kitPaths{Content: filepath.Join(base, "input"), Fragments: filepath.Join(base, "fragments"), Out: filepath.Join(base, "out")}
	dir := filepath.Join(p.Content, "docs", "1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const src = `<html><head><title>Calc</title></head><body><script>document.body.textContent = 1 + 1</script></body></html>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	in := coresite.BuildInput{Build: 1, Host: "blog.example.com", ContentHost: "content.example.com", Docs: []coresite.InputDoc{{Slug: "calc", Path: "tools/calc", Folder: "tools",
		Format: coresite.HTML, Active: true, Source: "docs/1/index.html", Dir: "docs/1", Page: "tools/calc/index.html"}}}
	write := func() {
		raw, _ := json.Marshal(in)
		if err := os.WriteFile(filepath.Join(p.Content, "build.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if err := renderFragments(p); err != nil {
		t.Fatal(err)
	}
	frag, err := os.ReadFile(filepath.Join(p.Fragments, "tools", "calc.html"))
	const want = `<iframe class="doc-frame" src="https://content.example.com/tools/calc/" sandbox="allow-scripts" title="Calc" loading="lazy"></iframe>` + "\n"
	if err != nil || string(frag) != want {
		t.Fatalf("the body: %q, %v", frag, err)
	}
	page := filepath.Join(p.Out, "tools", "calc", "index.html")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>T</title></head><body>`+string(frag)+`</body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyActive(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(p.Out, coresite.ActiveDir, "tools", "calc", "index.html"))
	if err != nil || string(got) != src {
		t.Fatalf("the active document: %q, %v", got, err)
	}
	sum := sha256.Sum256([]byte(src))
	opt := coresite.CheckOptions{ContentHost: "content.example.com", Active: map[string]string{"tools/calc": hex.EncodeToString(sum[:])}}
	if _, err := coresite.CheckOutput(p.Out, opt); err != nil {
		t.Fatalf("the output check: %v", err)
	}

	in.ContentHost = ""
	write()
	if err := renderFragments(p); err == nil || !strings.Contains(err.Error(), "content host") {
		t.Fatalf("an active document with no content host: %v", err)
	}
}

// TestAnHTMLDocumentIsAFrameOfItsInertCopy: the body of an .html document is
// a frame that allows nothing; its copy, cleaned, is put beside the page; and
// the two pass the core's output check together.
func TestAnHTMLDocumentIsAFrameOfItsInertCopy(t *testing.T) {
	base := t.TempDir()
	p := kitPaths{Content: filepath.Join(base, "input"), Fragments: filepath.Join(base, "fragments"), Out: filepath.Join(base, "out")}
	dir := filepath.Join(p.Content, "docs", "1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `<html><head><title>Q3 "report" <b></title><style>h1{color:teal}</style><script>alert(1)</script></head>` +
		`<body><h1 onclick="alert(2)">Q3</h1><a href="https://example.com/">out</a><img src="chart.png"></body></html>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	in := coresite.BuildInput{Build: 1, Host: "blog.example.com", Docs: []coresite.InputDoc{{Slug: "q3", Path: "reports/q3", Folder: "reports",
		Format: coresite.HTML, Source: "docs/1/index.html", Dir: "docs/1", Page: "reports/q3/index.html"}}}
	raw, _ := json.Marshal(in)
	if err := os.WriteFile(filepath.Join(p.Content, "build.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renderFragments(p); err != nil {
		t.Fatal(err)
	}
	frag, err := os.ReadFile(filepath.Join(p.Fragments, "reports", "q3.html"))
	if err != nil {
		t.Fatal(err)
	}
	const want = `<iframe class="doc-frame" src="_doc.html" sandbox="" title="Q3 &#34;report&#34; &lt;b&gt;" loading="lazy"></iframe>` + "\n"
	if string(frag) != want {
		t.Fatalf("the body:\n%s\nwant:\n%s", frag, want)
	}

	// Astro's part, stood in for: the page that holds the fragment.
	page := filepath.Join(p.Out, "reports", "q3", "index.html")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>T</title></head><body>`+string(frag)+`</body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Out, "reports", "q3", "chart.png"), []byte("\x89PNG\r\n\x1a\nrest"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyInert(p); err != nil {
		t.Fatal(err)
	}
	inert, err := os.ReadFile(filepath.Join(p.Out, "reports", "q3", "_doc.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"script", "alert", "onclick", `href="https`} {
		if strings.Contains(string(inert), gone) {
			t.Errorf("the copy holds %q: %s", gone, inert)
		}
	}
	if !strings.Contains(string(inert), "<h1>Q3</h1>") || !strings.Contains(string(inert), "<style>h1{color:teal}</style>") {
		t.Errorf("the copy: %s", inert)
	}
	if _, err := coresite.CheckOutput(p.Out, coresite.CheckOptions{}); err != nil {
		t.Fatalf("the output check: %v", err)
	}

	// A build with no .html document has nothing to copy.
	if err := copyInert(kitPaths{Fragments: t.TempDir(), Out: p.Out}); err != nil {
		t.Fatal(err)
	}
}

// TestAThemesImagesAndFontsAreServed: they are in the output as they were, and
// of the rest of a theme nothing is. A build with no theme has no such folder.
func TestAThemesImagesAndFontsAreServed(t *testing.T) {
	base := t.TempDir()
	p := kitPaths{Project: filepath.Join(base, "site"), Out: filepath.Join(base, "out")}
	if err := os.MkdirAll(p.Out, 0o755); err != nil {
		t.Fatal(err)
	}
	served := filepath.Join(p.Out, coresite.ThemeDir)
	if err := copyThemeAssets(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(served); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("with no theme: %v", err)
	}
	theme := filepath.Join(p.Project, "src", "theme")
	for name, body := range map[string]string{
		"assets/mark.png": "\x89PNG\r\n\x1a\nmark", "assets/text.woff2": "wOF2text",
		"assets/notes.json": "{}", "assets/page.astro": "<p>", "assets/deep/other.png": "\x89PNG\r\n\x1a\n", "layouts/Home.astro": "<p>",
	} {
		to := filepath.Join(theme, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("text.woff2", filepath.Join(theme, "assets", "link.woff2")); err != nil {
		t.Fatal(err)
	}
	if err := copyThemeAssets(p); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	entries, err := os.ReadDir(served)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(served, e.Name()))
		got[e.Name()] = string(b)
	}
	if want := (map[string]string{"mark.png": "\x89PNG\r\n\x1a\nmark", "text.woff2": "wOF2text"}); !maps.Equal(got, want) {
		t.Errorf("served: %q; want %q", got, want)
	}

	// a link where the folder should be, to one outside the theme or in it
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "theirs.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(served)
	if err := os.Rename(filepath.Join(theme, "assets"), filepath.Join(theme, "pictures")); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{outside, "pictures"} {
		_ = os.Remove(filepath.Join(theme, "assets"))
		if err := os.Symlink(to, filepath.Join(theme, "assets")); err != nil {
			t.Fatal(err)
		}
		if err := copyThemeAssets(p); err == nil {
			t.Errorf("assets is a link to %s, and was read", to)
		}
		if _, err := os.Stat(served); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("assets is a link to %s: %v", to, err)
		}
	}
}

// TestTheKitsScriptsAreTheBinarys: what --site-build writes is what the core
// checks a build against, and a page that loads them, as the core read it to
// draw a diagram, passes; on any other page they are refused.
func TestTheKitsScriptsAreTheBinarys(t *testing.T) {
	base := t.TempDir()
	p := kitPaths{Fragments: filepath.Join(base, "fragments"), Out: filepath.Join(base, "out")}
	if err := os.MkdirAll(p.Out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeKitIndex(p); err != nil {
		t.Fatal(err)
	}
	if err := writeKitScripts(p); err != nil {
		t.Fatal(err)
	}
	var idx struct {
		Scripts      []struct{ Path, Integrity string }
		MermaidTheme string
	}
	raw, _ := os.ReadFile(filepath.Join(p.Fragments, "_kit.json"))
	if err := json.Unmarshal(raw, &idx); err != nil || len(idx.Scripts) != 2 || idx.MermaidTheme != "default" {
		t.Fatalf("the index: %s %v", raw, err)
	}
	tags := ""
	for i, k := range KitScripts() {
		if idx.Scripts[i].Path != k.Path || idx.Scripts[i].Integrity != k.Integrity {
			t.Fatalf("the index and the core disagree: %+v %+v", idx.Scripts[i], k)
		}
		body, err := os.ReadFile(filepath.Join(p.Out, filepath.FromSlash(strings.TrimPrefix(k.Path, "/"))))
		if err != nil || sri(string(body)) != k.Integrity {
			t.Fatalf("%s: written %d bytes, %v", k.Path, len(body), err)
		}
		tags += `<script src="` + k.Path + `" integrity="` + k.Integrity + `" defer></script>`
	}
	if !strings.HasPrefix(KitScripts()[0].Path, "/_kit/mermaid.") {
		t.Fatalf("the first script: %s", KitScripts()[0].Path)
	}
	page := "<!DOCTYPE html>\n<html lang=\"en\" data-mermaid=\"default\"><head><meta charset=\"utf-8\"><title>D</title>" + tags +
		"</head><body><pre class=\"mermaid\">graph TD; A--&gt;B</pre></body></html>\n"
	if err := os.MkdirAll(filepath.Join(p.Out, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(p.Out, "d", "index.html"), []byte(page), 0o644)
	opts := coresite.CheckOptions{MaxBytes: 64 << 20, KitScripts: KitScripts(), Mermaid: func(pg string) bool { return pg == "d/index.html" }}
	if _, err := coresite.CheckOutput(p.Out, opts); err != nil {
		t.Fatalf("a page that draws a diagram: %v", err)
	}
	opts.Mermaid = func(string) bool { return false }
	if _, err := coresite.CheckOutput(p.Out, opts); err == nil {
		t.Fatal("the scripts on a page the core did not read as drawing a diagram")
	}
}

// TestTheSearchsScriptIsWrittenForASiteThatHasASearch, byte for byte as the core checks it; a held
// document's build, or a site with nothing public, has none.
func TestTheSearchsScriptIsWrittenForASiteThatHasASearch(t *testing.T) {
	for input, want := range map[string]bool{`{"search":"_search"}`: true, `{"held":true}`: false} {
		p := kitPaths{Content: t.TempDir(), Out: t.TempDir()}
		if err := writeSearchScript(p); err == nil {
			t.Error("a build with no input had its script written")
		}
		if err := os.WriteFile(filepath.Join(p.Content, "build.json"), []byte(input), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(p.Out, "_kit"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeSearchScript(p); err != nil {
			t.Fatal(err)
		}
		k := SearchScript()
		body, err := os.ReadFile(filepath.Join(p.Out, filepath.FromSlash(strings.TrimPrefix(k.Path, "/"))))
		if got := err == nil && sri(string(body)) == k.Integrity; got != want {
			t.Errorf("%s: the script is there as the core knows it: %v, want %v (%v)", input, got, want, err)
		}
	}
}
