package app

import (
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/text/width"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// A document's links: which documents of this build it links to, and which link to
// it. Only a build's own documents can be named here: of any other the build was told
// nothing, so a link to one is in no list, and is on the page as its author wrote it.

const (
	linksFile  = "_links.json" // beside the fragments: no document's path begins with "_"
	linksShown = 100           // of each list; the rest are counted
	linksDrawn = 12            // on each side of the picture; the rest are in the lists
)

// docLinks are one document's, by path, in the build's order.
type docLinks struct {
	Links         []string `json:"links,omitempty"`
	LinksMore     int      `json:"linksMore,omitempty"`
	Backlinks     []string `json:"backlinks,omitempty"`
	BacklinksMore int      `json:"backlinksMore,omitempty"`
	Picture       string   `json:"picture,omitempty"`
}

// linkNotes are the links seen while the documents are rendered.
type linkNotes struct {
	in   coresite.BuildInput
	at   map[string]int // a document's place in the build, by its path
	from []map[int]bool // the documents that each links to
}

func newLinkNotes(in coresite.BuildInput) *linkNotes {
	n := &linkNotes{in: in, at: map[string]int{}, from: make([]map[int]bool, len(in.Docs))}
	for i, d := range in.Docs {
		n.at[d.Path] = i
		n.from[i] = map[int]bool{}
	}
	return n
}

// note reads a document's rendered body: the links its page has, each resolved
// against the page's own address.
func (n *linkNotes) note(doc int, body string) {
	page := &url.URL{Scheme: "https", Host: n.in.Host, Path: "/" + n.in.Docs[doc].Path + "/"}
	z := xhtml.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
		default:
			continue
		}
		t := z.Token()
		if t.Data != "a" {
			continue
		}
		for _, a := range t.Attr {
			if a.Key != "href" {
				continue
			}
			to, err := page.Parse(a.Val)
			if err != nil || to.Scheme != "https" || !strings.EqualFold(to.Host, n.in.Host) || to.User != nil {
				break
			}
			path := strings.TrimSuffix(strings.TrimPrefix(to.Path, "/"), "/")
			if i, ok := n.at[path]; ok && i != doc {
				n.from[doc][i] = true
			}
			break
		}
	}
}

// lists are each document's links, those of a document with none left out.
func (n *linkNotes) lists() map[string]docLinks {
	to, back := make([][]int, len(n.from)), make([][]int, len(n.from))
	for i := range n.from {
		to[i] = slices.Sorted(maps.Keys(n.from[i])) // the build's order
		for _, j := range to[i] {
			back[j] = append(back[j], i)
		}
	}
	out := map[string]docLinks{}
	for i, d := range n.in.Docs {
		if len(to[i])+len(back[i]) == 0 {
			continue
		}
		l := docLinks{Picture: n.picture(i, to[i], back[i])}
		l.Links, l.LinksMore = n.paths(to[i])
		l.Backlinks, l.BacklinksMore = n.paths(back[i])
		out[d.Path] = l
	}
	return out
}

func (n *linkNotes) paths(docs []int) (shown []string, more int) {
	if len(docs) > linksShown {
		docs, more = docs[:linksShown], len(docs)-linksShown
	}
	for _, i := range docs {
		shown = append(shown, n.in.Docs[i].Path)
	}
	return shown, more
}

func (n *linkNotes) write(p kitPaths) error {
	b, err := json.Marshal(n.lists())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.Fragments, linksFile), b, 0o644)
}

// picture draws a document between the pages that link to it, on the left, and those
// it links to, on the right: circles, lines and text, in the page's own colour.
func (n *linkNotes) picture(doc int, to, back []int) string {
	const (
		wide, top, row       = 640, 40, 24
		left, middle, right  = 215, 320, 425
		labelSize, labelWide = 13, 26
	)
	to, back = to[:min(len(to), linksDrawn)], back[:min(len(back), linksDrawn)]
	rows := max(len(to), len(back))
	high := top + rows*row
	cy := top + rows*row/2
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" font-size="%d" fill="currentColor">`, wide, high, wide, high, labelSize)
	side := func(docs []int, x, text int, anchor string) {
		for i, d := range docs {
			y := cy - len(docs)*row/2 + i*row + row/2
			fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="currentColor" stroke-opacity="0.35"/>`, middle, cy, x, y)
			fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="4"/>`, x, y)
			fmt.Fprintf(&b, `<text x="%d" y="%d" text-anchor="%s" dominant-baseline="central">%s</text>`, text, y, anchor, label(docTitle(n.in.Docs[d]), labelWide))
		}
	}
	side(back, left, left-10, "end")
	side(to, right, right+10, "start")
	fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="7"/>`, middle, cy)
	fmt.Fprintf(&b, `<text x="%d" y="16" text-anchor="middle" font-weight="bold">%s</text></svg>`, middle, label(docTitle(n.in.Docs[doc]), 2*labelWide))
	return b.String()
}

// label is a title as the picture has it: one line, cut at a width in which a letter
// of Korean, Chinese or Japanese counts as two, and escaped.
func label(title string, most int) string {
	title = strings.Join(strings.Fields(title), " ")
	wide, cut, room := 0, 0, true // room for the mark
	for i, r := range title {
		if room {
			cut = i
		}
		w := 1
		if k := width.LookupRune(r).Kind(); k == width.EastAsianWide || k == width.EastAsianFullwidth {
			w = 2
		}
		if wide += w; wide > most {
			return html.EscapeString(strings.TrimSpace(title[:cut])) + "…"
		}
		room = wide < most
	}
	return html.EscapeString(title)
}
