package webmail

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// TestADraftIsCheckedBeforeItIsWritten: what a browser sends ends in a
// message's headers. An address is one address, nothing holds a line's end, a
// request that says who it is from is refused, and what passes reaches the
// mailbox as it was asked.
func TestADraftIsCheckedBeforeItIsWritten(t *testing.T) {
	b := newBench(t, DefaultLimits())
	resp, body := b.do("POST", "draft", "ana", `{"answers":"m1","to":[{"name":"Ben\u202E, B","address":"ben@example.org"}],"bcc":[{"address":"eve@example.org"}],"subject":"Grüße","text":"a\nb",
"files":[{"upload":"u1","name":"a\u202E.pdf"},{"message":"m1","file":2},{"message":"m2","whole":true,"name":"Hello.eml"}]}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"id":"d1"`) || len(b.box.drafts) != 1 {
		t.Fatalf("a draft: %d %s", resp.StatusCode, body)
	}
	d := b.box.drafts[0]
	if d.Answers != "m1" || len(d.To) != 1 || d.To[0] != (provider.Person{Name: "Ben, B", Address: "ben@example.org"}) || len(d.Cc) != 0 || len(d.Bcc) != 1 || d.Subject != "Grüße" || d.Text != "a\nb" ||
		len(d.Files) != 3 || d.Files[2].Message != "m2" || !d.Files[2].Whole || d.Files[2].Name != "Hello.eml" || d.Files[1].Whole || d.Files[0].Upload != "u1" || d.Files[0].Name != "a.pdf" || d.Files[1].Message != "m1" || d.Files[1].N != 2 {
		t.Errorf("it came as %+v", d)
	}
	if resp, _ := b.do("POST", "draft", "ana", `{"text":"`+strings.Repeat("a", provider.MaxDraftText)+`"}`); resp.StatusCode != 200 {
		t.Errorf("a long text: %d", resp.StatusCode)
	}
	b.box.drafts = b.box.drafts[:1]
	many := strings.TrimSuffix(strings.Repeat(`{"address":"a@example.org"},`, provider.MaxRecipients+1), ",")
	for what, c := range map[string]struct {
		ask  string
		code int
		name string
	}{
		"who it is from":          {`{"from":[{"address":"boss@example.org"}]}`, 400, "mail.bad_request"},
		"a sender":                {`{"sender":"boss@example.org"}`, 400, "mail.bad_request"},
		"a line's end in subject": {`{"subject":"a\r\nBcc: x@example.org"}`, 400, "mail.bad_request"},
		"another line's end":      {`{"subject":"a\u2028b"}`, 400, "mail.bad_request"},
		"a line's end in a name":  {`{"to":[{"name":"a\nb","address":"a@example.org"}]}`, 422, "mail.bad_address"},
		"an address with a name":  {`{"to":[{"address":"Boss <a@example.org>"}]}`, 422, "mail.bad_address"},
		"two addresses":           {`{"cc":[{"address":"a@example.org, b@example.org"}]}`, 422, "mail.bad_address"},
		"no address":              {`{"to":[{"name":"Ben"}]}`, 422, "mail.bad_address"},
		"too many":                {`{"to":[` + many + `]}`, 422, "mail.too_many"},
		"a file of two places":    {`{"files":[{"upload":"u","message":"m1"}]}`, 400, "mail.bad_request"},
		"a file of none":          {`{"files":[{"name":"x"}]}`, 400, "mail.bad_request"},
		"an upload, whole":        {`{"files":[{"upload":"u","whole":true}]}`, 400, "mail.bad_request"},
		"the second whole one":    {`{"files":[{"message":"m1","whole":true,"file":1}]}`, 400, "mail.bad_request"},
		"a mark in an address":    {`{"to":[{"address":"a\u202Eb@example.org"}]}`, 422, "mail.bad_address"},
		"a file name of lines":    {`{"files":[{"upload":"u","name":"a\nb"}]}`, 400, "mail.bad_request"},
	} {
		if resp, body := b.do("POST", "draft", "ana", c.ask); resp.StatusCode != c.code || errorName(body) != c.name {
			t.Errorf("%s: %d %s; want %d %s", what, resp.StatusCode, body, c.code, c.name)
		}
	}
	if len(b.box.drafts) != 1 {
		t.Errorf("a refused draft was written: %+v", b.box.drafts[1:])
	}
}

