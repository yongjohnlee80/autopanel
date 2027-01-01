package stalwart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

const own = "ana@example.net"

// writable is a mailbox a test writes to: a stand-in for the server that keeps
// messages and changes them as a /set says, so a test reads what became of
// them. What a real server does is TestAStalwartMailboxIsWritten's.
type writable struct {
	provider.Mailbox
	folders  map[string]string         // id by role
	messages map[string]map[string]any // by id, as Email/get gives them
	people   []any                     // the identities
	asked    []string                  // the methods, in order; "upload" for one
	sent     []string                  // the messages that went out
	became   map[string]any            // how the last went for each it is for; nil: nothing known
	put      map[string]string         // what was uploaded, by blob
	// instead, when it is not nil and gives a method's whole answer, is used
	// in place of the stand-in's own. An "error" key makes it a method's error.
	instead func(method string, args map[string]any) map[string]any
	status  int // answered to everything, when it is not 0
	made    int
}

func newWritable(t *testing.T) *writable {
	t.Helper()
	w := &writable{folders: map[string]string{"inbox": "in", "drafts": "dr", "sent": "se", "trash": "tr"}, messages: map[string]map[string]any{}, put: map[string]string{},
		people: []any{map[string]any{"id": "other", "email": "team@example.net"}, map[string]any{"id": "mine", "email": "Ana@example.net"}}}
	ts := httptest.NewServer(w)
	t.Cleanup(ts.Close)
	w.Mailbox = Product{}.Mailbox(ts.URL, "acc", own, "app_secret")
	return w
}

// add puts a message in, with more beside its id and folder.
func (s *writable) add(id, folder string, more map[string]any) {
	e := map[string]any{"id": id, "mailboxIds": map[string]any{folder: true}, "keywords": map[string]any{}}
	maps.Copy(e, more)
	s.messages[id] = e
}

// addDraft puts one of ana's drafts in, to ben, with more.
func (s *writable) addDraft(id string, more map[string]any) {
	e := map[string]any{"keywords": map[string]any{"$draft": true}, "size": 100, "from": addressed(own), "to": addressed("ben@example.org")}
	maps.Copy(e, more)
	s.add(id, "dr", e)
}

func addressed(to ...string) []any {
	var out []any
	for _, a := range to {
		out = append(out, map[string]any{"email": a})
	}
	return out
}

func (s *writable) in(id string) []string {
	return slices.Sorted(maps.Keys(s.messages[id]["mailboxIds"].(map[string]any)))
}

func (s *writable) has(id, keyword string) bool {
	return s.messages[id]["keywords"].(map[string]any)[keyword] == true
}

