package ui

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"
)

// byID is wording that answers a message's own id: what a row was composed
// from can be read in it.
type byID struct{}

func (byID) tr(id string) string            { return id }
func (byID) trf(id string, _ ...any) string { return id }

// TestANewsItemIsShownAsTextAndNothingElse: an item of the newsletter is a
// stranger's words once there is a source, and the panel is often run as
// root. What a terminal would take for an order never reaches the screen: no
// control character, the escape among them, and no character that turns a
// line's direction round. A long line is cut, and so is a long body, and so is
// a long list.
func TestANewsItemIsShownAsTextAndNothingElse(t *testing.T) {
	// The limits are said here and not read from the code: five items, six
	// lines of a body, 200 characters of a line.
	const shown, bodyLines, lineRunes = 5, 6, 200
	const esc = "\x1b"
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local).Unix()
	body := make([]string, 50)
	for i := range body {
		body[i] = "a line of many"
	}
	items := []NewsItem{
		{Kind: newsRelease, Title: "v1 " + esc + "[2J" + esc + "]0;a title of its own\x07is out\r\nand a line of its own", At: at,
			Body: []string{"a\tb", "\u202egnp.exe", "three\x00 and \u009b31m no colour"}},
		{Kind: "ad\nvert", Title: strings.Repeat("x", 500), Body: body},
		{Kind: newsSecurity, Title: "no date"},
	}
	for range 10 {
		items = append(items, NewsItem{Kind: newsChangelog, Title: "one of many"})
	}
	text := newsText(byID{}, items)
	for _, c := range text {
		if c != '\n' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c)) {
			t.Errorf("%U is in the text:\n%q", c, text)
		}
	}
	parts := strings.Split(text, "\n\n")
	if len(parts) != shown {
		t.Fatalf("%d items are shown of %d; want %d:\n%s", len(parts), len(items), shown, text)
	}
	// An item is its kind and its day, its title, and its body set in: a
	// line's end inside a title or a kind makes no line of its own.
	if want := "autopanel.value.news.release · 2026-12-30\nv1 [2J]0;a title of its ownis outand a line of its own\n  a b\n  gnp.exe\n  three and 31m no colour"; parts[0] != want {
		t.Errorf("the first item reads\n%q\nwant\n%q", parts[0], want)
	}
	second := strings.Split(parts[1], "\n")
	if second[0] != "advert" { // a kind the panel does not know, as it is written
		t.Errorf("an unknown kind reads %q", second[0])
	}
	if got := []rune(second[1]); len(got) != lineRunes+1 || got[lineRunes] != '…' {
		t.Errorf("a title of 500 letters is shown as %d; want %d and a mark that it was cut", len(got), lineRunes)
	}
	if len(second) != 2+bodyLines+1 || second[len(second)-1] != "  …" {
		t.Errorf("a body of %d lines is shown as %d; want %d and a line that says there is more", len(body), len(second)-2, bodyLines)
	}
	if parts[2] != "autopanel.value.news.security\nno date" {
		t.Errorf("an item with no day and no body reads %q", parts[2])
	}
}

// TestTheNewsletterWidget: the main screen has a Newsletter, hidden until it
// is asked for. Until there is a source it shows the samples compiled into
// the panel, and says that they are samples: in a line of its own, and in
// each one's title. Its own words follow the UI's language; an item's are its
// writer's. View › Reset the layout puts it away again.
func TestTheNewsletterWidget(t *testing.T) {
	if len(mockNews) != 3 {
		t.Fatalf("%d samples; want one of each kind", len(mockNews))
	}
	for _, it := range mockNews {
		if !strings.HasSuffix(it.Title, "(sample)") || it.At != 0 {
			t.Errorf("the sample %q is not marked as one, or has a day it was never published on", it.Title)
		}
	}
	h, s := openHost(t, newFakeClient(), 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	if strings.Contains(s.String(), "┌ Newsletter") {
		t.Fatalf("the Newsletter is shown before it is asked for:\n%s", s)
	}
	run(t, h, func() error { return h.toggleWidgetNamed("newsWidget") })
	for _, part := range []string{"┌ Newsletter", "Samples: no news is read yet.", "release", "security", "changes",
		"What this version brings.", "How to update.", "Which versions, and what to do.", "A change, one line each."} {
		s.WaitForText(t, part)
	}
	for _, it := range mockNews {
		s.WaitForText(t, it.Title)
	}

	run(t, h, func() error { return h.setLanguage("ko_KR") })
	s.WaitFor(t, "Korean", func(string) bool { return onLoop(h, func() string { return h.language }) == "ko_KR" })
	for _, en := range []string{"┌ Newsletter", "Samples: no news", "security", "changes"} {
		gone(t, s, en)
	}
	for _, it := range mockNews {
		s.WaitForText(t, it.Title) // an item's words are its writer's
	}

	run(t, h, h.resetLayout)
	gone(t, s, mockNews[0].Title)
}

// TestTheNewsletterShowsWhatTheDaemonRead: a notice's items take the samples'
// place, a notice with none says so, and a read that fails keeps what was
// there and says it failed. Hidden, nothing is read.
func TestTheNewsletterShowsWhatTheDaemonRead(t *testing.T) {
	f := newFakeClient()
	f.news = []NewsItem{{Kind: newsSecurity, Title: "Update to v0.2.21", Body: []string{"It mends the sign-in."}, At: time.Date(2027, 1, 2, 12, 0, 0, 0, time.Local).Unix()}}
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	if !onLoop(h, func() bool { return h.wid.newsReadAt.IsZero() }) {
		t.Error("the news was read for a widget nobody sees")
	}
	again := func(news []NewsItem, err error) {
		f.mu.Lock()
		f.news, f.newsErr = news, err
		f.mu.Unlock()
		run(t, h, func() error { h.wid.newsReadAt = time.Time{}; h.pollNow(); return nil })
	}
	run(t, h, func() error { return h.toggleWidgetNamed("newsWidget") })
	for _, part := range []string{"From the newest release's notice.", "security · 2027-01-02", "Update to v0.2.21", "It mends the sign-in."} {
		s.WaitForText(t, part)
	}
	gone(t, s, mockNews[0].Title)

	again(nil, errors.New("no answer"))
	s.WaitForText(t, "The news could not be read.")
	s.WaitForText(t, "Update to v0.2.21")

	again([]NewsItem{}, nil)
	s.WaitForText(t, "The newest release's notice has no news.")
	gone(t, s, "Update to v0.2.21")
	gone(t, s, "(sample)")
}
