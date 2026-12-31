package site

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"golang.org/x/net/html"
)

// A STRANGER'S HTML — a mail message's, shown in a frame of the mail page. It
// keeps what CleanHTML keeps, by the same lists, but for three things:
//
//   - no image is kept, only its alternative text: nothing is fetched by
//     itself, from outside or from this host;
//   - a style that names any address is not kept, a path of this host included;
//   - a link to an http, https or mailto address keeps it, and opens a tab of
//     its own that knows neither its opener nor where it came from. Any other
//     address but a place in the message is dropped.
//
// It reads the message token by token and builds no tree. A tree is not
// bounded by its source: a parser opens every formatting element that was left
// open again in each block that follows, so 40 KB of such HTML is hundreds of
// megabytes of nodes. Here each token is written once or not at all. What
// comes out is balanced, and holds elements of the list alone, so a browser
// has nothing to mend that would make something else of it.

// maxCleanMail is the most a cleaned message may be: escaping and closing make
// some of it longer than it came.
const maxCleanMail = 5 << 19 // 2.5 MiB

var errCleanMail = errors.New("site: the message is too large once it is clean")

// mailVoid are kept elements that hold nothing.
var mailVoid = map[string]bool{"br": true, "hr": true, "wbr": true, "col": true}

// dropAlone are dropped elements that hold nothing, or whose end a page may
// leave out: the tag goes, and what follows is the message's.
var dropAlone = map[string]bool{"input": true, "link": true, "meta": true, "base": true, "embed": true, "frame": true, "param": true, "source": true,
	"track": true, "area": true, "option": true, "optgroup": true}

// The shape of the copy — it is written so that a browser's parser makes of it
// the elements its tags say and no other. What that parser would close by
// itself is closed here first, and the parts of a table it would add are
// written. Nothing is left open for it to open again in what follows.

// closesP are elements before which an open paragraph ends.
var closesP = set("address article aside blockquote details div dl dt dd figcaption figure footer h1 h2 h3 h4 h5 h6 header hr li main nav ol p pre section summary table ul")

// special are elements an item of a list does not reach through to the item
// before it; address, div and p it does.
var special = set("article aside blockquote caption colgroup dd details dl dt figcaption figure footer h1 h2 h3 h4 h5 h6 header li main nav ol pre section summary table tbody td tfoot th thead tr ul")

// cell are elements that hold a table's contents: what is in one is closed
// with it, and nothing in it closes what is around it.
var cell = set("td th caption")

var (
	tablePart = set("caption colgroup col tbody thead tfoot tr td th")
	tableOnly = set("table tbody thead tfoot tr colgroup") // elements that hold parts of a table and nothing else
	sections  = set("tbody thead tfoot")
	headings  = set("h1 h2 h3 h4 h5 h6")
	implied   = set("dd dt li p rp rt")
)

func set(names string) map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(names) {
		m[n] = true
	}
	return m
}

// copied is the body as it is written: its text, and the elements open in it,
// outermost first.
type copied struct {
	strings.Builder
	open []string
}

func (c *copied) top() string {
	if len(c.open) == 0 {
		return ""
	}
	return c.open[len(c.open)-1]
}

// closeTo closes elements until n are open.
func (c *copied) closeTo(n int) {
	for len(c.open) > n {
		c.WriteString("</" + c.top() + ">")
		c.open = c.open[:len(c.open)-1]
	}
}

// find is where the innermost open element is of which is says yes, looking no
// further than one of which stop does; -1 for none.
func (c *copied) find(is, stop func(name string) bool) int {
	for i := len(c.open) - 1; i >= 0; i-- {
		if is(c.open[i]) {
			return i
		}
		if stop(c.open[i]) {
			break
		}
	}
	return -1
}

func named(n string) func(string) bool          { return func(o string) bool { return o == n } }
func among(m map[string]bool) func(string) bool { return func(o string) bool { return m[o] } }
func none(string) bool                          { return false }
func edge(o string) bool                        { return cell[o] || o == "table" }
func (c *copied) closeOne(is, stop func(string) bool) {
	if i := c.find(is, stop); i >= 0 {
		c.closeTo(i)
	}
}

