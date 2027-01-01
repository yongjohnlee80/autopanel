package stalwart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// A MAILBOX OVER JMAP — RFC 8621's methods, as the mailbox itself over HTTP
// Basic. The addresses are made here and not taken from the server's session,
// which names the public mail host. An answer is read to mailboxAnswer and no
// further, so a message cannot fill the reader's memory.

var mailUsing = []string{"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:mail", "urn:ietf:params:jmap:submission"}

// mailboxAnswer bounds one answer. The HTML asked for is at most MaxHTML, and
// what JSON makes of it can be several times as long (`\u003c` for a `<`): one
// that is longer than this is ErrTooLarge.
const mailboxAnswer = 2 << 20

// idForm is a JMAP id (RFC 8620, 1.2). Nothing else is sent on as one.
var idForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

var _ provider.Mailboxes = Product{}

// Mailbox implements provider.Mailboxes.
func (Product) Mailbox(base, accountID, address, secret string) provider.Mailbox {
	return &mailbox{base: strings.TrimRight(base, "/"), account: accountID, address: address, secret: secret}
}

type mailbox struct{ base, account, address, secret string }

func (m *mailbox) Address() string { return m.address }

// mailboxHTTP is every mailbox's client. It has no time of its own over a whole
// answer, since a download may take long: call bounds the calls, and the
// caller's context a download. A redirect is not followed: it would carry the
// mailbox's secret to wherever it points.
var mailboxHTTP = &http.Client{
	Transport: &http.Transport{
		DialContext:           dialMailbox,
		ResponseHeaderTimeout: callTimeout, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// mailboxBuffer is what the kernel may keep of a connection to the mail server
// each way. It is the process's own memory to the kernel, and left alone it
// grows to some megabytes a connection while one end is slower than the other:
// a file going up to a mail server that is busy, or a download a browser takes
// slowly. The server is on this host, where a small one costs no speed.
const mailboxBuffer = 128 << 10

func dialMailbox(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	if t, ok := c.(*net.TCPConn); err == nil && ok {
		if err := errors.Join(t.SetWriteBuffer(mailboxBuffer), t.SetReadBuffer(mailboxBuffer)); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, err
}

func (m *mailbox) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, m.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(m.address, m.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := mailboxHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, provider.ErrUnauthorized
	case http.StatusNotFound:
		return nil, provider.ErrNoMessage
	}
	return nil, fmt.Errorf("mail: the mailbox: Stalwart answered %d", resp.StatusCode)
}

// call is one method, as the mailbox, on its own account.
func (m *mailbox) call(ctx context.Context, method string, args map[string]any, out any) error {
	_, err := m.calls(ctx, method, args, out)
	return err
}

// calls is call, and answers what followed the method's own answer: a
// submission is followed by one of what it did to the message.
func (m *mailbox) calls(ctx context.Context, method string, args map[string]any, out any) (after [][3]json.RawMessage, err error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	args["accountId"] = m.account
	body, err := json.Marshal(map[string]any{"using": mailUsing, "methodCalls": []any{[]any{method, args, "c"}}})
	if err != nil {
		return nil, err
	}
	resp, err := m.do(ctx, http.MethodPost, "/jmap/", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mailboxAnswer+1))
	switch {
	case err != nil:
		return nil, err
	case len(raw) > mailboxAnswer:
		return nil, provider.ErrTooLarge
	}
	var env struct {
		MethodResponses [][3]json.RawMessage `json:"methodResponses"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || len(env.MethodResponses) == 0 {
		return nil, fmt.Errorf("mail: %s: an answer that is no JMAP response", method)
	}
	var name string
	_ = json.Unmarshal(env.MethodResponses[0][0], &name)
	if name == "error" {
		var e struct{ Type, Description string }
		_ = json.Unmarshal(env.MethodResponses[0][1], &e)
		return nil, refused(&MethodError{Method: method, Type: e.Type, Description: e.Description})
	}
	return env.MethodResponses[1:], json.Unmarshal(env.MethodResponses[0][1], out)
}

func (m *mailbox) Folders(ctx context.Context) ([]provider.Folder, error) {
	var got struct {
		List []struct {
			ID           string  `json:"id"`
			Name         string  `json:"name"`
			ParentID     *string `json:"parentId"`
			Role         *string `json:"role"`
			TotalEmails  int     `json:"totalEmails"`
			UnreadEmails int     `json:"unreadEmails"`
		} `json:"list"`
	}
	if err := m.call(ctx, "Mailbox/get", map[string]any{"ids": nil,
		"properties": []string{"id", "name", "parentId", "role", "totalEmails", "unreadEmails"}}, &got); err != nil {
		return nil, err
	}
	out := make([]provider.Folder, 0, len(got.List))
	for _, f := range got.List {
		out = append(out, provider.Folder{ID: f.ID, Parent: deref(f.ParentID), Name: f.Name, Role: deref(f.Role), Total: f.TotalEmails, Unread: f.UnreadEmails})
	}
	return out, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type person struct {
	Name  *string `json:"name"`
	Email string  `json:"email"`
}

func people(ps []person) []provider.Person {
	out := make([]provider.Person, 0, min(len(ps), provider.MaxPeople))
	for _, p := range ps[:min(len(ps), provider.MaxPeople)] {
		out = append(out, provider.Person{Name: provider.Undirected(deref(p.Name)), Address: provider.Undirected(p.Email)})
	}
	return out
}

// bodyPart is a part of a message (RFC 8621, 4.1.4).
type bodyPart struct {
	PartID *string `json:"partId"`
	BlobID *string `json:"blobId"`
	Size   int64   `json:"size"`
	Name   *string `json:"name"`
	Type   string  `json:"type"`
}

type email struct {
	ID            string          `json:"id"`
	BlobID        string          `json:"blobId"`
	MailboxIDs    map[string]bool `json:"mailboxIds"`
	Keywords      map[string]bool `json:"keywords"`
	Size          int64           `json:"size"`
	ReceivedAt    time.Time       `json:"receivedAt"`
	From          []person        `json:"from"`
	To            []person        `json:"to"`
	Cc            []person        `json:"cc"`
	Bcc           []person        `json:"bcc"`
	ReplyTo       []person        `json:"replyTo"`
	Sender        []person        `json:"sender"`
	MessageID     []string        `json:"messageId"`
	References    []string        `json:"references"`
	InReplyTo     []string        `json:"inReplyTo"`
	Subject       *string         `json:"subject"`
	Preview       string          `json:"preview"`
	HasAttachment bool            `json:"hasAttachment"`
	TextBody      []bodyPart      `json:"textBody"`
	HTMLBody      []bodyPart      `json:"htmlBody"`
	Attachments   []bodyPart      `json:"attachments"`
	BodyValues    map[string]struct {
		Value       string `json:"value"`
		IsTruncated bool   `json:"isTruncated"`
	} `json:"bodyValues"`
}

func (e email) head() provider.Head {
	return provider.Head{ID: e.ID, From: people(e.From), To: people(e.To), Subject: deref(e.Subject), Preview: e.Preview, Received: e.ReceivedAt, Size: e.Size,
		Seen: e.Keywords["$seen"], Flagged: e.Keywords["$flagged"], Draft: e.Keywords["$draft"], Answered: e.Keywords["$answered"], Attachments: e.HasAttachment}
}

var headProperties = []string{"id", "keywords", "size", "receivedAt", "from", "to", "subject", "preview", "hasAttachment"}

func (m *mailbox) List(ctx context.Context, folder, query string, from int) (provider.Page, error) {
	filter := map[string]any{}
	if folder != "" {
		if !idForm.MatchString(folder) {
			return provider.Page{}, provider.ErrNoMessage
		}
		filter["inMailbox"] = folder
	}
	if query != "" {
		filter["text"] = query
	}
	var ids struct {
		IDs   []string `json:"ids"`
		Total int      `json:"total"`
	}
	if err := m.call(ctx, "Email/query", map[string]any{"filter": filter, "sort": []any{map[string]any{"property": "receivedAt", "isAscending": false}},
		"position": max(from, 0), "limit": provider.PageSize, "calculateTotal": true}, &ids); err != nil {
		return provider.Page{}, err
	}
	out := provider.Page{Messages: []provider.Head{}, Total: ids.Total}
	if len(ids.IDs) == 0 {
		return out, nil
	}
	asked := ids.IDs[:min(len(ids.IDs), provider.PageSize)]
	hs, err := m.heads(ctx, asked)
	if err != nil {
		return provider.Page{}, err
	}
	// The query has the order; a message gone between the two calls is left out.
	byID := make(map[string]provider.Head, len(hs))
	for _, h := range hs {
		byID[h.ID] = h
	}
	for _, id := range asked {
		if h, ok := byID[id]; ok {
			out.Messages = append(out.Messages, h)
		}
	}
	return out, nil
}

// heads reads what a list shows of messages. The server can cut a body and no
// header, and a sender may write thousands of recipients in one: an answer that
// is too large is asked again in halves, and a message that is too large alone
// is read without its headers. So one such message never hides a page.
//
// Each answer is made heads, of MaxPeople at most, before the next is asked:
// what is kept of a page does not grow with what was in its answers.
func (m *mailbox) heads(ctx context.Context, ids []string) ([]provider.Head, error) {
	es, err := m.emails(ctx, ids, map[string]any{"properties": headProperties})
	bare := errors.Is(err, provider.ErrTooLarge)
	switch {
	case bare && len(ids) > 1:
		first, err := m.heads(ctx, ids[:len(ids)/2])
		if err != nil {
			return nil, err
		}
		rest, err := m.heads(ctx, ids[len(ids)/2:])
		return append(first, rest...), err
	case bare:
		es, err = m.emails(ctx, ids, map[string]any{"properties": bareProperties})
	}
	hs := make([]provider.Head, 0, len(es))
	for _, e := range es {
		h := e.head()
		h.Bare = bare
		hs = append(hs, h)
	}
	return hs, err
}

var bareProperties = []string{"id", "keywords", "size", "receivedAt", "hasAttachment"}

func (m *mailbox) emails(ctx context.Context, ids []string, args map[string]any) ([]email, error) {
	var got struct {
		List []email `json:"list"`
	}
	args["ids"] = ids
	err := m.call(ctx, "Email/get", args, &got)
	return got.List, err
}

// email is one message, with what args ask of it.
func (m *mailbox) email(ctx context.Context, id string, args map[string]any) (email, error) {
	if !idForm.MatchString(id) {
		return email{}, provider.ErrNoMessage
	}
	es, err := m.emails(ctx, []string{id}, args)
	switch {
	case err != nil:
		return email{}, err
	case len(es) != 1 || es[0].ID != id:
		return email{}, provider.ErrNoMessage
	}
	return es[0], nil
}

var partProperties = []string{"partId", "blobId", "size", "name", "type"}

// body is the text of the parts of type kind among parts, asked for by fetch
// ("fetchTextBodyValues" or "fetchHTMLBodyValues"). The server gives every part
// of the list up to one length, so the length asked is the bound shared among
// them: the answer stays bounded however many parts a sender made.
func (m *mailbox) body(ctx context.Context, id string, parts []bodyPart, kind, fetch string, most int) (text string, cut bool, err error) {
	var want []string
	for _, p := range parts {
		if strings.EqualFold(p.Type, kind) && p.PartID != nil {
			want = append(want, *p.PartID)
		}
	}
	if len(want) == 0 {
		return "", false, nil
	}
	if len(want) > provider.MaxBodyParts {
		want, cut = want[:provider.MaxBodyParts], true
	}
	e, err := m.email(ctx, id, map[string]any{"properties": []string{"id", "bodyValues"}, fetch: true, "maxBodyValueBytes": max(most/len(parts), 1)})
	if err != nil {
		return "", false, err
	}
	var b strings.Builder
	for _, p := range want {
		v := e.BodyValues[p]
		b.WriteString(v.Value)
		cut = cut || v.IsTruncated
	}
	text = b.String()
	if len(text) > most { // the server's promise, not leant on
		text, cut = strings.ToValidUTF8(text[:most], ""), true
	}
	return text, cut, nil
}

func (m *mailbox) Message(ctx context.Context, id string) (provider.Message, error) {
	e, err := m.email(ctx, id, map[string]any{"bodyProperties": partProperties,
		"properties": append([]string{"mailboxIds", "cc", "bcc", "replyTo", "textBody", "htmlBody", "attachments"}, headProperties...)})
	if err != nil {
		return provider.Message{}, err
	}
	out := provider.Message{Head: e.head(), Cc: people(e.Cc), Bcc: people(e.Bcc), ReplyTo: people(e.ReplyTo), Files: []provider.Attachment{}, Folders: []string{}}
	for f, in := range e.MailboxIDs {
		if in {
			out.Folders = append(out.Folders, f)
		}
	}
	for _, p := range e.HTMLBody {
		out.HasHTML = out.HasHTML || strings.EqualFold(p.Type, "text/html")
	}
	out.MoreFiles = len(e.Attachments) > provider.MaxAttachments
	for _, p := range e.Attachments[:min(len(e.Attachments), provider.MaxAttachments)] {
		out.Files = append(out.Files, p.attachment())
	}
	out.Text, out.Cut, err = m.body(ctx, id, e.TextBody, "text/plain", "fetchTextBodyValues", provider.MaxText)
	return out, err
}

func (p bodyPart) attachment() provider.Attachment {
	return provider.Attachment{Name: provider.Undirected(deref(p.Name)), Type: p.Type, Size: p.Size}
}

func (m *mailbox) HTML(ctx context.Context, id string) (string, error) {
	e, err := m.email(ctx, id, map[string]any{"properties": []string{"id", "htmlBody"}, "bodyProperties": partProperties})
	if err != nil {
		return "", err
	}
	text, _, err := m.body(ctx, id, e.HTMLBody, "text/html", "fetchHTMLBodyValues", provider.MaxHTML)
	if err == nil && text == "" {
		err = provider.ErrNoMessage
	}
	return text, err
}

func (m *mailbox) File(ctx context.Context, id string, n int) (provider.Attachment, io.ReadCloser, error) {
	if n < 0 || n >= provider.MaxAttachments {
		return provider.Attachment{}, nil, provider.ErrNoMessage
	}
	e, err := m.email(ctx, id, map[string]any{"properties": []string{"id", "attachments"}, "bodyProperties": partProperties})
	if err != nil {
		return provider.Attachment{}, nil, err
	}
	if n >= len(e.Attachments) || e.Attachments[n].BlobID == nil {
		return provider.Attachment{}, nil, provider.ErrNoMessage
	}
	b, err := m.download(ctx, *e.Attachments[n].BlobID)
	return e.Attachments[n].attachment(), b, err
}

func (m *mailbox) Raw(ctx context.Context, id string) (int64, io.ReadCloser, error) {
	e, err := m.email(ctx, id, map[string]any{"properties": []string{"id", "blobId", "size"}})
	if err != nil {
		return 0, nil, err
	}
	b, err := m.download(ctx, e.BlobID)
	return e.Size, b, err
}

// download is a blob's bytes. Its name and type in the address are fixed: the
// sender's are the page's to give, not the server's.
func (m *mailbox) download(ctx context.Context, blob string) (io.ReadCloser, error) {
	if blob == "" {
		return nil, errors.New("mail: the mailbox: a part with no content")
	}
	resp, err := m.do(ctx, http.MethodGet, "/jmap/download/"+url.PathEscape(m.account)+"/"+url.PathEscape(blob)+"/file?accept=application%2Foctet-stream", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
