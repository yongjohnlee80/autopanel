package stalwart

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"net"
	"sync/atomic"
)

// fakeMailbox answers each method with what a test gives it, and keeps what
// was asked.
func fakeMailbox(t *testing.T, answer func(method string, args map[string]any) any) (provider.Mailbox, *[]map[string]any) {
	t.Helper()
	var asked []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "ana@example.net" || p != "app_secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			asked = append(asked, map[string]any{"path": r.URL.EscapedPath()})
			_, _ = io.WriteString(w, "the bytes")
			return
		}
		var q struct {
			MethodCalls [][3]json.RawMessage `json:"methodCalls"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		var method string
		args := map[string]any{}
		_ = json.Unmarshal(q.MethodCalls[0][0], &method)
		_ = json.Unmarshal(q.MethodCalls[0][1], &args)
		args["method"] = method
		asked = append(asked, args)
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{method, answer(method, args), "c"}}})
	}))
	t.Cleanup(ts.Close)
	return Product{}.Mailbox(ts.URL, "acc", "ana@example.net", "app_secret"), &asked
}

func part(id, kind string) map[string]any {
	return map[string]any{"partId": id, "blobId": "blob" + id, "type": kind, "size": 3, "name": nil}
}

// TestEveryCallIsOfTheMailboxsOwnAccount: whatever is asked, the account is the
// one the reader was made for, and an id that is no id is sent nowhere.
func TestEveryCallIsOfTheMailboxsOwnAccount(t *testing.T) {
	ctx := context.Background()
	m, asked := fakeMailbox(t, func(method string, args map[string]any) any {
		if method == "Email/query" {
			return map[string]any{"ids": []string{"b", "a", "gone"}, "total": 9}
		}
		return map[string]any{"list": []any{
			map[string]any{"id": "a", "blobId": "raw", "attachments": []any{part("1", "text/plain")}, "keywords": map[string]bool{"$seen": true}},
			map[string]any{"id": "b"}}}
	})
	if _, err := m.Folders(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := m.List(ctx, "inbox", "words", 50)
	if err != nil || p.Total != 9 || len(p.Messages) != 2 || p.Messages[0].ID != "b" || p.Messages[1].ID != "a" || !p.Messages[1].Seen {
		t.Fatalf("the page: %+v, %v; want b then a, in the query's order", p, err)
	}
	for _, a := range *asked {
		if a["accountId"] != "acc" {
			t.Errorf("asked of another account: %v", a)
		}
	}
	n := len(*asked)
	for _, id := range []string{"", "../x", "a b", "a/b", strings.Repeat("a", 256), "a\n"} {
		if _, err := m.Message(ctx, id); !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("Message(%q): %v", id, err)
		}
		if _, _, err := m.File(ctx, id, 0); !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("File(%q): %v", id, err)
		}
		if _, err := m.List(ctx, id, "", 0); id != "" && !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("List(%q): %v", id, err)
		}
	}
	if len(*asked) != n+2 { // List of folder "" is every folder's
		t.Errorf("an id that is none was sent on: %v", (*asked)[n:])
	}
}

// TestAMessagesBodyIsBoundedHoweverManyPartsItHas: the length asked is shared
// among a message's parts, at most MaxBodyParts are taken, and a server that
// answers more is not believed.
func TestAMessagesBodyIsBoundedHoweverManyPartsItHas(t *testing.T) {
	ctx := context.Background()
	for _, n := range []int{1, 3, 200} {
		var parts []any
		values := map[string]any{}
		for i := range n {
			id := fmt.Sprint(i)
			parts = append(parts, part(id, "text/plain"))
			values[id] = map[string]any{"value": strings.Repeat("é", 1000), "isTruncated": false}
		}
		m, asked := fakeMailbox(t, func(string, map[string]any) any {
			return map[string]any{"list": []any{map[string]any{"id": "a", "textBody": parts, "bodyValues": values}}}
		})
		got, err := m.Message(ctx, "a")
		if err != nil || len(got.Text) != min(n, provider.MaxBodyParts)*2000 || got.Cut != (n > provider.MaxBodyParts) {
			t.Errorf("%d parts: %d bytes, cut %v, %v", n, len(got.Text), got.Cut, err)
		}
		if most := (*asked)[1]["maxBodyValueBytes"].(float64); int(most)*n > provider.MaxText {
			t.Errorf("%d parts: %v bytes asked of each", n, most)
		}
	}
	m, _ := fakeMailbox(t, func(string, map[string]any) any {
		return map[string]any{"list": []any{map[string]any{"id": "a", "textBody": []any{part("1", "text/plain")},
			"bodyValues": map[string]any{"1": map[string]any{"value": strings.Repeat("é", provider.MaxText)}}}}}
	})
	if got, err := m.Message(ctx, "a"); err != nil || len(got.Text) > provider.MaxText || !got.Cut {
		t.Errorf("a server that gives more than asked: %d bytes, cut %v, %v", len(got.Text), got.Cut, err)
	}
	m, _ = fakeMailbox(t, func(string, map[string]any) any {
		return map[string]any{"list": []any{map[string]any{"id": "a", "preview": strings.Repeat("x", mailboxAnswer)}}}
	})
	if _, err := m.Message(ctx, "a"); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("an answer past its bound: %v; want ErrTooLarge", err)
	}
}

// TestTheMailboxsSecretFollowsNoRedirect: a server that points elsewhere is an
// error, and nothing is sent there.
func TestTheMailboxsSecretFollowsNoRedirect(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer ts.Close()
	if _, err := (Product{}).Mailbox(ts.URL, "acc", "ana@example.net", "s").Folders(context.Background()); err == nil || reached {
		t.Errorf("a redirect: %v, followed %v", err, reached)
	}
}

// liveMailboxes opens mailboxes of a real Stalwart, each with an app password
// made for webmail, and a way to put a message in: see TestStalwartConforms for
// its environment. more are the keywords it is put in with.
func liveMailboxes(t *testing.T) (open func(local string) (box provider.Mailbox, put func(msg string, more ...string) string)) {
	t.Helper()
	base, keyFile := os.Getenv("AUTOPANEL_TEST_STALWART"), os.Getenv("AUTOPANEL_TEST_STALWART_KEY")
	if base == "" || keyFile == "" {
		t.Skip("needs a throwaway Stalwart: AUTOPANEL_TEST_STALWART and AUTOPANEL_TEST_STALWART_KEY")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	srv := Product{}.Client(base, func(context.Context) (string, error) { return strings.TrimSpace(string(raw)), nil })
	d, err := srv.AddDomain(ctx, "mailbox-test.example.net")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.RemoveDomain(context.Background(), d.ID) })
	return func(local string) (box provider.Mailbox, put func(msg string, more ...string) string) {
		id, err := srv.AddAccount(ctx, provider.NewAccount{Local: local, DomainID: d.ID, Quota: 1 << 30, AppPasswords: 5})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = srv.RemoveAccount(context.Background(), id) })
		user := local + "@mailbox-test.example.net"
		_, own, err := srv.AddAppPassword(ctx, id, "puts the messages in", time.Now().Add(time.Hour), 5)
		if err != nil {
			t.Fatal(err)
		}
		// Podman's own networks, where a request to a published port comes from.
		_, scoped, err := srv.AddScopedAppPassword(ctx, id, "reads them", provider.Scope{Use: provider.UseWebmail, From: "10.0.0.0/8"}, time.Now().Add(time.Hour), 5)
		if err != nil {
			t.Fatal(err)
		}
		c := NewClient(base, Basic(user, own))
		box = Product{}.Mailbox(base, id, user, scoped)
		return box, func(msg string, more ...string) string {
			keywords := map[string]bool{}
			for _, k := range more {
				keywords[k] = true
			}
			fs, err := box.Folders(ctx)
			i := slices.IndexFunc(fs, func(f provider.Folder) bool { return f.Role == "inbox" })
			if err != nil || i < 0 {
				t.Fatalf("the folders: %+v, %v; want an inbox", fs, err)
			}
			blob, err := c.upload(ctx, id, []byte(strings.ReplaceAll(msg, "\n", "\r\n")))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Created    map[string]struct{ ID string }
				NotCreated map[string]any
			}
			if err := c.callUsing(ctx, mailUsing, "Email/import", map[string]any{"accountId": id, "emails": map[string]any{"m": map[string]any{
				"blobId": blob, "mailboxIds": map[string]bool{fs[i].ID: true}, "keywords": keywords}}}, &got); err != nil || got.Created["m"].ID == "" {
				t.Fatalf("putting a message in: %+v, %v", got, err)
			}
			return got.Created["m"].ID
		}
	}
}

// TestAStalwartMailboxIsRead: folders, a list, a search, and messages of each
// shape, on a real server.
func TestAStalwartMailboxIsRead(t *testing.T) {
	open, ctx := liveMailboxes(t), context.Background()
	box, put := open("ana")
	other, putOther := open("ben")

	file := "a file, its bytes\x00\xff"
	id := put(`From: Ben <ben@example.org>
To: ana@mailbox-test.example.net
Cc: "C, D" <c@example.org>
Subject: =?utf-8?q?Gr=C3=BC=C3=9Fe?=
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary=o

--o
Content-Type: multipart/alternative; boundary=i

--i
Content-Type: text/plain; charset=utf-8

Hello, wombat.
--i
Content-Type: text/html; charset=utf-8

<p onclick="x()">Hello, <b>wombat</b>.</p>
--i--
--o
Content-Type: application/pdf; name="../a.pdf"
Content-Disposition: attachment; filename="../a.pdf"
Content-Transfer-Encoding: base64

` + base64.StdEncoding.EncodeToString([]byte(file)) + `
--o--
`)
	got, err := box.Message(ctx, id)
	if err != nil || got.Subject != "Grüße" || !strings.Contains(got.Text, "Hello, wombat.") || strings.Contains(got.Text, "<") || got.Cut || !got.HasHTML || got.Seen ||
		len(got.From) != 1 || got.From[0] != (provider.Person{Name: "Ben", Address: "ben@example.org"}) || len(got.Cc) != 1 || got.Cc[0].Name != "C, D" || len(got.Folders) != 1 {
		t.Errorf("the message: %+v, %v", got, err)
	}
	if len(got.Files) != 1 || got.Files[0].Type != "application/pdf" || got.Files[0].Size != int64(len(file)) {
		t.Errorf("its files: %+v", got.Files)
	}
	if h, err := box.HTML(ctx, id); err != nil || !strings.Contains(h, "<b>wombat</b>") {
		t.Errorf("its HTML: %q, %v", h, err)
	}
	read := func(b io.ReadCloser, err error) string {
		t.Helper()
		if err != nil {
			t.Error(err)
			return ""
		}
		defer b.Close()
		all, err := io.ReadAll(b)
		if err != nil {
			t.Error(err)
		}
		return string(all)
	}
	_, b, err := box.File(ctx, id, 0)
	if s := read(b, err); s != file {
		t.Errorf("the file's bytes: %q", s)
	}
	size, b, err := box.Raw(ctx, id)
	if s := read(b, err); int64(len(s)) != size || !strings.Contains(s, "Subject: =?utf-8") {
		t.Errorf("the message as received: %d bytes of %d", len(s), size)
	}
	if _, _, err := box.File(ctx, id, 1); !errors.Is(err, provider.ErrNoMessage) {
		t.Errorf("a file it does not have: %v", err)
	}

	// A long text, and a hundred parts of a long text each: both bounded.
	head := "From: b@example.org\nTo: ana@mailbox-test.example.net\nSubject: long\nMIME-Version: 1.0\n"
	long := put(head + "Content-Type: text/plain\n\n" + strings.Repeat("0123456789abcde\n", 1<<17))
	if got, err := box.Message(ctx, long); err != nil || !got.Cut || len(got.Text) > provider.MaxText || len(got.Text) < provider.MaxText/2 || got.HasHTML {
		t.Errorf("a text of 2 MiB: %d bytes, cut %v, HTML %v, %v", len(got.Text), got.Cut, got.HasHTML, err)
	}
	many := head + "Content-Type: multipart/mixed; boundary=o\n\n"
	for range 100 {
		many += "--o\nContent-Type: text/plain\nContent-Disposition: inline\n\n" + strings.Repeat("0123456789abcde\n", 1<<12) + "\n"
	}
	if got, err := box.Message(ctx, put(many+"--o--\n")); err != nil || !got.Cut || len(got.Text) > provider.MaxText {
		t.Errorf("a hundred parts of 64 KiB: %d bytes, cut %v, %v", len(got.Text), got.Cut, err)
	}

	// Headers no answer has room for: the message is there without them. The
	// server may also not take it in, or cut them itself.
	// This one takes in at most 512 KiB of headers, which short addresses make
	// several times that much JSON.
	crowd := "To: " + strings.TrimSuffix(strings.Repeat(strings.Repeat("a@b.c,", 10)+"\n ", 7_500), ",\n ") + "\n"
	wide := put("From: b@example.org\n" + crowd + "Subject: a crowd\nMIME-Version: 1.0\nContent-Type: text/plain\n\nhello\n")
	if p, err := box.List(ctx, "", "", 0); err != nil || len(p.Messages) != 4 || !slices.ContainsFunc(p.Messages, func(h provider.Head) bool { return h.ID == wide }) {
		t.Errorf("a list with a message to a crowd: %d messages, %v", len(p.Messages), err)
	} else {
		for _, h := range p.Messages {
			t.Logf("listed: %s, bare %v, %d recipients, %d bytes", h.Subject, h.Bare, len(h.To), h.Size)
		}
	}
	if _, err := box.Message(ctx, wide); err != nil && !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("that message opened: %v", err)
	}

	// The list, its order, a search, and a page past the end. The search's
	// index is the server's to make, a moment later.
	p, err := box.List(ctx, got.Folders[0], "", 0)
	if err != nil || p.Total != 4 || len(p.Messages) != 4 {
		t.Errorf("the list: %d of %d, %v", len(p.Messages), p.Total, err)
	}
	if p, err := box.List(ctx, "", "", 4); err != nil || len(p.Messages) != 0 {
		t.Errorf("past the end: %d, %v", len(p.Messages), err)
	}
	found := false
	for range 40 {
		p, err := box.List(ctx, "", "wombat", 0)
		if err != nil {
			t.Fatal(err)
		}
		if found = len(p.Messages) == 1 && p.Messages[0].ID == id && p.Messages[0].Attachments; found {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !found {
		t.Error("a word of the message does not find it")
	}

	// Another mailbox's: its message is not this one's, by any call; and its
	// secret does not open this one's account.
	secret := putOther(head + "\nBen's own.\n")
	secret2 := putOther(head + "\nBen's second.\n")
	theirs, err := other.Message(ctx, secret2)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{secret, secret2, "zzzzzz"} {
		got, err := box.Message(ctx, x)
		if err == nil && strings.Contains(got.Text, "Ben's") || err != nil && !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("another mailbox's message %s: %q, %v", x, got.Text, err)
		}
	}
	mine, own := box.(*mailbox), other.(*mailbox)
	crossed := &mailbox{base: mine.base, account: own.account, address: mine.address, secret: mine.secret}
	if fs, err := crossed.Folders(ctx); err == nil {
		t.Errorf("one mailbox's app password lists another's folders: %+v", fs)
	}
	if got, err := crossed.Message(ctx, theirs.ID); err == nil {
		t.Errorf("and reads its message: %+v", got)
	}
}

// TestOneMessageDoesNotHideAPage: messages whose headers are larger than an
// answer may be are listed without them, and the others as ever, in the order
// of the list.
func TestOneMessageDoesNotHideAPage(t *testing.T) {
	ids := make([]string, provider.PageSize)
	for i := range ids {
		ids[i] = fmt.Sprintf("m%02d", i)
	}
	huge := map[string]bool{"m00": true, "m07": true, "m49": true}
	calls := 0
	m, _ := fakeMailbox(t, func(method string, args map[string]any) any {
		if method == "Email/query" {
			return map[string]any{"ids": ids, "total": len(ids)}
		}
		calls++
		withHeads := slices.Contains(args["properties"].([]any), any("to"))
		var list []any
		for _, id := range args["ids"].([]any) {
			e := map[string]any{"id": id, "size": 5}
			if withHeads {
				e["subject"] = "of " + id.(string)
				if huge[id.(string)] {
					e["to"] = []any{map[string]any{"email": strings.Repeat("a", mailboxAnswer)}}
				}
			}
			list = append(list, e)
		}
		return map[string]any{"list": list}
	})
	p, err := m.List(context.Background(), "", "", 0)
	if err != nil || len(p.Messages) != len(ids) {
		t.Fatalf("%d messages, %v", len(p.Messages), err)
	}
	for i, h := range p.Messages {
		if h.ID != ids[i] || h.Bare != huge[h.ID] || h.Bare != (h.Subject == "") || h.Size != 5 {
			t.Errorf("message %d: %+v", i, h)
		}
	}
	if calls > 45 {
		t.Errorf("%d calls for a page", calls)
	}
}

// TestAPageOfCrowdsIsNotKeptWhole: fifty messages, each to as many people as an
// answer holds, cost the memory of a few answers and not of fifty.
func TestAPageOfCrowdsIsNotKeptWhole(t *testing.T) {
	ids := make([]string, provider.PageSize)
	for i := range ids {
		ids[i] = fmt.Sprintf("m%02d", i)
	}
	crowd := make([]any, 20_000)
	for i := range crowd {
		crowd[i] = map[string]any{"email": "a@b.c"}
	}
	var live uint64
	m, _ := fakeMailbox(t, func(method string, args map[string]any) any {
		if method == "Email/query" {
			return map[string]any{"ids": ids, "total": len(ids)}
		}
		asked := args["ids"].([]any)
		if len(asked) > 1 { // larger than an answer may be, without the cost of making it
			return map[string]any{"list": []any{map[string]any{"id": asked[0], "preview": strings.Repeat("x", mailboxAnswer)}}}
		}
		var s runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&s)
		live = max(live, s.HeapAlloc)
		return map[string]any{"list": []any{map[string]any{"id": asked[0], "to": crowd}}}
	})
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	p, err := m.List(context.Background(), "", "", 0)
	if err != nil || len(p.Messages) != len(ids) || len(p.Messages[9].To) != provider.MaxPeople || p.Messages[9].Bare {
		t.Fatalf("%d messages, %v", len(p.Messages), err)
	}
	if grown := int64(live) - int64(before.HeapAlloc); grown > 12<<20 {
		t.Errorf("%d MiB were live while the page was read", grown>>20)
	}
}

// TestAStalwartMailboxIsWritten: a draft made, replaced and sent on a real
// server, and what its recipient gets; what may not be sent; and messages
// filed, marked and removed.
func TestAStalwartMailboxIsWritten(t *testing.T) {
	open, ctx := liveMailboxes(t), context.Background()
	const at = "@mailbox-test.example.net"
	ana, put := open("ana")
	ben, _ := open("ben")
	eve, _ := open("eve")
	folder := func(m provider.Mailbox, role string) string {
		t.Helper()
		fs, err := m.Folders(ctx)
		i := slices.IndexFunc(fs, func(f provider.Folder) bool { return f.Role == role })
		if err != nil || i < 0 {
			t.Fatalf("no %s among %+v, %v", role, fs, err)
		}
		return fs[i].ID
	}
	all := func(m provider.Mailbox, id string) string {
		t.Helper()
		_, b, err := m.Raw(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		raw, err := io.ReadAll(b)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	asked := put("From: Ben <ben" + at + ">\nTo: ana" + at + "\nSubject: Lunch?\nMessage-ID: <second@example.org>\nReferences: <first@example.org>\nMIME-Version: 1.0\n" +
		"Content-Type: text/plain\n\nAt one?\n")
	bytes := strings.Repeat("a file\x00\xff", 1<<16)
	up, err := ana.Upload(ctx, strings.NewReader(bytes), int64(len(bytes)))
	if err != nil {
		t.Fatalf("an upload: %v", err)
	}
	d := provider.Draft{Answers: asked, To: []provider.Person{{Name: "Ben, \"B\"", Address: "ben" + at}}, Bcc: []provider.Person{{Address: "eve" + at}},
		Subject: "Re: Lunch? Grüße", Text: "Yes.\n.\nFrom here.\n", Files: []provider.DraftFile{{Upload: up, Name: "naïve.bin", Type: "application/octet-stream"}}}
	first, err := ana.SaveDraft(ctx, d)
	if err != nil {
		t.Fatalf("a draft: %v", err)
	}
	d.Replaces, d.Text, d.Files = first, d.Text+"Ana\n", []provider.DraftFile{{Message: first, N: 0}}
	second, err := ana.SaveDraft(ctx, d)
	if err != nil || second == first {
		t.Fatalf("the draft saved again: %q, %v", second, err)
	}
	if _, err := ana.Message(ctx, first); !errors.Is(err, provider.ErrNoMessage) {
		t.Errorf("the draft it replaced: %v; want it gone", err)
	}
	if m, err := ana.Message(ctx, second); err != nil || !m.Draft || len(m.Folders) != 1 || m.Folders[0] != folder(ana, "drafts") || len(m.Files) != 1 || m.Files[0].Name != "naïve.bin" ||
		len(m.From) != 1 || m.From[0].Address != "ana"+at || len(m.Bcc) != 1 {
		t.Fatalf("the draft: %+v, %v", m, err)
	}
	if o, err := ana.Send(ctx, second); err != nil || !o.Sent || !o.Filed || len(o.Missed) != 0 {
		t.Fatalf("sending: %+v, %v", o, err)
	}
	if _, err := ana.Send(ctx, second); !errors.Is(err, provider.ErrNotADraft) {
		t.Errorf("sending it again: %v; want ErrNotADraft", err)
	}
	if m, err := ana.Message(ctx, second); err != nil || m.Draft || len(m.Folders) != 1 || m.Folders[0] != folder(ana, "sent") {
		t.Errorf("after it is sent: %+v, %v; want it with the sent ones", m, err)
	}
	arrived := func(m provider.Mailbox, who string) string {
		t.Helper()
		for range 60 {
			p, err := m.List(ctx, folder(m, "inbox"), "", 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Messages) > 1 {
				t.Fatalf("%s got %d messages for one", who, len(p.Messages))
			}
			if len(p.Messages) == 1 {
				return p.Messages[0].ID
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("nothing arrived for %s", who)
		return ""
	}
	id := arrived(ben, "ben")
	m, err := ben.Message(ctx, id)
	if err != nil || m.Subject != d.Subject || strings.TrimSpace(strings.ReplaceAll(m.Text, "\r", "")) != strings.TrimSpace(d.Text) || m.From[0].Address != "ana"+at || m.To[0] != d.To[0] || len(m.Files) != 1 {
		t.Errorf("what ben got: %+v, %v", m, err)
	}
	_, b, err := ben.File(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(b); string(got) != bytes {
		t.Errorf("the file came as %d bytes of %d", len(got), len(bytes))
	}
	_ = b.Close()
	raw := all(ben, id)
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	if low := strings.ToLower(head); strings.Contains(low, "bcc:") || strings.Contains(low, "eve") {
		t.Errorf("ben is told of the hidden recipient:\n%s", head)
	}
	if !strings.Contains(head, "In-Reply-To: <second@example.org>") || !strings.Contains(head, "<first@example.org>") {
		t.Errorf("it answers no message:\n%s", head)
	}
	if e, err := eve.Message(ctx, arrived(eve, "eve")); err != nil || e.Subject != d.Subject {
		t.Errorf("the hidden recipient got %+v, %v", e, err)
	}

	// What may not be sent.
	forged := "To: ben" + at + "\nSubject: x\nMIME-Version: 1.0\nContent-Type: text/plain\n\nx\n"
	for what, c := range map[string]struct {
		msg  string
		want error
	}{
		"from someone else":      {"From: boss@example.org\n" + forged, provider.ErrNotOwnDraft},
		"from two":               {"From: ana" + at + ", boss@example.org\n" + forged, provider.ErrNotOwnDraft},
		"with another sender":    {"From: ana" + at + "\nSender: boss@example.org\n" + forged, provider.ErrNotOwnDraft},
		"with answers elsewhere": {"From: ana" + at + "\nReply-To: boss@example.org\n" + forged, provider.ErrNotOwnDraft},
		"to nobody":              {"From: ana" + at + "\nSubject: x\nMIME-Version: 1.0\nContent-Type: text/plain\n\nx\n", provider.ErrNoRecipient},
	} {
		if _, err := ana.Send(ctx, put(c.msg, "$draft")); !errors.Is(err, c.want) {
			t.Errorf("a draft %s: %v; want %v", what, err, c.want)
		}
	}
	if _, err := ana.Send(ctx, asked); !errors.Is(err, provider.ErrNotADraft) {
		t.Errorf("a message that is no draft: %v", err)
	}
	if _, err := ana.SaveDraft(ctx, provider.Draft{Replaces: asked}); !errors.Is(err, provider.ErrNotADraft) {
		t.Errorf("a draft in the place of a message: %v", err)
	}
	if _, err := ana.Message(ctx, asked); err != nil {
		t.Errorf("that message is gone: %v", err)
	}
	if _, err := ana.SaveDraft(ctx, provider.Draft{Files: []provider.DraftFile{{Upload: "nosuchblob", Name: "x"}}}); !errors.Is(err, provider.ErrGone) {
		t.Errorf("a file that is not kept: %v; want ErrGone", err)
	}
	if _, err := ana.SaveDraft(ctx, provider.Draft{Files: []provider.DraftFile{{Message: id}}}); err == nil {
		t.Error("a file of another mailbox's message was taken")
	}

	// Filed, marked, removed.
	yes, no := true, false
	if err := ana.Mark(ctx, []string{asked}, &yes, &yes); err != nil {
		t.Fatal(err)
	}
	if m, _ := ana.Message(ctx, asked); !m.Seen || !m.Flagged {
		t.Errorf("marked: %+v", m.Head)
	}
	if err := ana.Mark(ctx, []string{asked}, &no, nil); err != nil {
		t.Fatal(err)
	}
	if m, _ := ana.Message(ctx, asked); m.Seen || !m.Flagged {
		t.Errorf("unread again: %+v", m.Head)
	}
	if err := ana.Move(ctx, []string{asked}, folder(ana, "junk")); err != nil {
		t.Fatal(err)
	}
	if m, _ := ana.Message(ctx, asked); len(m.Folders) != 1 || m.Folders[0] != folder(ana, "junk") {
		t.Errorf("moved: %v", m.Folders)
	}
	if err := ana.Mark(ctx, []string{first, asked}, &yes, nil); err != nil { // first is long gone
		t.Errorf("marking one that is gone, and one that is there: %v", err)
	}
	if m, _ := ana.Message(ctx, asked); !m.Seen {
		t.Error("the one that is there is not marked")
	}
	if err := ana.Move(ctx, []string{asked}, "zzzz"); err == nil {
		t.Error("moved to a folder that is not there")
	}
	for i := range 2 {
		if err := ana.Delete(ctx, []string{asked}); err != nil {
			t.Fatal(err)
		}
		m, err := ana.Message(ctx, asked)
		if i == 0 && (err != nil || len(m.Folders) != 1 || m.Folders[0] != folder(ana, "trash")) {
			t.Errorf("deleted once: %v, %v; want it in the trash", m.Folders, err)
		}
		if i == 1 && !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("deleted from the trash: %v; want it gone", err)
		}
	}
}

// TestASentMessageIsADraftNoMore: the message went out and could not be filed.
// The draft's mark is taken off by itself, and when that fails too it is said:
// sent once more, it would go out twice.
func TestASentMessageIsADraftNoMore(t *testing.T) {
	refuse := map[string]any{"notUpdated": map[string]any{"d": map[string]any{"type": "overQuota"}}}
	for name, c := range map[string]struct {
		then      []any // what follows the submission's answer
		mark      any   // the answer when the mark alone is taken off
		filed     bool
		markAsked bool
	}{
		"filed":                 {[]any{[]any{"Email/set", map[string]any{"updated": map[string]any{"d": nil}}, "c"}}, nil, true, false},
		"refused, then marked":  {[]any{[]any{"Email/set", refuse, "c"}}, map[string]any{}, true, true},
		"no answer, marked":     {nil, map[string]any{}, true, true},
		"an error, marked":      {[]any{[]any{"error", map[string]any{"type": "serverFail"}, "c"}}, map[string]any{}, true, true},
		"refused, and not even": {[]any{[]any{"Email/set", refuse, "c"}}, refuse, false, true},
	} {
		asked := false
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var q struct{ MethodCalls [][3]json.RawMessage }
			_ = json.NewDecoder(r.Body).Decode(&q)
			var method string
			_ = json.Unmarshal(q.MethodCalls[0][0], &method)
			answer, then := any(nil), []any(nil)
			switch method {
			case "Email/get":
				answer = map[string]any{"list": []any{map[string]any{"id": "d", "keywords": map[string]bool{"$draft": true}, "from": []any{map[string]any{"email": "ana@example.net"}}, "to": []any{map[string]any{"email": "b@example.org"}}}}}
			case "Identity/get":
				answer = map[string]any{"list": []any{map[string]any{"id": "i", "email": "ana@example.net"}}}
			case "Mailbox/get":
				answer = map[string]any{"list": []any{map[string]any{"id": "s", "role": "sent"}}}
			case "EmailSubmission/set":
				answer, then = map[string]any{"created": map[string]any{"s": map[string]any{"id": "x"}}}, c.then
			case "Email/set":
				answer, asked = c.mark, true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": append([]any{[]any{method, answer, "c"}}, then...)})
		}))
		o, err := (Product{}).Mailbox(ts.URL, "acc", "ana@example.net", "s").Send(context.Background(), "d")
		ts.Close()
		if err != nil || !o.Sent || o.Filed != c.filed || asked != c.markAsked {
			t.Errorf("%s: %+v, the mark asked %v, %v; want filed %v, %v", name, o, asked, err, c.filed, c.markAsked)
		}
	}
}

// TestWhatAStrangerNamedIsPlain: a forwarded file's name and type go into a
// message of this mailbox's.
func TestWhatAStrangerNamedIsPlain(t *testing.T) {
	for in, want := range map[string]string{"a.pdf": "a.pdf", "a\r\nBcc: x.pdf": "aBcc: x.pdf", "\x00\n": "attachment", "": "attachment", "ü\u2028b": "üb"} {
		if got := plainName(in); got != want {
			t.Errorf("plainName(%q) = %q; want %q", in, got, want)
		}
	}
	if n := plainName(strings.Repeat("é", 300)); len(n) > 200 || !utf8.ValidString(n) {
		t.Errorf("a long name: %d bytes", len(n))
	}
	for in, want := range map[string]string{"image/png": "image/png", "text/plain; charset=x": "application/octet-stream", "a/b\r\nX: y": "application/octet-stream", "": "application/octet-stream"} {
		if got := plainType(in); got != want {
			t.Errorf("plainType(%q) = %q; want %q", in, got, want)
		}
	}
	for id, ok := range map[string]bool{"a.b@c": true, "a b@c": false, "a>\r\nBcc: x": false, "<a@b>": false, "": false} {
		if messageID.MatchString(id) != ok {
			t.Errorf("a message id %q: %v", id, !ok)
		}
	}
}

// TestAMailboxsConnectionsHoldLittle: what the kernel keeps of a connection is
// the process's memory. Against a server that takes nothing, a file going up
// stops after about what the two ends may hold, and not after some megabytes.
func TestAMailboxsConnectionsHoldLittle(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	taken := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			_ = c.(*net.TCPConn).SetReadBuffer(64 << 10)
			taken <- c // and nothing is read
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	var given atomic.Int64
	ended := make(chan error, 1)
	go func() {
		_, err := Product{}.Mailbox("http://"+l.Addr().String(), "acc", "ana@example.net", "app_secret").Upload(ctx, readFunc(func(p []byte) (int, error) {
			given.Add(int64(len(p)))
			return len(p), nil
		}), provider.MaxUpload)
		ended <- err
	}()
	defer (<-taken).Close()
	for was := int64(-1); was != given.Load(); time.Sleep(300 * time.Millisecond) {
		was = given.Load()
	}
	if n := given.Load(); n == 0 || n > 2<<20 {
		t.Errorf("%d KiB were taken of a file that went nowhere", n>>10)
	}
	cancel()
	if err := <-ended; err == nil {
		t.Error("it went up")
	}
}

type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }
