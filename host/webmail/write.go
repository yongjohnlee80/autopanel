package webmail

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// WRITING — a draft is checked here before the mail server sees it: what a
// browser sends may be anything, and it ends in a message's headers. Who a
// message is from is never read from a request.

func (s *Server) writing(name string) operation {
	switch name {
	case "draft":
		return draft
	case "send":
		return s.send
	case "move":
		return move
	case "mark":
		return mark
	case "delete":
		return remove
	}
	return nil
}

// line reports whether v may stand in one line of a message's header.
func line(v string, most int) bool {
	return len(v) <= most && utf8.ValidString(v) && !strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

// person is one address with its name, each as it was asked: an address that
// reads as another, or as a name with one, is refused.
func person(p personView) (provider.Person, bool) {
	a, err := mail.ParseAddress(p.Address)
	if err != nil || a.Name != "" || a.Address != p.Address || provider.Undirected(p.Address) != p.Address || !line(p.Address, 254) || !line(p.Name, 200) {
		return provider.Person{}, false
	}
	return provider.Person(p), true
}

func everyone(lists ...[]personView) (out [][]provider.Person, err error) {
	total := 0
	for _, l := range lists {
		ps := make([]provider.Person, 0, len(l))
		for _, v := range l {
			v.Name = provider.Undirected(v.Name)
			p, ok := person(v)
			if !ok {
				return nil, errBadAddress
			}
			ps = append(ps, p)
		}
		out, total = append(out, ps), total+len(l)
	}
	if total > provider.MaxRecipients {
		return nil, provider.ErrTooMany
	}
	return out, nil
}

var errBadAddress = errors.New("webmail: an address does not read")

type draftAsk struct {
	Replaces string       `json:"replaces"`
	Answers  string       `json:"answers"`
	To       []personView `json:"to"`
	Cc       []personView `json:"cc"`
	Bcc      []personView `json:"bcc"`
	Subject  string       `json:"subject"`
	Text     string       `json:"text"`
	Files    []struct {
		Upload  string `json:"upload"`
		Message string `json:"message"`
		File    int    `json:"file"`
		Whole   bool   `json:"whole"`
		Name    string `json:"name"`
	} `json:"files"`
}

func draft(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	var q draftAsk
	if err := read(body, &q); err != nil {
		return nil, err
	}
	if !line(q.Subject, provider.MaxSubject) || len(q.Text) > provider.MaxDraftText || !utf8.ValidString(q.Text) || strings.ContainsRune(q.Text, 0) || len(q.Files) > provider.MaxDraftFiles {
		return nil, errBadAsk
	}
	people, err := everyone(q.To, q.Cc, q.Bcc)
	if err != nil {
		return nil, err
	}
	d := provider.Draft{Replaces: q.Replaces, Answers: q.Answers, To: people[0], Cc: people[1], Bcc: people[2], Subject: q.Subject, Text: q.Text}
	for _, f := range q.Files {
		if (f.Upload == "") == (f.Message == "") || f.File < 0 || f.Whole && (f.Message == "" || f.File != 0) || !line(f.Name, 255) {
			return nil, errBadAsk
		}
		name := provider.Undirected(f.Name)
		if name == "" {
			name = "attachment"
		}
		// A type is what its receiver's program would open it with: the page
		// does not say, and nothing here guesses.
		d.Files = append(d.Files, provider.DraftFile{Upload: f.Upload, Message: f.Message, N: f.File, Whole: f.Whole, Name: name, Type: "application/octet-stream"})
	}
	id, err := box.SaveDraft(ctx, d)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": id}, nil
}

func (s *Server) send(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	var q struct {
		ID string `json:"id"`
	}
	if err := read(body, &q); err != nil {
		return nil, err
	}
	// One at a time a mailbox: of two asks at once the second is told to ask
	// again, and then finds the draft sent.
	who := box.Address()
	if !s.beginSend(who) {
		return nil, errSending
	}
	defer s.endSend(who)
	if !s.maySend(who) {
		return nil, errSentMuch
	}
	// The browser that goes away does not end a message half way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTime)
	defer cancel()
	o, err := box.Send(ctx, q.ID)
	if !refusedToSend(err) {
		// What went out, and what may have: its answer was lost. One that went to
		// nobody counts too: it asked the server about everybody it was for.
		s.didSend(who)
	}
	if err != nil {
		return nil, err
	}
	out := sentView{Sent: o.Sent, Draft: o.Draft, Filed: o.Filed, Missed: make([]missedView, 0, len(o.Missed))}
	for _, m := range o.Missed {
		out.Missed = append(out.Missed, missedView(m))
	}
	return out, nil
}

// sentView is what became of a message: see provider.Outcome.
type sentView struct {
	Sent   bool         `json:"sent"`
	Draft  bool         `json:"draft"`
	Filed  bool         `json:"filed"`
	Missed []missedView `json:"missed"`
}

type missedView struct {
	Address string `json:"address"`
	Later   bool   `json:"later"`
}

// refusedToSend reports an error that says nothing was sent.
func refusedToSend(err error) bool {
	for _, e := range []error{provider.ErrNoMessage, provider.ErrNotADraft, provider.ErrNotOwnDraft, provider.ErrNoRecipient, provider.ErrTooMany, provider.ErrTooBig, provider.ErrFull, provider.ErrMayNotSend, provider.ErrUnauthorized} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// sendTime is how long the calls of one send may take.
const sendTime = 50 * time.Second

var errSentMuch = errors.New("webmail: the mailbox has sent as much as it may in an hour")

var errSending = errors.New("webmail: the mailbox is sending already")

func (s *Server) beginSend(who string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sends[who] {
		return false
	}
	s.sends[who] = true
	return true
}

func (s *Server) endSend(who string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sends, who)
}

// maySend and didSend count what a mailbox sent in the last hour. It is
// counted here, in memory: a restart forgets it, and the mail server's own
// limits stand behind it.
func (s *Server) maySend(who string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	since := s.now().Add(-time.Hour)
	for w, at := range s.sent { // the mailboxes that sent nothing since go too
		n := 0
		for n < len(at) && !at[n].After(since) {
			n++
		}
		if at = at[n:]; len(at) == 0 {
			delete(s.sent, w)
		} else {
			s.sent[w] = at
		}
	}
	return len(s.sent[who]) < s.limits.Hour
}

func (s *Server) didSend(who string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent[who] = append(s.sent[who], s.now())
}

type idsAsk struct {
	IDs     []string `json:"ids"`
	Folder  string   `json:"folder"`
	Seen    *bool    `json:"seen"`
	Flagged *bool    `json:"flagged"`
}

// some reads an operation on messages.
func some(body []byte) (q idsAsk, err error) {
	if err = read(body, &q); err == nil && (len(q.IDs) == 0 || len(q.IDs) > provider.MaxChanged) {
		err = errBadAsk
	}
	return q, err
}

var done = map[string]bool{"done": true}

func move(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	q, err := some(body)
	if err != nil || q.Folder == "" || q.Seen != nil || q.Flagged != nil {
		return nil, errBadAsk
	}
	return done, box.Move(ctx, q.IDs, q.Folder)
}

func mark(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	q, err := some(body)
	if err != nil || q.Folder != "" || q.Seen == nil && q.Flagged == nil {
		return nil, errBadAsk
	}
	return done, box.Mark(ctx, q.IDs, q.Seen, q.Flagged)
}

func remove(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	q, err := some(body)
	if err != nil || q.Folder != "" || q.Seen != nil || q.Flagged != nil {
		return nil, errBadAsk
	}
	return done, box.Delete(ctx, q.IDs)
}

// upload streams one file to the mail server. It is a transfer: it takes a
// place, and is ended when no byte moves.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.ContentLength < 0:
		refuse(w, http.StatusLengthRequired, "mail.no_length", "an upload says its length")
		return
	case r.ContentLength > provider.MaxUpload:
		refuse(w, http.StatusRequestEntityTooLarge, "mail.too_large", "the file is too large to attach")
		return
	}
	w.Header().Set("Connection", "close") // a refusal does not wait for the file
	box, who, ok := s.enter(w, r, true)
	if !ok {
		return
	}
	if !s.take(who) {
		s.refused(w, Busy)
		return
	}
	w.Header().Del("Connection")
	defer s.give(who)
	id, err := box.Upload(r.Context(), &coming{r: r.Body, rc: http.NewResponseController(w), stall: s.limits.Stall}, r.ContentLength)
	if err != nil {
		s.failed(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"upload": id})
}

// coming is a request's body, each read of which has the stall's time: the
// time for the whole request is an operation's, and a file may take longer.
type coming struct {
	r     io.Reader
	rc    *http.ResponseController
	stall time.Duration
}

func (c *coming) Read(p []byte) (int, error) {
	_ = c.rc.SetReadDeadline(time.Now().Add(c.stall))
	return c.r.Read(p)
}