func (s *writable) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if u, p, _ := r.BasicAuth(); u != own || p != "app_secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	if r.URL.Path == "/jmap/upload/acc/" {
		b, _ := io.ReadAll(r.Body)
		s.asked = append(s.asked, "upload")
		id := fmt.Sprintf("blob%d", len(s.put))
		s.put[id] = string(b)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"blobId": id})
		return
	}
	if blob, ok := strings.CutPrefix(r.URL.Path, "/jmap/download/acc/"); ok {
		_, _ = io.WriteString(w, s.put[strings.TrimSuffix(blob, "/file")])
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
	s.asked = append(s.asked, method)
	var got map[string]any
	if s.instead != nil {
		got = s.instead(method, args)
	}
	responses := []any{[]any{method, got, "c"}}
	switch {
	case got["error"] != nil:
		responses = []any{[]any{"error", got["error"], "c"}}
	case got == nil:
		responses = s.answer(method, args)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": responses})
}

func (s *writable) answer(method string, args map[string]any) []any {
	switch method {
	case "Mailbox/get":
		var list []any
		for role, id := range s.folders {
			list = append(list, map[string]any{"id": id, "role": role, "name": role})
		}
		return []any{[]any{method, map[string]any{"list": list}, "c"}}
	case "Identity/get":
		return []any{[]any{method, map[string]any{"list": s.people}, "c"}}
	case "Email/get":
		list := []any{}
		for _, id := range args["ids"].([]any) {
			if e, ok := s.messages[id.(string)]; ok {
				list = append(list, e)
			}
		}
		return []any{[]any{method, map[string]any{"list": list}, "c"}}
	case "EmailSubmission/set":
		sub := args["create"].(map[string]any)["s"].(map[string]any)
		s.sent = append(s.sent, fmt.Sprintf("%v as %v", sub["emailId"], sub["identityId"]))
		after := args["onSuccessUpdateEmail"].(map[string]any)["#s"]
		return []any{[]any{method, map[string]any{"created": map[string]any{"s": map[string]any{"id": "x"}}}, "c"},
			[]any{"Email/set", s.set(map[string]any{"update": map[string]any{sub["emailId"].(string): after}}), "c"}}
	case "EmailSubmission/get":
		return []any{[]any{method, map[string]any{"list": []any{map[string]any{"id": "x", "deliveryStatus": s.became}}}, "c"}}
	case "Email/set":
		return []any{[]any{method, s.set(args), "c"}}
	}
	return []any{[]any{"error", map[string]any{"type": "unknownMethod"}, "c"}}
}

// set does an Email/set: whole objects made, patches applied (RFC 8620, 5.3).
func (s *writable) set(args map[string]any) map[string]any {
	gone := map[string]any{"type": "notFound"}
	created, notUpdated, notDestroyed := map[string]any{}, map[string]any{}, map[string]any{}
	for k, v := range objects(args["create"]) {
		s.made++
		e := v.(map[string]any)
		id := fmt.Sprintf("new%d", s.made)
		e["id"] = id
		s.messages[id], created[k] = e, map[string]any{"id": id}
	}
	for id, v := range objects(args["update"]) {
		e, ok := s.messages[id]
		if !ok {
			notUpdated[id] = gone
			continue
		}
		for k, to := range v.(map[string]any) {
			if in, key, deep := strings.Cut(k, "/"); !deep {
				e[k] = to
			} else if to == nil {
				delete(e[in].(map[string]any), key)
			} else {
				e[in].(map[string]any)[key] = to
			}
		}
	}
	if ids, ok := args["destroy"].([]any); ok {
		for _, id := range ids {
			if _, ok := s.messages[id.(string)]; !ok {
				notDestroyed[id.(string)] = gone
			}
			delete(s.messages, id.(string))
		}
	}
	return map[string]any{"created": created, "notUpdated": notUpdated, "notDestroyed": notDestroyed}
}

func objects(v any) map[string]any { m, _ := v.(map[string]any); return m }

// refusing answers method with what refused says, and all else as ever.
func refusing(method string, answer map[string]any) func(string, map[string]any) map[string]any {
	return func(m string, _ map[string]any) map[string]any {
		if m == method {
			return answer
		}
		return nil
	}
}

// as compares through JSON, as the server sees it.
func as(t *testing.T, what string, got, want any) {
	t.Helper()
	round := func(v any) (out any) {
		b, err := json.Marshal(v)
		if err == nil {
			err = json.Unmarshal(b, &out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if g, w := round(got), round(want); !reflect.DeepEqual(g, w) {
		t.Errorf("%s: %v; want %v", what, g, w)
	}
}

// TestADraftIsTheMailboxsOwn: what a draft is made of. It is from the mailbox's
// own address, whoever it goes to, kept with the drafts and marked as one.
func TestADraftIsTheMailboxsOwn(t *testing.T) {
	m := newWritable(t)
	id, err := m.SaveDraft(context.Background(), provider.Draft{To: []provider.Person{{Name: "Ben, \"B\"", Address: "ben@example.org"}},
		Bcc: []provider.Person{{Address: "eve@example.org"}}, Subject: "Grüße", Text: "Hello.\n"})
	if err != nil || m.messages[id] == nil {
		t.Fatalf("the draft: %q, %v", id, err)
	}
	as(t, "the draft", m.messages[id], map[string]any{"id": id, "mailboxIds": map[string]bool{"dr": true}, "keywords": map[string]bool{"$draft": true, "$seen": true},
		"from": addressed(own), "to": []any{map[string]any{"name": "Ben, \"B\"", "email": "ben@example.org"}}, "cc": []any{}, "bcc": addressed("eve@example.org"),
		"subject": "Grüße", "bodyValues": map[string]any{"text": map[string]any{"value": "Hello.\n"}}, "textBody": []any{map[string]any{"partId": "text", "type": "text/plain"}}})
}

// TestADraftTakesTheOldOnesPlace: the new one is there before the old one goes,
// and it has the old one's file, which only the old one held.
func TestADraftTakesTheOldOnesPlace(t *testing.T) {
	ctx := context.Background()
	m := newWritable(t)
	m.addDraft("old", map[string]any{"attachments": []any{
		map[string]any{"blobId": "held", "name": "a\r\nb.pdf", "type": "application/pdf"},
		map[string]any{"blobId": "held2", "name": nil, "type": "text/plain; charset=x"}}})
	m.add("letter", "in", nil)
	d := provider.Draft{Replaces: "old", Files: []provider.DraftFile{{Message: "old", N: 0}, {Message: "old", N: 1}, {Upload: "fresh", Name: "c.png", Type: "image/png"}}}
	id, err := m.SaveDraft(ctx, d)
	if err != nil || m.messages["old"] != nil || m.messages[id] == nil {
		t.Fatalf("saved as %q, %v; the drafts are %v", id, err, slices.Collect(maps.Keys(m.messages)))
	}
	as(t, "its files", m.messages[id]["attachments"], []any{
		map[string]any{"blobId": "held", "name": "ab.pdf", "type": "application/pdf", "disposition": "attachment"},
		map[string]any{"blobId": "held2", "name": "attachment", "type": "application/octet-stream", "disposition": "attachment"},
		map[string]any{"blobId": "fresh", "name": "c.png", "type": "image/png", "disposition": "attachment"}})
	if n := len(slices.DeleteFunc(slices.Clone(m.asked), func(a string) bool { return a != "Email/get" })); n != 2 {
		t.Errorf("%d messages read for a draft and its two files; want each read once: %v", n, m.asked)
	}

	// The new one is refused: the old one stays. The old one can't be
	// removed: the new one is saved all the same.
	m.addDraft("old", nil)
	m.instead = refusing("Email/set", map[string]any{"notCreated": map[string]any{"d": map[string]any{"type": "tooLarge"}}})
	if _, err := m.SaveDraft(ctx, provider.Draft{Replaces: "old"}); err == nil || m.messages["old"] == nil {
		t.Errorf("a draft that was refused: %v, and the old one is %v", err, m.messages["old"])
	}
	m.instead = func(method string, args map[string]any) map[string]any {
		if args["destroy"] != nil {
			return map[string]any{"error": map[string]any{"type": "serverFail"}}
		}
		return nil
	}
	if id, err := m.SaveDraft(ctx, provider.Draft{Replaces: "old"}); err != nil || m.messages[id] == nil {
		t.Errorf("the old draft can't be removed: %q, %v; want the new one saved", id, err)
	}
	m.instead = nil

	// Only a draft is replaced, and only one that is there.
	n := len(m.messages)
	for id, want := range map[string]error{"letter": provider.ErrNotADraft, "nosuch": provider.ErrNoMessage, "../x": provider.ErrNoMessage} {
		if _, err := m.SaveDraft(ctx, provider.Draft{Replaces: id}); !errors.Is(err, want) {
			t.Errorf("in the place of %q: %v; want %v", id, err, want)
		}
	}
	if len(m.messages) != n || m.messages["letter"] == nil {
		t.Errorf("%d messages; want the %d there were", len(m.messages), n)
	}
}

// TestAFileThatIsNotKept: a draft whose file is gone is not saved without it.
func TestAFileThatIsNotKept(t *testing.T) {
	m := newWritable(t)
	m.add("letter", "in", map[string]any{"attachments": []any{map[string]any{"blobId": nil, "type": "text/plain"}}})
	for what, c := range map[string]struct {
		file provider.DraftFile
		want error
	}{
		"no upload":               {provider.DraftFile{}, provider.ErrGone},
		"an upload that is no id": {provider.DraftFile{Upload: "a/../b"}, provider.ErrGone},
		"a file past the last":    {provider.DraftFile{Message: "letter", N: 1}, provider.ErrGone},
		"a file before the first": {provider.DraftFile{Message: "letter", N: -1}, provider.ErrGone},
		"a part with no content":  {provider.DraftFile{Message: "letter", N: 0}, provider.ErrGone},
		"a message that is gone":  {provider.DraftFile{Message: "nosuch"}, provider.ErrNoMessage},
	} {
		if _, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{c.file}}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v; want %v", what, err, c.want)
		}
	}
	m.instead = refusing("Email/set", map[string]any{"notCreated": map[string]any{"d": map[string]any{"type": "blobNotFound"}}})
	if _, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{{Upload: "expired"}}}); !errors.Is(err, provider.ErrGone) {
		t.Errorf("an upload the server no longer keeps: %v; want ErrGone", err)
	}
	if len(m.messages) != 1 {
		t.Errorf("a draft was saved without its file: %v", m.messages)
	}
}

// TestAReplyNamesWhatItAnswers: the ids a mail app threads by, of the message
// answered and those before it, with nothing in them a stranger could write a
// header with.
func TestAReplyNamesWhatItAnswers(t *testing.T) {
	var many []string
	for i := range 30 {
		many = append(many, fmt.Sprintf("m%d@x", i))
	}
	for what, c := range map[string]struct {
		of        map[string]any
		inReplyTo any
		refs      any
	}{
		"the first of a thread": {map[string]any{"messageId": []string{"a@x"}}, []string{"a@x"}, []string{"a@x"}},
		"one in a thread":       {map[string]any{"messageId": []string{"c@x"}, "references": []string{"a@x", "b@x"}, "inReplyTo": []string{"b@x"}}, []string{"c@x"}, []string{"a@x", "b@x", "c@x"}},
		"one with no references": {map[string]any{"messageId": []string{"c@x"}, "inReplyTo": []string{"b@x"}}, []string{"c@x"},
			[]string{"b@x", "c@x"}},
		"a long thread":            {map[string]any{"messageId": []string{"z@x"}, "references": many}, []string{"z@x"}, append(append([]string{"m0@x"}, many[12:]...), "z@x")},
		"a reference that is none": {map[string]any{"messageId": []string{"c@x"}, "references": []string{"a@x>\r\nBcc: eve@x", "b@x"}}, []string{"c@x"}, []string{"b@x", "c@x"}},
		"an id that is none":       {map[string]any{"messageId": []string{"c@x>\r\nBcc: eve@x"}, "references": []string{"a@x"}}, nil, nil},
		"no id":                    {map[string]any{"messageId": nil}, nil, nil},
		"two ids":                  {map[string]any{"messageId": []string{"a@x", "b@x"}}, nil, nil},
	} {
		m := newWritable(t)
		m.add("letter", "in", c.of)
		id, err := m.SaveDraft(context.Background(), provider.Draft{Answers: "letter"})
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		as(t, what+", in reply to", m.messages[id]["inReplyTo"], c.inReplyTo)
		as(t, what+", references", m.messages[id]["references"], c.refs)
		if refs, _ := m.messages[id]["references"].([]any); len(refs) > maxReferences {
			t.Errorf("%s: %d references", what, len(refs))
		}
	}
}

