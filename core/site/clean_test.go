package site

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// A document that tries everything the copy must not keep.
const hostileDoc = `<!DOCTYPE html><html lang="en-GB"><head><title>  A
 report </title>
<meta http-equiv="refresh" content="0;url=https://evil.example/"><base href="https://evil.example/">
<link rel="stylesheet" href="https://evil.example/x.css">
<style>p{color:red} .hero{background:url(hero.png)}</style>
<style>@import url(https://evil.example/x.css);</style>
<style>body{background:url(https://evil.example/track.png)}</style>
<script>alert(1)</script></head>
<body class="report" onload="alert(2)" style="margin:0">
<h1 id="top" onclick="alert(3)">Title</h1>
<p style="color:blue" data-x="1">Text <b>bold</b> <a href="#top">up</a> <a href="https://example.com/a">out</a>
<a href="javascript:alert(4)">js</a> <a href="/other/" title="mine">site</a></p>
<p style="background:url(https://evil.example/p.png)">styled</p>
<img src="chart.png" alt="chart" onerror="alert(5)" width="10"><img src="https://evil.example/t.gif"><img src="data:image/png;base64,AAAA">
<form action="https://evil.example/post"><input name="q"><button>Send</button><p>inside the form</p></form>
<iframe src="https://evil.example/"></iframe><object data="x.swf"></object><embed src="x.swf">
<svg onload="alert(6)"><script>alert(7)</script><text>svg text</text></svg><math><mtext>math</mtext></math>
<video src="v.mp4"></video><audio src="a.mp3"></audio>
<custom-thing onfoo="x"><em>kept inside an unknown element</em></custom-thing>
<table><tr><td colspan="2" bgcolor="red">cell</td></tr></table>
<details open><summary>More</summary><template><p>templated</p></template></details>
<noscript><img src="https://evil.example/ns.gif"></noscript>
</body></html>`

// TestTheInertCopyKeepsNothingThatActs cleans the hostile document: what
// acts is gone, what reads is kept, and the output check passes the copy as
// the page it is built as.
func TestTheInertCopyKeepsNothingThatActs(t *testing.T) {
	out, title, err := CleanHTML([]byte(hostileDoc))
	if err != nil {
		t.Fatal(err)
	}
	if title != "A report" {
		t.Errorf("title = %q", title)
	}
	got := string(out)
	for _, gone := range []string{"script", "alert(", "evil.example", "onload", "onclick", "onerror", "onfoo", "javascript:",
		"http-equiv", "<base", "<link", "<form", "<input", "<button", "<iframe", "<object", "<embed", "<svg", "<math",
		"svg text", "<video", "<audio", "custom-thing", "bgcolor", "data-x", "data:image", "@import", "templated", "<noscript", "<template"} {
		if strings.Contains(got, gone) {
			t.Errorf("the copy still holds %q:\n%s", gone, got)
		}
	}
	for _, kept := range []string{`<html lang="en-GB">`, `<meta charset="utf-8"/>`, `<title>A report</title>`,
		`<style>p{color:red} .hero{background:url(hero.png)}</style>`, `<body class="report" style="margin:0">`,
		`<h1 id="top">Title</h1>`, `<p style="color:blue">`, `<a href="#top">up</a>`,
		`<a title="https://example.com/a">out</a>`, `<a>js</a>`, `<a title="mine">site</a>`, `<p>styled</p>`,
		`<img src="chart.png" alt="chart" width="10"/>`, `<p>inside the form</p>`,
		`<em>kept inside an unknown element</em>`, `<td colspan="2">cell</td>`, `<details open=""><summary>More</summary></details>`} {
		if !strings.Contains(got, kept) {
			t.Errorf("the copy lacks %q:\n%s", kept, got)
		}
	}
	if n := strings.Count(got, "<img"); n != 1 {
		t.Errorf("%d images kept; want the one of this site", n)
	}

	files := goodSite()
	files["doc/_doc.html"] = got
	files["doc/chart.png"], files["doc/hero.png"] = pngBytes, pngBytes
	if _, err := CheckOutput(site(t, files), goodOptions()); err != nil {
		t.Fatalf("the output check refuses the copy: %v", err)
	}
}