// begin writes the start of a kept element, and whatever must end or begin
// before it.
func (c *copied) begin(name, attrs string) {
	if len(c.open) >= maxCleanDepth && !mailVoid[name] {
		return // what it holds is kept
	}
	table := c.find(named("table"), none)
	switch {
	case tablePart[name]:
		if table < 0 || !c.part(name, table) {
			return
		}
	case tableOnly[c.top()]:
		// In a table and in no cell of it. Another table takes its place; any
		// other element's tag goes.
		if name != "table" {
			return
		}
		c.closeTo(table)
	}
	if closesP[name] {
		c.closeOne(named("p"), edge)
	}
	switch name {
	case "li":
		c.closeOne(named("li"), among(special))
	case "dt", "dd":
		c.closeOne(func(o string) bool { return o == "dt" || o == "dd" }, among(special))
	case "a":
		c.closeOne(named("a"), edge)
	case "rt", "rp":
		if c.find(named("ruby"), edge) >= 0 {
			for implied[c.top()] {
				c.closeTo(len(c.open) - 1)
			}
		}
	}
	if headings[name] && headings[c.top()] {
		c.closeTo(len(c.open) - 1)
	}
	c.write(name, attrs)
}

func (c *copied) write(name, attrs string) {
	c.WriteString("<" + name + attrs + ">")
	if !mailVoid[name] {
		c.open = append(c.open, name)
	}
}

// text writes the message's words. In a table and in no cell of it they get a
// cell: a parser would move them out before the table.
func (c *copied) text(s string) {
	if tableOnly[c.top()] && strings.Trim(s, " \t\r\n\f") != "" {
		if c.part("td", c.find(named("table"), none)) {
			c.write("td", "")
		}
	}
	c.WriteString(html.EscapeString(s))
}

// part makes room for a part of the innermost table, which is open at table:
// what is open beside it ends, and the parts it belongs in begin. False when
// that is deeper than is kept.
func (c *copied) part(name string, table int) bool {
	if len(c.open)+3 > maxCleanDepth {
		return false
	}
	inside := func(is func(string) bool) int { return c.find(is, named("table")) }
	section := func() {
		if i := inside(among(sections)); i >= 0 {
			c.closeTo(i + 1)
			return
		}
		c.closeTo(table + 1)
		c.write("tbody", "")
	}
	switch name {
	case "td", "th":
		if i := inside(named("tr")); i >= 0 {
			c.closeTo(i + 1)
			return true
		}
		section()
		c.write("tr", "")
	case "tr":
		section()
	case "col":
		if c.top() != "colgroup" {
			c.closeTo(table + 1)
			c.write("colgroup", "")
		}
	default: // a section, a caption, a colgroup: in the table itself
		c.closeTo(table + 1)
	}
	return true
}

// end takes an end tag. It ends nothing outside the cell or the table it
// stands in, and one that ends nothing is not written.
func (c *copied) end(name string) {
	switch {
	case name == "table", tablePart[name]:
		c.closeOne(named(name), func(o string) bool { return o == "table" })
	case headings[name]:
		c.closeOne(among(headings), edge)
	default:
		c.closeOne(named(name), edge)
	}
}