// TestAnAnswerOutlivesWhatItAnswers: a reply to a message that was deleted
// meanwhile is kept and is in its thread as long as its draft knew it; a server
// that fails is not taken for that.
func TestAnAnswerOutlivesWhatItAnswers(t *testing.T) {
	ctx, m := context.Background(), newWritable(t)
	m.add("letter", "in", map[string]any{"messageId": []string{"b@x"}, "references": []string{"a@x"}})
	save := func(d provider.Draft) string {
		t.Helper()
		id, err := m.SaveDraft(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	threaded := func(what, id string) {
		t.Helper()
		as(t, what+", in reply to", m.messages[id]["inReplyTo"], []string{"b@x"})
		as(t, what+", references", m.messages[id]["references"], []string{"a@x", "b@x"})
	}
	first := save(provider.Draft{Answers: "letter", Text: "one"})
	threaded("the answer", first)
	again := save(provider.Draft{Replaces: first, Text: "gone on with, and the page no longer knows what it answers"})
	threaded("gone on with", again)
	delete(m.messages, "letter")
	threaded("with the letter gone", save(provider.Draft{Replaces: again, Answers: "letter", Text: "two"}))
	id := save(provider.Draft{Answers: "letter", Text: "begun before it went"})
	as(t, "with no draft before, in reply to", m.messages[id]["inReplyTo"], nil)

	m.addDraft("strange", map[string]any{"inReplyTo": []string{"c@x>\r\nBcc: eve@x"}, "references": []string{"c@x"}})
	as(t, "a strange draft's, in reply to", m.messages[save(provider.Draft{Replaces: "strange"})]["inReplyTo"], nil)

	n := len(m.messages)
	m.instead = func(method string, args map[string]any) map[string]any {
		if method == "Email/get" {
			return map[string]any{"error": map[string]any{"type": "serverFail"}}
		}
		return nil
	}
	if _, err := m.SaveDraft(ctx, provider.Draft{Answers: "letter"}); err == nil || len(m.messages) != n {
		t.Errorf("the server failed: %v, and %d drafts more", err, len(m.messages)-n)
	}
}

// TestAMessageGoesAlongWhole: one that is passed on as a file is the message
// as it came, under the name it is given.
func TestAMessageGoesAlongWhole(t *testing.T) {
	m := newWritable(t)
	m.put["raw1"] = "Subject: Hello\r\n\r\nBcc: is only text here\r\n"
	m.add("letter", "in", map[string]any{"blobId": "raw1", "size": len(m.put["raw1"])})
	m.add("odd", "in", map[string]any{"blobId": "../x"})
	file := provider.DraftFile{Message: "letter", Whole: true, Name: "Hello.eml", Type: "application/octet-stream"}
	id, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{file}})
	if err != nil {
		t.Fatal(err)
	}
	as(t, "the file", m.messages[id]["attachments"], []any{map[string]any{"blobId": "raw1", "name": "Hello.eml", "type": "application/octet-stream", "disposition": "attachment"}})
	file.Message = "odd"
	if _, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{file}}); !errors.Is(err, provider.ErrGone) {
		t.Errorf("one with no content: %v; want ErrGone", err)
	}
}

// TestAMessagePassedOnNamesNoBlindCopy: what its owner sent is kept with them.
// Nothing else in it changes, and one whose headers have no end is not read.
func TestAMessagePassedOnNamesNoBlindCopy(t *testing.T) {
	long := "To: " + strings.Repeat("a@x.org, ", 9000) + "b@x.org\r\n"
	for what, c := range map[string][2]string{
		"one line":           {"To: a@x.org\r\nBcc: hid@x.org\r\nSubject: s\r\n\r\nbody\r\nBcc: text\r\n", "To: a@x.org\r\nSubject: s\r\n\r\nbody\r\nBcc: text\r\n"},
		"folded lines":       {"Bcc: hid@x.org,\r\n hid2@x.org,\r\n\thid3@x.org\r\nTo: a@x.org\r\n\r\nb", "To: a@x.org\r\n\r\nb"},
		"written otherwise":  {"bCC : hid@x.org\nRESENT-BCC: hid@x.org\nX-Bcc-Note: kept\n\nb", "X-Bcc-Note: kept\n\nb"},
		"twice, and no body": {"Bcc: hid@x.org\r\nTo: a@x.org\r\nBcc: hid@x.org", "To: a@x.org\r\n"},
		"a line of blanks":   {"Bcc: hid@x.org,\r\n \r\n hid2@x.org\r\nTo: a@x.org\r\n\r\nb", "To: a@x.org\r\n\r\nb"},
		"long lines":         {long + "Bcc: " + strings.Repeat("hid@x.org, ", 9000) + "hid@x.org\r\nSubject: s\r\n\r\nb", long + "Subject: s\r\n\r\nb"},
	} {
		m := newWritable(t)
		m.put["raw1"] = c[0]
		m.add("letter", "se", map[string]any{"blobId": "raw1", "size": len(c[0])})
		id, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{{Message: "letter", Whole: true, Name: "m.eml", Type: "application/octet-stream"}}})
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		blob := m.messages[id]["attachments"].([]any)[0].(map[string]any)["blobId"].(string)
		if blob == "raw1" || m.put[blob] != c[1] {
			t.Errorf("%s: %s is %.200q; want %.200q", what, blob, m.put[blob], c[1])
		}
	}
	m := newWritable(t)
	m.put["raw1"] = "X: " + strings.Repeat("a", maxHead)
	m.add("letter", "se", map[string]any{"blobId": "raw1", "size": len(m.put["raw1"])})
	if _, err := m.SaveDraft(context.Background(), provider.Draft{Files: []provider.DraftFile{{Message: "letter", Whole: true, Name: "m.eml"}}}); !errors.Is(err, provider.ErrTooLarge) || len(m.messages) != 1 {
		t.Errorf("headers without an end: %v; want ErrTooLarge and no draft", err)
	}
}