// TestASendIsOneAtATimeAndCounted: two sends of a mailbox at once are one and
// a refusal; thirty an hour are taken, a refused one not counted; another
// mailbox has its own count; and an hour later there is room.
func TestASendIsOneAtATimeAndCounted(t *testing.T) {
	l := DefaultLimits()
	l.Minute, l.Hour = 1000, 3
	b := newBench(t, l)
	at := time.Unix(1_000_000, 0)
	b.srv.now = func() time.Time { return at }
	b.box.hold = make(chan struct{})
	first := make(chan int)
	go func() { resp, _ := b.do("POST", "send", "ana", `{"id":"d1"}`); first <- resp.StatusCode }()
	for {
		b.srv.mu.Lock()
		on := b.srv.sends["ana@example.net"]
		b.srv.mu.Unlock()
		if on {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if resp, body := b.do("POST", "send", "ana", `{"id":"d1"}`); resp.StatusCode != 503 || errorName(body) != "mail.busy" {
		t.Errorf("a second at once: %d %s", resp.StatusCode, body)
	}
	close(b.box.hold)
	if code := <-first; code != 200 {
		t.Fatalf("the first: %d", code)
	}
	b.box.err = provider.ErrNotADraft
	for range 5 {
		if resp, body := b.do("POST", "send", "ana", `{"id":"d1"}`); resp.StatusCode != 409 || errorName(body) != "mail.not_a_draft" {
			t.Errorf("sent already: %d %s", resp.StatusCode, body)
		}
	}
	b.box.err = errors.New("no answer came")
	if resp, _ := b.do("POST", "send", "ben", `{"id":"d0"}`); resp.StatusCode != 503 || len(b.srv.sent["ben@example.net"]) != 1 {
		t.Errorf("a send whose answer was lost: %d, counted %d times; want once", resp.StatusCode, len(b.srv.sent["ben@example.net"]))
	}
	b.box.err = nil
	for i := range 4 {
		at = at.Add(time.Minute)
		resp, body := b.do("POST", "send", "ana", fmt.Sprintf(`{"id":"e%d"}`, i))
		if want := map[bool]int{true: 200, false: 429}[i < 2]; resp.StatusCode != want {
			t.Errorf("send %d of the hour: %d %s; want %d", i+2, resp.StatusCode, body, want)
		}
	}
	if resp, _ := b.do("POST", "send", "ben", `{"id":"d1"}`); resp.StatusCode != 200 {
		t.Errorf("another mailbox: %d", resp.StatusCode)
	}
	at = at.Add(56 * time.Minute) // the first is an hour ago, the others are not
	for i, want := range []int{200, 429} {
		if resp, _ := b.do("POST", "send", "ana", `{"id":"f"}`); resp.StatusCode != want {
			t.Errorf("an hour on, %d: %d; want %d", i, resp.StatusCode, want)
		}
	}
	at = at.Add(2 * time.Hour)
	if !b.srv.maySend("nobody") || len(b.srv.sent) != 0 {
		t.Errorf("mailboxes that sent nothing for an hour are still kept: %v", b.srv.sent)
	}
	if len(b.box.sent) != 5 || b.box.sent[0] != "ana@example.net d1" {
		t.Errorf("sent: %v", b.box.sent)
	}
}

// TestMessagesAreFiledMarkedAndRemoved: each operation takes what is its own
// and nothing else.
func TestMessagesAreFiledMarkedAndRemoved(t *testing.T) {
	b := newBench(t, DefaultLimits())
	for _, c := range [][3]string{{"move", `{"ids":["a","b"],"folder":"f"}`, "move [a b] f"}, {"mark", `{"ids":["a"],"seen":true}`, "mark [a] true false"}, {"delete", `{"ids":["a"]}`, "delete [a]"}} {
		if resp, body := b.do("POST", c[0], "ana", c[1]); resp.StatusCode != 200 || b.box.changes[len(b.box.changes)-1] != c[2] {
			t.Errorf("%s: %d %s, %q", c[0], resp.StatusCode, body, b.box.changes)
		}
	}
	n := len(b.box.changes)
	lots := `["` + strings.Repeat(`a","`, provider.MaxChanged) + `a"]`
	for _, c := range [][2]string{{"move", `{"ids":["a"]}`}, {"move", `{"ids":[],"folder":"f"}`}, {"mark", `{"ids":["a"]}`}, {"mark", `{"ids":["a"],"folder":"f","seen":true}`},
		{"delete", `{"ids":["a"],"folder":"f"}`}, {"delete", `{}`}, {"delete", `{"ids":` + lots + `}`}} {
		if resp, _ := b.do("POST", c[0], "ana", c[1]); resp.StatusCode != 400 {
			t.Errorf("%s %.40s: %d", c[0], c[1], resp.StatusCode)
		}
	}
	if len(b.box.changes) != n {
		t.Errorf("a refused one was done: %v", b.box.changes[n:])
	}
}

// TestAnUploadIsATransfer: asked of the core as a call, whole or not at all,
// within its size and its places.
func TestAnUploadIsATransfer(t *testing.T) {
	b := newBench(t, Limits{Minute: 100, Hour: 1, Each: 1, All: 1, Calls: 1, Stall: time.Second})
	file := strings.Repeat("a file", 1<<16)
	if resp, body := b.do("POST", "upload", "ana", file); resp.StatusCode != 200 || !strings.Contains(body, `"upload":"blob"`) || b.box.up != file {
		t.Errorf("an upload: %d %s, %d bytes", resp.StatusCode, body, len(b.box.up))
	}
	if !b.core.asked[0].Call {
		t.Error("the core is not told that it is a call")
	}
	r, _ := http.NewRequest("POST", b.ts.URL+Prefix+"upload", struct{ *strings.Reader }{strings.NewReader("x")}) // no length known
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "ana"})
	if resp, err := http.DefaultClient.Do(r); err != nil || resp.StatusCode != http.StatusLengthRequired {
		t.Errorf("no length: %v, %v", resp, err)
	}
	if resp, _ := b.do("POST", "upload", "ana", strings.Repeat("a", provider.MaxUpload+1)); resp.StatusCode != 413 {
		t.Errorf("too large: %d", resp.StatusCode)
	}
	who := session{}
	b.srv.take(who)
	if resp, body := b.do("POST", "upload", "ana", "x"); resp.StatusCode != 503 || errorName(body) != "mail.busy" {
		t.Errorf("no place: %d %s", resp.StatusCode, body)
	}
}