// TestTheInertCopyOfAnything: what is no document still makes a page, and a
// document nested deeply is cut, or refused, never followed without end.
func TestTheInertCopyOfAnything(t *testing.T) {
	for name, src := range map[string]string{
		"nothing": "", "text": "just words & <no tags", "a fragment": "<p>one<p>two",
		"not utf-8": "<p>\xff\xfe</p>", "a style that never ends": "<style>p{",
	} {
		out, _, err := CleanHTML([]byte(src))
		if err != nil || !strings.HasPrefix(string(out), "<!DOCTYPE html><html><head>") || !strings.HasSuffix(string(out), "</body></html>") {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
	deep := strings.Repeat("<div>", 400) + "bottom" + strings.Repeat("</div>", 400)
	out, _, err := CleanHTML([]byte(deep))
	if err != nil || strings.Contains(string(out), "bottom") || strings.Count(string(out), "<div>") > maxCleanDepth+1 {
		t.Errorf("a deep document: %d bytes, %d divs, %v", len(out), strings.Count(string(out), "<div>"), err)
	}
	if _, _, err := CleanHTML([]byte(strings.Repeat("<div>", 5000))); err == nil {
		t.Error("a document nested past what the parser follows was cleaned")
	}
	long, title, _ := CleanHTML([]byte("<title>" + strings.Repeat("é", 500) + "</title>"))
	if len(title) > maxCleanTitle || !strings.Contains(string(long), "<title>"+title+"</title>") {
		t.Errorf("a long title: %d bytes", len(title))
	}
}

// TestCleanMail: a stranger's message keeps its words, its structure and its
// links out, and nothing of it runs, loads or leads into this host.
func TestCleanMail(t *testing.T) {
	out, _, err := CleanMail([]byte(`<html><head><base href="https://evil.example/"><meta http-equiv="refresh" content="0;url=https://evil.example/">
<link rel="stylesheet" href="https://evil.example/a.css"><style>p{color:red}</style><style>p{background:url(/v1/drive/file/1)}</style><style>@import "/x.css";</style></head>
<body background="https://evil.example/b.png" onload="x()"><p style="color:blue" onclick="x()">Words</p><p style="background:url('https://evil.example/t.gif')">more</p>
<p style="background:u\72l(/v1/mail/x)">escaped</p>
<img src="https://evil.example/pixel.gif" alt="A chart"><img src="/v1/drive/file/2"><img src="data:image/png;base64,AA==" alt="dot">
<a href="https://ok.example/?a=1&amp;b=2" target="_top" rel="opener" ping="https://evil.example/">out</a>
<a href="mailto:ben@example.org">write</a><a href="/v1/session/end">in</a><a href="//evil.example/">whose</a><a href="settings">near</a>
<a href="java&#10;script:alert(1)">js</a><a href=" JavaScript:alert(1)">js2</a><a href="data:text/html,x">data</a><a href="https:\\evil.example">odd</a><a href="#part">part</a>
<form action="https://evil.example/"><input name="p" value="typed"><button>Send</button>kept words</form><iframe src="/"></iframe><script>x()</script>
<svg><a href="https://evil.example/"><text>s</text></a></svg><table><tr><td colspan="2" bgcolor="red">cell</td></tr></table></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{"Words", "more", "escaped", "A chart", "dot", "kept words", `<td colspan="2">cell</td>`, "p{color:red}", `style="color:blue"`, `<a href="#part">part</a>`,
		`<a href="https://ok.example/?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">out</a>`, `<a href="mailto:ben@example.org" target="_blank" rel="noopener noreferrer">write</a>`,
		"<a>in</a>", "<a>whose</a>", "<a>near</a>", "<a>js</a>", "<a>js2</a>", "<a>data</a>", "<a>odd</a>"} {
		if !strings.Contains(got, want) {
			t.Errorf("it lacks %q", want)
		}
	}
	for _, bad := range []string{"evil.example", "<img", "url(", "u\\72l", "/v1/", "@import", "script", "onclick", "onload", "<form", "<input", "<button", "<iframe", "<svg", "<base", "http-equiv", "<link", "ping", "_top", "opener\"", "data:"} {
		if bad == `opener"` {
			if strings.Contains(got, `rel="opener"`) {
				t.Error("a sender's rel is kept")
			}
			continue
		}
		if strings.Contains(strings.ToLower(got), bad) {
			t.Errorf("it holds %q", bad)
		}
	}
	// What the browser reads of the copy is what was cleaned: cleaning it again
	// changes nothing.
	again, _, err := CleanMail(out)
	if err != nil || string(again) != got {
		t.Errorf("cleaned again it differs (%v):\n%s\n%s", err, got, again)
	}
}

// TestCleanMailIsBoundedByItsSource: HTML made to grow in a parser's tree is
// cleaned in memory of the order of its own size, or refused.
func TestCleanMailIsBoundedByItsSource(t *testing.T) {
	var left strings.Builder
	left.WriteString("<p>")
	for i := range 100 {
		fmt.Fprintf(&left, "<b id=%d>", i)
	}
	most := 256 << 10
	fill := func(s string) string { return strings.Repeat(s, most/len(s)) }
	for name, src := range map[string]string{
		"formatting left open":       left.String() + strings.Repeat("<p>x", 50_000),
		"formatting with attributes": "<b" + strings.Repeat(" id=a", 1000) + ">" + strings.Repeat("<p>x", 50_000),
		"blocks":                     fill("<p>"),
		"nesting":                    fill("<div>"),
		"ends of nothing":            fill("</div>"),
		"ends after nesting":         strings.Repeat("<div><b>", 1000) + fill("</i>"),
		"quotes":                     strings.Repeat(`"`, 1<<20),
		"links":                      fill(`<a href="mailto:x">`),
		"tables":                     fill("<table><tr><td>"),
		"misnested":                  fill("<a><b></a></b>"),
		"a tag that never ends":      "<a " + fill("b "),
		"attributes":                 "<p " + fill("title=a "),
		"styles":                     fill("<style>p{}</style>"),
		"a dropped one never ended":  "<svg>" + fill("<b>"),
	} {
		var a, z runtime.MemStats
		runtime.ReadMemStats(&a)
		out, _, err := CleanMail([]byte(src))
		runtime.ReadMemStats(&z)
		used := (z.TotalAlloc - a.TotalAlloc) >> 20
		t.Logf("%s: %d KiB in, %d KiB out, %v, %d MiB allocated in all", name, len(src)>>10, len(out)>>10, err, used)
		if used > 24 && name != "quotes" || used > 100 || len(out) > maxCleanMail+64<<10 || err != nil && !errors.Is(err, errCleanMail) {
			t.Errorf("%s: %d MiB allocated in all, %d bytes out, %v", name, used, len(out), err)
		}
	}
}

// TestCleanMailMendsNothingIntoSomethingElse: what a parser makes of the
// cleaned copy is the copy: no element of it is one the list lacks, whatever
// shape the message was in.
func TestCleanMailMendsNothingIntoSomethingElse(t *testing.T) {
	for _, src := range []string{
		hostileDoc,
		`<svg><style><img src=x onerror=alert(1)></style></svg>after`,
		`<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;img src=1 onerror=alert(1)&gt;">`,
		`<noscript><p title="</noscript><img src=x onerror=alert(1)>">after`,
		`<select><option>a<b>x</select>after<option>loose`,
		`<table><a href="https://x.example/"><tr><td></a>cell</table>`,
		`<style></style><style>p{}</style ><p>after`,
		`<p aria-label="a" aria-"onclick=x()="1" ARIA-X/ONCLICK=x()>after`,
		`<title><script>x</script></title><p>after`,
		`<xmp><script>x()</script></xmp><plaintext><script>x()</script>`,
		`<a href="#a"onclick="x()">after</a><!-- <script> --><![CDATA[<script>x()</script>]]>`,
		"<p title='a\"><script>x()</script>'>after<scr\x00ipt>x()</scr\x00ipt>",
	} {
		out, _, err := CleanMail([]byte(src))
		if err != nil {
			t.Errorf("%.50q: %v", src, err)
			continue
		}
		doc, err := html.Parse(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		var look func(n *html.Node)
		look = func(n *html.Node) {
			if n.Type == html.CommentNode || n.Namespace != "" {
				t.Errorf("%.50q: the copy holds %q of %q", src, n.Data, n.Namespace)
			}
			if n.Type == html.ElementNode {
				_, kept := cleanElements[n.Data]
				if !kept && !slices.Contains([]string{"html", "head", "body", "title", "style", "meta"}, n.Data) || n.Data == "img" {
					t.Errorf("%.50q: the copy holds a <%s>", src, n.Data)
				}
				for _, a := range n.Attr {
					if strings.HasPrefix(a.Key, "on") || a.Key == "src" || a.Key == "href" && !strings.HasPrefix(a.Val, "#") && !mailLink(a.Val) {
						t.Errorf("%.50q: <%s %s=%q>", src, n.Data, a.Key, a.Val)
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				look(c)
			}
		}
		look(doc)
		if strings.Contains(src, "after") && !strings.Contains(string(out), "after") {
			t.Errorf("%.50q: the message's own words are gone:\n%s", src, out)
		}
	}
}

// sameShape fails unless a parser makes of the cleaned copy the elements its
// tags say, in their order, and no other.
func sameShape(t *testing.T, src string) {
	t.Helper()
	out, _, err := CleanMail([]byte(src))
	if err != nil {
		t.Fatalf("%.80q: %v", src, err)
	}
	var tags, made []string
	for z := html.NewTokenizer(bytes.NewReader(out)); ; {
		k := z.Next()
		if k == html.ErrorToken {
			break
		}
		if k == html.StartTagToken || k == html.SelfClosingTagToken {
			n, _ := z.TagName()
			tags = append(tags, string(n))
		}
	}
	doc, err := html.Parse(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	var look func(n *html.Node)
	look = func(n *html.Node) {
		if n.Type == html.ElementNode {
			made = append(made, n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			look(c)
		}
	}
	look(doc)
	if !slices.Equal(tags, made) {
		t.Fatalf("%q\nis copied as\n%s\nof which a parser makes\n%v", src, out, made)
	}
}

// TestCleanMailIsWhatABrowserMakesOfIt: over HTML put together at random, and
// the shapes messages have: end tags left out, or in the wrong place.
func TestCleanMailIsWhatABrowserMakesOfIt(t *testing.T) {
	names := make([]string, 0, len(cleanElements)+4)
	for n := range cleanElements {
		names = append(names, n)
	}
	slices.Sort(names)
	names = append(names, "form", "center", "font", "svg", "table", "td", "tr", "p", "li", "b", "a")
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		var b strings.Builder
		for range 1 + rnd.IntN(25) {
			switch n := names[rnd.IntN(len(names))]; rnd.IntN(5) {
			case 0, 1, 2:
				b.WriteString("<" + n + ">")
			case 3:
				b.WriteString("</" + n + ">")
			default:
				b.WriteString("x")
			}
		}
		sameShape(t, b.String())
	}

	has := func(src string, want ...string) {
		t.Helper()
		sameShape(t, src)
		out, _, _ := CleanMail([]byte(src))
		for _, w := range want {
			if !strings.Contains(string(out), w) {
				t.Errorf("%.80q lacks %q:\n%.600s", src, w, out)
			}
		}
	}
	has("<ul><li><p>x<li><p>y</ul>z", "<ul><li><p>x</p></li><li><p>y</p></li></ul>z")
	has("<table><tr><td>x<tr><td>y</table>z", "<table><tbody><tr><td>x</td></tr><tr><td>y</td></tr></tbody></table>z")
	has("<p><table><tr><td>x</p></td><td>y</table>", "<td>x</td><td>y</td>")
	has("<div><b><table><tr><td>x</b></div></td><td>y</table>", "<td>x</td><td>y</td>")
	has("<table><tr><td><ul><li>a</td></tr></table></li></ul>b", "<li>a</li></ul></td></tr></tbody></table>b")
	has("<dl><dt>a<dd>b<dt>c</dl>", "<dl><dt>a</dt><dd>b</dd><dt>c</dt></dl>")
	has("<b><p>x<p>y</b>z", "<b><p>x</p><p>y</p></b>z")
	has("<table><tr><td><table><tr><td>in</table>out</table>", "in</td></tr></tbody></table>out</td>")

	// A table of a thousand rows without an end tag keeps every row; and the
	// formatting left open does not come back in each block.
	rows := "<table>" + strings.Repeat("<tr><td>x", 1000)
	has(rows)
	if out, _, _ := CleanMail([]byte(rows)); strings.Count(string(out), "<td>") != 1000 {
		t.Errorf("a thousand rows are %d", strings.Count(string(out), "<td>"))
	}
	var left strings.Builder
	left.WriteString("<p>")
	for i := range 100 {
		fmt.Fprintf(&left, "<b id=%d>", i)
	}
	has(left.String() + strings.Repeat("<p>x", 1000))
}