// TestNoNameTurnsWhatIsBesideIt: a mark that turns the direction of what
// follows is in no name and no address that is shown.
func TestNoNameTurnsWhatIsBesideIt(t *testing.T) {
	m := newWritable(t)
	turned := []any{map[string]any{"name": "\u202Emoc.knab@evil.io", "email": "\u2066oi.live@bank.example"}}
	m.add("letter", "in", map[string]any{"from": turned, "attachments": []any{map[string]any{"blobId": "b1", "type": "text/plain", "name": "in\u202Efdp.exe"}}})
	got, err := m.Message(context.Background(), "letter")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.From) != 1 || got.From[0] != (provider.Person{Name: "moc.knab@evil.io", Address: "oi.live@bank.example"}) || len(got.Files) != 1 || got.Files[0].Name != "infdp.exe" {
		t.Errorf("from %+v, files %+v", got.From, got.Files)
	}
	if s := provider.Undirected("a\u202A\u202B\u202C\u202D\u202E\u2066\u2067\u2068\u2069 \u05D0\u200Fb"); s != "a \u05D0\u200Fb" {
		t.Errorf("what is left is %+q", s)
	}
}

// TestADraftThatIsNotSavedIsSaid: no id is given for one that is not there.
func TestADraftThatIsNotSavedIsSaid(t *testing.T) {
	ctx := context.Background()
	m := newWritable(t)
	delete(m.folders, "drafts")
	if id, err := m.SaveDraft(ctx, provider.Draft{}); err == nil || id != "" || slices.Contains(m.asked, "Email/set") {
		t.Errorf("with no folder for drafts: %q, %v, asked %v", id, err, m.asked)
	}
	m.folders["drafts"] = "dr"
	for what, answer := range map[string]map[string]any{
		"refused":       {"notCreated": map[string]any{"d": map[string]any{"type": "invalidProperties", "description": "no such address"}}},
		"no id":         {"created": map[string]any{}},
		"a failed call": {"error": map[string]any{"type": "serverFail"}},
	} {
		m.instead = refusing("Email/set", answer)
		id, err := m.SaveDraft(ctx, provider.Draft{})
		if err == nil || id != "" {
			t.Errorf("%s: %q, %v", what, id, err)
		}
		var why *provider.Refusal
		if what == "refused" && (!errors.As(err, &why) || !strings.Contains(why.Why, "no such address")) {
			t.Errorf("refused: %v; want the server's reason", err)
		}
	}
	m.instead = refusing("Mailbox/get", map[string]any{"error": map[string]any{"type": "serverFail"}})
	if _, err := m.SaveDraft(ctx, provider.Draft{}); err == nil {
		t.Error("the folders can't be read, and the draft is said to be saved")
	}
}

// TestASentDraftIsFiled: it goes out once, as the mailbox's own identity, and
// is then a read message among the sent ones; with no such folder it stays
// where it was, and is no draft either way.
func TestASentDraftIsFiled(t *testing.T) {
	for _, folder := range []string{"se", ""} {
		m := newWritable(t)
		if folder == "" {
			delete(m.folders, "sent")
		}
		m.addDraft("d", map[string]any{"from": addressed("ANA@example.net")})
		o, err := m.Send(context.Background(), "d")
		if err != nil || !o.Sent || !o.Filed || o.Draft || len(o.Missed) != 0 || !slices.Equal(m.sent, []string{"d as mine"}) {
			t.Fatalf("sending: %+v, %v, went out: %q", o, err, m.sent)
		}
		want := folder
		if want == "" {
			want = "dr"
		}
		if in := m.in("d"); !slices.Equal(in, []string{want}) || m.has("d", "$draft") || !m.has("d", "$seen") {
			t.Errorf("after it is sent it is in %v: %v; want it in %s, read, and no draft", in, m.messages["d"], want)
		}
		if _, err := m.Send(context.Background(), "d"); !errors.Is(err, provider.ErrNotADraft) || len(m.sent) != 1 {
			t.Errorf("sent again: %v, went out: %q", err, m.sent)
		}
	}
}

// TestWhatIsNotSent: a draft that says it is from someone else, to nobody, to
// too many or too large does not go out, whoever wrote it, and stays a draft.
func TestWhatIsNotSent(t *testing.T) {
	many := make([]string, provider.MaxRecipients/2)
	for i := range many {
		many[i] = fmt.Sprintf("p%d@example.org", i)
	}
	most := map[string]any{"to": addressed(many...), "cc": nil, "bcc": addressed(many...)}
	for what, c := range map[string]struct {
		more map[string]any
		want error
	}{
		"from someone else":      {map[string]any{"from": addressed("boss@example.org")}, provider.ErrNotOwnDraft},
		"from two":               {map[string]any{"from": addressed(own, "boss@example.org")}, provider.ErrNotOwnDraft},
		"from nobody":            {map[string]any{"from": nil}, provider.ErrNotOwnDraft},
		"with another sender":    {map[string]any{"sender": addressed("boss@example.org")}, provider.ErrNotOwnDraft},
		"with answers elsewhere": {map[string]any{"replyTo": addressed("boss@example.org")}, provider.ErrNotOwnDraft},
		"to nobody":              {map[string]any{"to": nil}, provider.ErrNoRecipient},
		"to as many as may be":   {most, nil},
		"to one more":            {map[string]any{"to": most["to"], "cc": addressed("one@example.org"), "bcc": most["bcc"]}, provider.ErrTooMany},
		"as large as may be":     {map[string]any{"size": provider.MaxSend}, nil},
		"larger":                 {map[string]any{"size": provider.MaxSend + 1}, provider.ErrTooBig},
		"that is no draft":       {map[string]any{"keywords": map[string]any{"$seen": true}}, provider.ErrNotADraft},
	} {
		m := newWritable(t)
		m.addDraft("d", c.more)
		was := fmt.Sprint(m.messages["d"])
		_, err := m.Send(context.Background(), "d")
		if !errors.Is(err, c.want) || (len(m.sent) == 0) != (c.want != nil) {
			t.Errorf("a draft %s: %v, went out: %q; want %v", what, err, m.sent, c.want)
		}
		if c.want != nil && fmt.Sprint(m.messages["d"]) != was {
			t.Errorf("a draft %s was changed: %v", what, m.messages["d"])
		}
	}
}

