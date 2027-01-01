package ui

import (
	"strings"
	"time"
	"unicode"
)

// THE NEWSLETTER — what the project has to say about AutoPanel: a release, a
// security notice, the changelog. The core reads it from the newest release's
// signed notice, and the widget asks the core. Until a notice was ever held it
// shows the items compiled into the panel, each marked as a sample.
//
// An item is text. Nothing in it is run, followed or read as markup, and what
// a terminal would take for an order is not passed on: the panel is often run
// as root.
//
// Decision: docs/decisions/ui.md#the-newsletter-reads-the-newest-releases-notice

// NewsItem is one item of the newsletter.
type NewsItem struct {
	Kind  string   // "release", "security" or "changelog"
	Title string   // one line
	Body  []string // plain lines; no markup is interpreted
	At    int64    // when it was published, a Unix time; 0 when it has none
}

// The kinds of an item. One the panel does not know shows as it is written.
const (
	newsRelease   = "release"
	newsSecurity  = "security"
	newsChangelog = "changelog"
)

// newsShown is how many items the widget shows, newsBodyLines how many lines
// of an item's body, and newsLineRunes how long a line: a source that sends
// more does not fill the screen with it, and the widget does not scroll.
const (
	newsShown     = 5
	newsBodyLines = 6
	newsLineRunes = 200
)

// newsEvery is how often a shown newsletter is read again.
const newsEvery = 10 * time.Minute

// mockNews is what the panel shows until a notice was held: one sample of each
// kind, with no date, for nothing was published.
var mockNews = []NewsItem{
	{Kind: newsRelease, Title: "AutoPanel vX.Y.Z is out (sample)", Body: []string{
		"What this version brings.",
		"How to update.",
	}},
	{Kind: newsSecurity, Title: "Security notice (sample)", Body: []string{
		"Which versions, and what to do.",
	}},
	{Kind: newsChangelog, Title: "From the changelog (sample)", Body: []string{
		"A change, one line each.",
	}},
}

// plainLine is s as one line of text and nothing else: a tab is a space, and
// every other control character is dropped, the escape that begins a
// terminal's orders among them. It is cut at newsLineRunes.
func plainLine(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case r == '\t':
			r = ' '
		case unicode.IsControl(r), r == unicode.ReplacementChar:
			continue
		case unicode.Is(unicode.Cf, r):
			continue // formatting characters: the ones that turn a line's direction round
		}
		if n == newsLineRunes {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimRight(b.String(), " ")
}

// newsKind is an item's kind in the UI's language.
func newsKind(w wording, kind string) string {
	switch kind {
	case newsRelease, newsSecurity, newsChangelog:
		return w.tr("autopanel.value.news." + kind)
	}
	return plainLine(kind)
}

// newsDay is the day an item was published, or nothing for an item with no date.
func newsDay(at int64) string {
	if at <= 0 {
		return ""
	}
	return time.Unix(at, 0).Format("2006-01-02")
}

// newsText is the widget's text: for each item its kind, and the day it was
// published when it has one; its title; then each line of its body, set in.
// The first newsShown items, in the order they came: the newest first is the
// source's to keep.
func newsText(w wording, items []NewsItem) string {
	var b strings.Builder
	for i, it := range items {
		if i == newsShown {
			break
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(newsKind(w, it.Kind))
		if day := newsDay(it.At); day != "" {
			b.WriteString(" · " + day)
		}
		b.WriteString("\n" + plainLine(it.Title))
		for j, line := range it.Body {
			if j == newsBodyLines {
				b.WriteString("\n  …")
				break
			}
			b.WriteString("\n  " + plainLine(line))
		}
	}
	return b.String()
}

// renderNews puts the newsletter on screen, in the UI's language now: what the
// daemon's notice says, or the samples while it never had one. A read that
// failed keeps what was read before, and says so.
func (h *host) renderNews() {
	items, note := h.wid.news, "autopanel.note.news.held"
	switch {
	case !h.wid.newsHeld:
		items, note = mockNews, "autopanel.note.news.samples"
	case len(items) == 0:
		note = "autopanel.note.news.none"
	}
	line := h.tr(note)
	if h.wid.newsErr != nil {
		line = h.tr("autopanel.note.news.failed")
	}
	_ = h.p.SetMany(map[string]any{"App.newsNote": line, "App.newsText": newsText(h, items)})
}
