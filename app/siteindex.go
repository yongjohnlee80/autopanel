package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// siteIndex is autopanel --site-index, in the site kit's container: the words of a
// site's public documents, for a search. It starts no Astro and reads no theme: no
// code but the kit's own runs in it. It writes one file.
func siteIndex(stderr io.Writer) int {
	if err := writeSearchIndex(defaultKitPaths()); err != nil {
		fmt.Fprintln(stderr, "autopanel --site-index:", err)
		return 1
	}
	return 0
}

func writeSearchIndex(p kitPaths) error {
	raw, err := os.ReadFile(filepath.Join(p.Content, "build.json"))
	if err != nil {
		return err
	}
	var in coresite.BuildInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	root, err := os.OpenRoot(p.Content)
	if err != nil {
		return err
	}
	defer root.Close()
	docs := make([]coresite.SearchDoc, 0, len(in.Docs))
	for _, d := range in.Docs {
		words, err := searchDoc(p, root, d)
		if err != nil {
			return fmt.Errorf("%s: %w", d.Path, err)
		}
		docs = append(docs, words)
	}
	out, err := fitIndex(in.Docs, docs, coresite.SearchIndexMax).JSON()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.Out, coresite.SearchIndexFile), out, 0o644)
}

// searchDoc is a document's words: those its page shows a reader. A document that
// runs its scripts is there by its title alone: its body is a program's.
func searchDoc(p kitPaths, root *os.Root, d coresite.InputDoc) (coresite.SearchDoc, error) {
	out := coresite.SearchDoc{Path: d.Path, Title: cutText(docTitle(d), 1<<10)}
	if d.Active {
		return out, nil
	}
	src, err := root.ReadFile(d.Source)
	if err != nil {
		return out, err
	}
	var body string
	if d.Format == coresite.HTML {
		page, _, err := coresite.CleanHTML(src)
		if err != nil {
			return out, err
		}
		body = string(page)
	} else if body, err = renderWords(d.Format, src, embedsOf(p, root, d)); err != nil {
		return out, err
	}
	node, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return out, err
	}
	w := words{}
	w.read(node)
	w.end()
	text := strings.Join(w.text, "\n")
	out.Text = cutText(text, coresite.SearchDocText)
	out.Cut = len(out.Text) < len(text)
	for _, h := range w.headings {
		if len(out.Headings) == 500 {
			break
		}
		out.Headings = append(out.Headings, cutText(h, 1<<10))
	}
	return out, nil
}

// docTitle is a document's title as its page has it (site/src/lib/input.ts).
func docTitle(d coresite.InputDoc) string {
	var meta struct {
		Title any `json:"title"`
	}
	if json.Unmarshal(d.Meta, &meta) == nil {
		if s, ok := meta.Title.(string); ok && len([]rune(s)) <= 300 {
			return s
		}
	}
	return d.Slug
}

// words are the text of a page, a line a block.
type words struct {
	text, headings []string
	line           strings.Builder
}

// The elements whose content is no words of the document's, and those that a line
// of it goes on through.
var (
	notWords = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Template: true, atom.Svg: true, atom.Head: true, atom.Iframe: true, atom.Noscript: true}
	inLine   = map[atom.Atom]bool{atom.A: true, atom.Abbr: true, atom.B: true, atom.Bdi: true, atom.Bdo: true, atom.Cite: true, atom.Code: true, atom.Del: true, atom.Dfn: true, atom.Em: true,
		atom.I: true, atom.Ins: true, atom.Kbd: true, atom.Mark: true, atom.Q: true, atom.S: true, atom.Samp: true, atom.Small: true, atom.Span: true, atom.Strong: true, atom.Sub: true,
		atom.Sup: true, atom.Time: true, atom.U: true, atom.Var: true, atom.Wbr: true}
	headings = map[atom.Atom]bool{atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true}
)

func (w *words) read(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		w.line.WriteString(n.Data)
		return
	case html.ElementNode:
		if notWords[n.DataAtom] || n.Namespace != "" || isDiagram(n) {
			return
		}
	}
	block := n.Type == html.ElementNode && !inLine[n.DataAtom]
	if block {
		w.end()
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.read(c)
	}
	if block {
		if line := w.end(); line != "" && headings[n.DataAtom] {
			w.headings = append(w.headings, line)
		}
	}
}

// end closes a line, its white space as one space each.
func (w *words) end() string {
	line := strings.Join(strings.Fields(w.line.String()), " ")
	w.line.Reset()
	if line != "" {
		w.text = append(w.text, line)
	}
	return line
}

// isDiagram: a diagram's or a chart's source, which its page draws and does not show.
func isDiagram(n *html.Node) bool {
	for _, a := range n.Attr {
		if a.Key == "class" && slices.ContainsFunc(strings.Fields(a.Val), func(c string) bool { return c == "mermaid" || c == "vega-lite" }) {
			return true
		}
	}
	return false
}

// cutText is at most max bytes of s, whole letters.
func cutText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// fitIndex is the index of docs within max bytes: the newest are kept when they do
// not all fit, by their date and then by the build's order.
func fitIndex(in []coresite.InputDoc, docs []coresite.SearchDoc, max int) coresite.SearchIndex {
	newest := make([]int, len(docs))
	dates := make([]string, len(docs))
	for i := range docs {
		newest[i] = i
		var meta struct {
			Date any `json:"date"`
		}
		_ = json.Unmarshal(in[i].Meta, &meta)
		dates[i], _ = meta.Date.(string)
	}
	slices.SortStableFunc(newest, func(a, b int) int { return strings.Compare(dates[b], dates[a]) })
	size := len(`{"docs":[],"left":1234567890}`)
	keep := make([]bool, len(docs))
	for _, i := range newest {
		one, err := json.Marshal(docs[i])
		if err != nil || size+len(one)+1 > max {
			continue // a smaller one may still fit
		}
		size += len(one) + 1
		keep[i] = true
	}
	var x coresite.SearchIndex
	for i, d := range docs {
		if keep[i] {
			x.Docs = append(x.Docs, d)
		} else {
			x.Left++
		}
	}
	return x
}