// TestASendingThatFailsIsNotSaidToBeOne: a step that fails before the message
// went out is an error, and the draft is left as it was, to be sent again.
func TestASendingThatFailsIsNotSaidToBeOne(t *testing.T) {
	fail := map[string]any{"error": map[string]any{"type": "serverFail", "description": "try later"}}
	for what, c := range map[string]struct {
		method string
		answer map[string]any
		want   error
	}{
		"the draft can't be read":      {"Email/get", fail, nil},
		"the draft is gone":            {"Email/get", map[string]any{"list": []any{}}, provider.ErrNoMessage},
		"the identities can't be read": {"Identity/get", fail, nil},
		"no identity of its own":       {"Identity/get", map[string]any{"list": []any{map[string]any{"id": "other", "email": "team@example.net"}}}, nil},
		"the folders can't be read":    {"Mailbox/get", fail, nil},
		"the submission fails":         {"EmailSubmission/set", fail, nil},
		"the submission is refused":    {"EmailSubmission/set", map[string]any{"notCreated": map[string]any{"s": map[string]any{"type": "forbiddenFrom"}}}, nil},
		"the draft went meanwhile":     {"EmailSubmission/set", map[string]any{"notCreated": map[string]any{"s": map[string]any{"type": "notFound"}}}, provider.ErrNoMessage},
	} {
		m := newWritable(t)
		m.addDraft("d", nil)
		m.instead = refusing(c.method, c.answer)
		o, err := m.Send(context.Background(), "d")
		if err == nil || o.Sent || o.Filed || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %+v, %v; want an error (%v)", what, o, err, c.want)
		}
		if len(m.sent) != 0 || !m.has("d", "$draft") || slices.Contains(m.asked, "Email/set") {
			t.Errorf("%s: went out %q, the draft is %v", what, m.sent, m.messages["d"])
		}
	}
}

// TestWhoAMessageMissedIsSaid: the server makes a submission also of a message
// it takes for nobody. That one is no sent message: it is a draft again. Of
// one that went to some, those it did not go to are named.
func TestWhoAMessageMissedIsSaid(t *testing.T) {
	yes, queued := map[string]any{"delivered": "unknown", "smtpReply": "250 2.1.5 OK"}, map[string]any{"delivered": "queued", "smtpReply": "250 2.1.5 Queued"}
	none, full := map[string]any{"delivered": "no", "smtpReply": "550 5.1.1 Mailbox does not exist."}, map[string]any{"delivered": "no", "smtpReply": "452 4.4.5 Rate limit exceeded, try again later."}
	for what, c := range map[string]struct {
		status map[string]any
		want   provider.Outcome
	}{
		"all":             {map[string]any{"a@x.org": yes, "b@x.org": queued}, provider.Outcome{Sent: true, Filed: true}},
		"one of two":      {map[string]any{"a@x.org": none, "b@x.org": yes}, provider.Outcome{Sent: true, Filed: true, Missed: []provider.Missed{{Address: "a@x.org"}}}},
		"none of two":     {map[string]any{"b@x.org": none, "a@x.org": full}, provider.Outcome{Draft: true, Missed: []provider.Missed{{Address: "a@x.org", Later: true}, {Address: "b@x.org"}}}},
		"nothing is said": {nil, provider.Outcome{Sent: true, Filed: true}},
	} {
		m := newWritable(t)
		m.addDraft("d", nil)
		m.became = c.status
		o, err := m.Send(context.Background(), "d")
		if err != nil || !reflect.DeepEqual(o, c.want) {
			t.Errorf("it went to %s: %+v, %v; want %+v", what, o, err, c.want)
		}
		if in := m.in("d"); m.has("d", "$draft") == c.want.Sent || slices.Equal(in, []string{"dr"}) == c.want.Sent {
			t.Errorf("it went to %s, and is in %v: %v", what, in, m.messages["d"])
		}
		if !c.want.Sent { // and can be sent again
			m.became = map[string]any{"a@x.org": yes}
			if o, err := m.Send(context.Background(), "d"); err != nil || !o.Sent || !o.Filed {
				t.Errorf("sent again: %+v, %v", o, err)
			}
		}
	}

	m := newWritable(t) // it went to nobody, and can't be made a draft again
	m.addDraft("d", nil)
	m.became = map[string]any{"a@x.org": none}
	m.instead = refusing("Email/set", map[string]any{"error": map[string]any{"type": "serverFail"}})
	if o, err := m.Send(context.Background(), "d"); err != nil || o.Sent || o.Draft || len(o.Missed) != 1 {
		t.Errorf("not put back: %+v, %v", o, err)
	}
	m = newWritable(t) // how it went can't be read: it may have gone out
	m.addDraft("d", nil)
	m.instead = refusing("EmailSubmission/get", map[string]any{"error": map[string]any{"type": "forbidden"}})
	if o, err := m.Send(context.Background(), "d"); err != nil || !o.Sent || !o.Filed {
		t.Errorf("not known: %+v, %v", o, err)
	}
}