// CleanMail makes a message's inert copy: a whole page.
func CleanMail(src []byte) (page []byte, title string, err error) {
	var (
		z      = html.NewTokenizer(bytes.NewReader(src))
		body   copied
		styles strings.Builder
		attrs  string // body's
		lang   string
		// Inside a dropped element nothing is kept until as many of its ends
		// have come as beginnings.
		drop  string
		depth int
		// raw is the element whose text comes next and is not the message's:
		// "title" or "style".
		raw string
	)
	z.SetMaxBuf(len(src) + 1)
	for body.Len()+styles.Len() <= maxCleanMail {
		kind := z.Next()
		if kind == html.ErrorToken {
			if e := z.Err(); e != io.EOF {
				return nil, "", e
			}
			break
		}
		if kind == html.CommentToken || kind == html.DoctypeToken {
			continue
		}
		t := z.Token()
		if drop != "" {
			switch {
			case t.Data != drop || kind == html.TextToken:
			case kind == html.StartTagToken:
				depth++
			case kind == html.EndTagToken:
				if depth--; depth == 0 {
					drop = ""
				}
			}
			continue
		}
		switch kind {
		case html.TextToken:
			switch raw {
			case "title":
				if title == "" {
					title = cleanTitle(t.Data)
				}
			case "style":
				if mailCSS(t.Data) && !strings.Contains(strings.ToLower(t.Data), "</style") {
					styles.WriteString("<style>" + t.Data + "</style>")
				}
			default:
				body.text(t.Data)
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			raw = ""
			switch t.Data {
			case "title", "style":
				raw = t.Data
				continue
			case "html":
				if v := attrOf(t, "lang"); lang == "" && v != "" {
					lang = v
				}
				continue
			case "body":
				if attrs == "" {
					attrs = mailAttrs(t, nil)
				}
				continue
			case "head":
				continue
			case "img":
				if alt := attrOf(t, "alt"); strings.TrimSpace(alt) != "" {
					body.text(alt)
				}
				continue
			}
			if cleanDropped[t.Data] {
				// A tag that ends itself does so in SVG and MathML alone.
				if !dropAlone[t.Data] && !(kind == html.SelfClosingTagToken && (t.Data == "svg" || t.Data == "math")) {
					drop, depth = t.Data, 1
				}
				continue
			}
			if own, kept := cleanElements[t.Data]; kept { // else what it holds is kept
				body.begin(t.Data, mailAttrs(t, own))
			}
		case html.EndTagToken:
			raw = ""
			body.end(t.Data)
		}
	}
	body.closeTo(0)
	if body.Len()+styles.Len() > maxCleanMail {
		return nil, "", errCleanMail
	}
	var out bytes.Buffer
	out.WriteString("<!DOCTYPE html><html")
	if lang != "" {
		out.WriteString(` lang="` + html.EscapeString(lang) + `"`)
	}
	out.WriteString(`><head><meta charset="utf-8"/>`)
	if title != "" {
		out.WriteString("<title>" + html.EscapeString(title) + "</title>")
	}
	out.WriteString(styles.String() + "</head><body" + attrs + ">" + body.String() + "</body></html>")
	return out.Bytes(), title, nil
}

func cleanTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxCleanTitle {
		s = strings.ToValidUTF8(s[:maxCleanTitle], "")
	}
	return s
}

func attrOf(t html.Token, key string) string {
	for _, a := range t.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// mailAttrs are a tag's attributes that are kept, as they are written.
func mailAttrs(t html.Token, own []string) string {
	var b strings.Builder
	seen := map[string]bool{} // the first of a name counts, as in a browser
	put := func(k, v string) { b.WriteString(" " + k + `="` + html.EscapeString(v) + `"`) }
	for _, a := range t.Attr {
		if a.Namespace != "" || seen[a.Key] {
			continue
		}
		seen[a.Key] = true
		switch {
		case a.Key == "style":
			if mailCSS(a.Val) {
				put(a.Key, a.Val)
			}
		case a.Key == "href":
			if !contains(own, a.Key) {
				continue
			}
			switch v := stripURL(a.Val); {
			case mailLink(v):
				put("href", v)
				put("target", "_blank")
				put("rel", "noopener noreferrer")
			case strings.HasPrefix(v, "#"):
				put("href", v)
			}
		case a.Key == "src":
		case cleanGlobalAttrs[a.Key] || ariaAttr(a.Key) || contains(own, a.Key):
			put(a.Key, a.Val)
		}
	}
	return b.String()
}

// ariaAttr reports an aria-* attribute whose name is a plain one: the name is
// written as it came.
func ariaAttr(k string) bool {
	rest, ok := strings.CutPrefix(k, "aria-")
	return ok && rest != "" && !strings.ContainsFunc(rest, func(r rune) bool { return r < 'a' || r > 'z' })
}

// mailCSS reports whether a message's style may be kept: what the output
// check's rule passes, and names no address at all.
func mailCSS(s string) bool {
	if checkCSS(s) != nil {
		return false
	}
	for t := (cssTokens{s: s}); ; {
		switch kind, _, err := t.next(); {
		case err != nil, kind == cssURL:
			return false
		case kind == cssEOF:
			return true
		}
	}
}

// mailLink reports whether an address leads out of a message to a place a
// reader may open.
func mailLink(s string) bool {
	switch scheme(s) {
	case "http", "https", "mailto":
		return !strings.Contains(s, "\\")
	}
	return false
}
