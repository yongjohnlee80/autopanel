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

// maxCleanMail is the most a cleaned message may be: escaping makes some of it
// longer than it came.
const maxCleanMail = 4 << 20

var errCleanMail = errors.New("site: the message is too large once it is clean")

// mailVoid are kept elements that hold nothing.
var mailVoid = map[string]bool{"br": true, "hr": true, "wbr": true, "col": true}

// dropAlone are dropped elements that hold nothing, or whose end a page may
// leave out: the tag goes, and what follows is the message's.
var dropAlone = map[string]bool{"input": true, "link": true, "meta": true, "base": true, "embed": true, "frame": true, "param": true, "source": true,
	"track": true, "area": true, "option": true, "optgroup": true}

// closesItself are elements that end where the next of their kind begins.
var closesItself = map[string]bool{"p": true, "li": true, "dt": true, "dd": true, "tr": true, "td": true, "th": true, "a": true}

// CleanMail makes a message's inert copy: a whole page.
func CleanMail(src []byte) (page []byte, title string, err error) {
	var (
		z      = html.NewTokenizer(bytes.NewReader(src))
		body   strings.Builder
		styles strings.Builder
		open   []string // the kept elements that are open, outermost first
		attrs  string   // body's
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
				body.WriteString(html.EscapeString(t.Data))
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
					body.WriteString(html.EscapeString(alt))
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
			own, kept := cleanElements[t.Data]
			if !kept || len(open) >= maxCleanDepth && !mailVoid[t.Data] {
				continue // what it holds is kept
			}
			if closesItself[t.Data] && len(open) > 0 && open[len(open)-1] == t.Data {
				body.WriteString("</" + t.Data + ">")
				open = open[:len(open)-1]
			}
			body.WriteString("<" + t.Data + mailAttrs(t, own) + ">")
			if !mailVoid[t.Data] {
				open = append(open, t.Data)
			}
		case html.EndTagToken:
			raw = ""
			for i := len(open) - 1; i >= 0; i-- {
				if open[i] != t.Data {
					continue
				}
				for j := len(open) - 1; j >= i; j-- {
					body.WriteString("</" + open[j] + ">")
				}
				open = open[:i]
				break
			}
		}
	}
	for i := len(open) - 1; i >= 0; i-- {
		body.WriteString("</" + open[i] + ">")
	}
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