// TestMessagesAreMovedAndMarked: each is in the one folder asked for, and a
// mark that was not named stays as it is. One that is gone holds up no other.
func TestMessagesAreMovedAndMarked(t *testing.T) {
	ctx := context.Background()
	m := newWritable(t)
	m.add("a", "in", nil)
	m.add("b", "in", map[string]any{"mailboxIds": map[string]any{"in": true, "own": true}, "keywords": map[string]any{"$flagged": true}})
	if err := m.Move(ctx, []string{"a", "gone", "b"}, "own"); err != nil || !slices.Equal(m.in("a"), []string{"own"}) || !slices.Equal(m.in("b"), []string{"own"}) {
		t.Errorf("moved: %v, a in %v, b in %v", err, m.in("a"), m.in("b"))
	}
	yes, no := true, false
	if err := m.Mark(ctx, []string{"a", "b", "gone"}, &yes, nil); err != nil || !m.has("a", "$seen") || !m.has("b", "$seen") || m.has("a", "$flagged") || !m.has("b", "$flagged") {
		t.Errorf("marked read: %v, %v", err, m.messages)
	}
	if err := m.Mark(ctx, []string{"b"}, &no, &no); err != nil || m.has("b", "$seen") || m.has("b", "$flagged") || !m.has("a", "$seen") {
		t.Errorf("both marks taken off b: %v, %v", err, m.messages)
	}

	// What asks for nothing, or names no message or folder, is not sent on.
	n := len(m.asked)
	if err := errors.Join(m.Mark(ctx, []string{"a"}, nil, nil), m.Move(ctx, nil, "in"), m.Delete(ctx, nil)); err != nil {
		t.Errorf("nothing to do: %v", err)
	}
	for what, err := range map[string]error{"moving": m.Move(ctx, []string{"a", "../b"}, "in"), "moving to": m.Move(ctx, []string{"a"}, "../in"),
		"marking": m.Mark(ctx, []string{""}, &yes, nil), "deleting": m.Delete(ctx, []string{"a", "a b"})} {
		if !errors.Is(err, provider.ErrNoMessage) {
			t.Errorf("%s an id that is none: %v", what, err)
		}
	}
	if len(m.asked) != n {
		t.Errorf("sent on: %v", m.asked[n:])
	}

	// A refusal that is not of one that is gone is said, and so is a failure.
	m.instead = refusing("Email/set", map[string]any{"notUpdated": map[string]any{"gone": map[string]any{"type": "notFound"}, "a": map[string]any{"type": "invalidProperties", "description": "no such folder"}}})
	var why *provider.Refusal
	if err := m.Move(ctx, []string{"a", "gone"}, "nosuch"); !errors.As(err, &why) || !strings.Contains(why.Why, "no such folder") {
		t.Errorf("a move that was refused: %v; want the server's reason", err)
	}
	m.instead = refusing("Email/set", map[string]any{"error": map[string]any{"type": "serverFail"}})
	if err := m.Mark(ctx, []string{"a"}, &yes, nil); err == nil {
		t.Error("a mark that failed is not said")
	}
}

// TestDeletingIsInTwoSteps: into the trash first, and for good from there. A
// message that is in the trash and elsewhere is not yet thrown away.
func TestDeletingIsInTwoSteps(t *testing.T) {
	ctx := context.Background()
	m := newWritable(t)
	m.add("a", "in", nil)
	m.add("thrown", "tr", nil)
	m.add("both", "tr", map[string]any{"mailboxIds": map[string]any{"tr": true, "own": true}})
	m.add("kept", "tr", nil)
	if err := m.Delete(ctx, []string{"a", "thrown", "both", "gone"}); err != nil {
		t.Fatal(err)
	}
	if m.messages["a"] == nil || m.messages["both"] == nil || m.messages["thrown"] != nil || m.messages["kept"] == nil ||
		!slices.Equal(m.in("a"), []string{"tr"}) || !slices.Equal(m.in("both"), []string{"tr"}) {
		t.Errorf("deleted once: %v", m.messages)
	}
	if err := m.Delete(ctx, []string{"a", "both"}); err != nil || len(m.messages) != 1 {
		t.Errorf("deleted from the trash: %v, %v", err, m.messages)
	}
	n := len(m.asked)
	if err := m.Delete(ctx, []string{"a"}); err != nil || slices.Contains(m.asked[n:], "Email/set") {
		t.Errorf("one that is gone already: %v, asked %v", err, m.asked[n:])
	}

	// Without a trash, or when the folders or messages can't be read, nothing
	// is removed.
	fail := map[string]any{"error": map[string]any{"type": "serverFail"}}
	for _, method := range []string{"Mailbox/get", "Email/get", "Email/set"} {
		m.instead = refusing(method, fail)
		if err := m.Delete(ctx, []string{"kept"}); err == nil || m.messages["kept"] == nil {
			t.Errorf("%s fails: %v, and the message is %v", method, err, m.messages["kept"])
		}
	}
	m.instead = nil
	delete(m.folders, "trash")
	if err := m.Delete(ctx, []string{"kept"}); err == nil || m.messages["kept"] == nil {
		t.Errorf("with no trash: %v, and the message is %v", err, m.messages["kept"])
	}
}