// TestWhyNothingWasKeptOrSent: a full mailbox and one that may not send are
// errors of their own, and a send that was refused is not counted.
func TestWhyNothingWasKeptOrSent(t *testing.T) {
	b := newBench(t, DefaultLimits())
	for err, want := range map[error][2]any{provider.ErrFull: {507, "mail.full"}, provider.ErrMayNotSend: {403, "mail.may_not_send"}} {
		b.box.err = err
		if resp, body := b.do("POST", "send", "ana", `{"id":"d1"}`); resp.StatusCode != want[0] || errorName(body) != want[1] {
			t.Errorf("%v: %d %s", err, resp.StatusCode, body)
		}
	}
	if n := len(b.srv.sent["ana@example.net"]); n != 0 {
		t.Errorf("%d were counted as sent", n)
	}
}

// TestASendSaysWhomItMissed: one that went to nobody is an answer and no
// error, for the page has to say to whom. It counts as one of the hour all the
// same: else a member could ask without end which mailboxes there are.
func TestASendSaysWhomItMissed(t *testing.T) {
	b := newBench(t, DefaultLimits())
	for _, c := range []struct {
		of      provider.Outcome
		want    string
		counted int
	}{
		{provider.Outcome{Draft: true, Missed: []provider.Missed{{Address: "a@example.org", Later: true}}}, `{"sent":false,"draft":true,"filed":false,"missed":[{"address":"a@example.org","later":true}]}`, 1},
		{provider.Outcome{Sent: true, Filed: true}, `{"sent":true,"draft":false,"filed":true,"missed":[]}`, 2},
	} {
		b.box.outcome = &c.of
		resp, body := b.do("POST", "send", "ana", `{"id":"d1"}`)
		if n := len(b.srv.sent["ana@example.net"]); resp.StatusCode != 200 || strings.TrimSpace(body) != c.want || n != c.counted {
			t.Errorf("%+v: %d %s, %d counted; want %s, %d", c.of, resp.StatusCode, body, n, c.want, c.counted)
		}
	}
}