// TestAFileIsUploaded: its bytes, and no more of them than was said; what is
// larger than may be attached is not sent at all.
func TestAFileIsUploaded(t *testing.T) {
	ctx := context.Background()
	m := newWritable(t)
	for _, c := range []struct {
		body, kept string
		size       int64
	}{{"a file\x00\xff", "a file\x00\xff", 8}, {"", "", 0}, {"more than was said", "more", 4}} {
		id, err := m.Upload(ctx, strings.NewReader(c.body), c.size)
		if err != nil || m.put[id] != c.kept {
			t.Errorf("%q, of %d bytes: %q, %v, kept %q", c.body, c.size, id, err, m.put[id])
		}
	}
	n := len(m.asked)
	for _, size := range []int64{-1, provider.MaxUpload + 1} {
		if _, err := m.Upload(ctx, strings.NewReader("x"), size); !errors.Is(err, provider.ErrTooBig) || len(m.asked) != n {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
	for status, want := range map[int]error{http.StatusUnauthorized: provider.ErrUnauthorized, http.StatusForbidden: provider.ErrUnauthorized, http.StatusInternalServerError: nil,
		http.StatusOK: nil} { // 200, with nothing in it
		m.status = status
		if id, err := m.Upload(ctx, strings.NewReader("x"), 1); err == nil || id != "" || want != nil && !errors.Is(err, want) {
			t.Errorf("answered %d: %q, %v; want an error (%v)", status, id, err, want)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Upload(ctx, strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled upload: %v", err)
	}
	// Last, and to a server of its own: that one may still be reading.
	if _, err := newWritable(t).Upload(context.Background(), strings.NewReader("short"), 50); err == nil {
		t.Error("a file that ended early was taken")
	}
}

// TestWhatTheServerAnswersToAWrite: the ways a call can fail, as the caller
// tells them apart.
func TestWhatTheServerAnswersToAWrite(t *testing.T) {
	ctx := context.Background()
	yes := true
	m := newWritable(t)
	m.add("a", "in", nil)
	for status, want := range map[int]error{http.StatusUnauthorized: provider.ErrUnauthorized, http.StatusNotFound: provider.ErrNoMessage, http.StatusBadGateway: nil, http.StatusOK: nil} {
		m.status = status
		if err := m.Mark(ctx, []string{"a"}, &yes, nil); err == nil || want != nil && !errors.Is(err, want) {
			t.Errorf("answered %d: %v; want an error (%v)", status, err, want)
		}
	}
	m.status = 0
	m.instead = refusing("Email/set", map[string]any{"padding": strings.Repeat("x", mailboxAnswer)})
	if err := m.Mark(ctx, []string{"a"}, &yes, nil); !errors.Is(err, provider.ErrTooLarge) {
		t.Errorf("an answer past its bound: %v; want ErrTooLarge", err)
	}
	m.instead = refusing("Email/set", map[string]any{"error": map[string]any{"type": "stateMismatch", "description": "changed meanwhile"}})
	var why *provider.Refusal
	if err := m.Mark(ctx, []string{"a"}, &yes, nil); !errors.As(err, &why) || !strings.Contains(why.Why, "changed meanwhile") {
		t.Errorf("a method's error: %v; want the server's reason", err)
	}
	if m.has("a", "$seen") {
		t.Error("the message is marked, and every call failed")
	}
}

// TestAFullMailboxAndOneThatMayNotSendAreSaidAsSuch, and a message that goes
// while it is being deleted is deleted.
func TestAFullMailboxAndOneThatMayNotSendAreSaidAsSuch(t *testing.T) {
	for kind, want := range map[string]error{"overQuota": provider.ErrFull, "forbiddenFrom": provider.ErrMayNotSend, "forbiddenMailFrom": provider.ErrMayNotSend, "forbiddenToSend": provider.ErrMayNotSend, "blobNotFound": provider.ErrGone} {
		c := changed{NotCreated: map[string]*SetError{"d": {Type: kind}}}
		if err := c.refused("Email/set"); !errors.Is(err, want) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	m, _ := fakeMailbox(t, func(method string, args map[string]any) any {
		switch method {
		case "Mailbox/get":
			return map[string]any{"list": []any{map[string]any{"id": "t", "name": "Trash", "role": "trash"}}}
		case "Email/get":
			return map[string]any{"list": []any{map[string]any{"id": "a", "mailboxIds": map[string]bool{"in": true}}, map[string]any{"id": "b", "mailboxIds": map[string]bool{"t": true}}}}
		}
		gone := map[string]any{"type": "notFound"}
		return map[string]any{"notUpdated": map[string]any{"a": gone}, "notDestroyed": map[string]any{"b": gone}}
	})
	if err := m.Delete(context.Background(), []string{"a", "b"}); err != nil {
		t.Errorf("gone between the look and the change: %v", err)
	}
}
