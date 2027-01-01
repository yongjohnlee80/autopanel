package stalwart

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// WRITING — drafts, sending, and where messages are kept. A message's From is
// always the mailbox's own address, written here: the server holds the
// envelope's sender to the account and does not look at From, so nothing else
// would.

// changed is a /set's answer, and why the first object was refused.
type changed struct {
	Created      map[string]struct{ ID string } `json:"created"`
	NotCreated   map[string]*SetError           `json:"notCreated"`
	NotUpdated   map[string]*SetError           `json:"notUpdated"`
	NotDestroyed map[string]*SetError           `json:"notDestroyed"`
}

func (c changed) refused(method string) error {
	for _, m := range []map[string]*SetError{c.NotCreated, c.NotUpdated, c.NotDestroyed} {
		for _, e := range m {
			switch e.Type {
			case "notFound":
				return provider.ErrNoMessage
			case "blobNotFound":
				return provider.ErrGone
			case "overQuota":
				return provider.ErrFull
			case "forbiddenFrom", "forbiddenMailFrom", "forbiddenToSend":
				return fmt.Errorf("%w: %s", provider.ErrMayNotSend, e.Type)
			}
			e.Method = method
			return refused(e)
		}
	}
	return nil
}

func (m *mailbox) set(ctx context.Context, method string, args map[string]any) (changed, error) {
	var a changed
	if err := m.call(ctx, method, args, &a); err != nil {
		return a, err
	}
	return a, a.refused(method)
}

func (m *mailbox) Upload(ctx context.Context, body io.Reader, size int64) (string, error) {
	if size < 0 || size > provider.MaxUpload {
		return "", provider.ErrTooBig
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.base+"/jmap/upload/"+url.PathEscape(m.account)+"/", io.LimitReader(body, size))
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	req.SetBasicAuth(m.address, m.secret)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := mailboxHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var up struct {
		BlobID string `json:"blobId"`
	}
	switch raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10)); {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", provider.ErrUnauthorized
	case err != nil:
		return "", err
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated, json.Unmarshal(raw, &up) != nil, up.BlobID == "":
		return "", fmt.Errorf("mail: the mailbox: an upload: Stalwart answered %d", resp.StatusCode)
	}
	return up.BlobID, nil
}

// folderOf is the id of the folder with a role, "" when there is none.
func (m *mailbox) folderOf(ctx context.Context, role string) (string, error) {
	fs, err := m.Folders(ctx)
	for _, f := range fs {
		if f.Role == role {
			return f.ID, err
		}
	}
	return "", err
}

func addresses(ps []provider.Person) []map[string]any {
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		a := map[string]any{"email": p.Address}
		if p.Name != "" {
			a["name"] = p.Name
		}
		out = append(out, a)
	}
	return out
}

func (m *mailbox) SaveDraft(ctx context.Context, d provider.Draft) (string, error) {
	drafts, err := m.folderOf(ctx, "drafts")
	switch {
	case err != nil:
		return "", err
	case drafts == "":
		return "", errors.New("mail: the mailbox has no folder for drafts")
	}
	var answers, refs []string
	if d.Replaces != "" {
		old, err := m.draft(ctx, d.Replaces, []string{"inReplyTo", "references"})
		if err != nil {
			return "", err
		}
		answers, refs = messageIDs(old.InReplyTo), messageIDs(old.References)
	}
	msg := map[string]any{"mailboxIds": map[string]bool{drafts: true}, "keywords": map[string]bool{"$draft": true, "$seen": true},
		"from": addresses([]provider.Person{{Address: m.address}}), "to": addresses(d.To), "cc": addresses(d.Cc), "bcc": addresses(d.Bcc), "subject": d.Subject,
		"bodyValues": map[string]any{"text": map[string]string{"value": d.Text}}, "textBody": []map[string]string{{"partId": "text", "type": "text/plain"}}}
	if d.Answers != "" {
		e, err := m.email(ctx, d.Answers, map[string]any{"properties": []string{"id", "messageId", "references", "inReplyTo"}})
		if err != nil && !errors.Is(err, provider.ErrNoMessage) { // one deleted meanwhile keeps nobody from answering it
			return "", err
		}
		if own := messageIDs(e.MessageID); len(own) == 1 && len(e.MessageID) == 1 { // else there is nothing to answer by
			from := e.References
			if len(from) == 0 && len(e.InReplyTo) == 1 {
				from = e.InReplyTo
			}
			answers, refs = own, append(messageIDs(from), own...)
		}
	}
	if len(refs) > maxReferences { // the first says the thread, the last what is answered
		refs = append(refs[:1], refs[len(refs)-maxReferences+1:]...)
	}
	if len(answers) > 0 && len(answers) <= maxReferences {
		msg["inReplyTo"] = answers
		if len(refs) > 0 {
			msg["references"] = refs
		}
	}
	files := make([]map[string]any, 0, len(d.Files))
	held := map[string]email{} // the messages files are taken from, each read once
	for _, f := range d.Files {
		part := map[string]any{"blobId": f.Upload, "name": f.Name, "type": f.Type, "disposition": "attachment"}
		if f.Message != "" {
			e, ok := held[f.Message]
			if !ok {
				if e, err = m.email(ctx, f.Message, map[string]any{"properties": []string{"id", "blobId", "size", "attachments"}, "bodyProperties": partProperties}); err != nil {
					return "", err
				}
				held[f.Message] = e
			}
			if f.Whole {
				if !blobForm(e.BlobID) {
					return "", provider.ErrGone
				}
				blob, err := m.toldToAll(ctx, e.BlobID, e.Size)
				if err != nil {
					return "", err
				}
				part["blobId"] = blob
				files = append(files, part)
				continue
			}
			if f.N < 0 || f.N >= len(e.Attachments) || e.Attachments[f.N].BlobID == nil {
				return "", provider.ErrGone
			}
			a := e.Attachments[f.N]
			part["blobId"], part["name"], part["type"] = *a.BlobID, plainName(deref(a.Name)), plainType(a.Type)
		} else if !blobForm(f.Upload) {
			return "", provider.ErrGone
		}
		files = append(files, part)
	}
	if len(files) > 0 {
		msg["attachments"] = files
	}
	a, err := m.set(ctx, "Email/set", map[string]any{"create": map[string]any{"d": msg}})
	if err != nil {
		return "", err
	}
	id := a.Created["d"].ID
	if id == "" {
		return "", errors.New("mail: the mailbox: a draft was saved and has no id")
	}
	if d.Replaces != "" {
		// The new one is there. One left beside it is an old draft too many, and
		// no reason to say that this was not saved.
		_, _ = m.set(ctx, "Email/set", map[string]any{"destroy": []string{d.Replaces}})
	}
	return id, nil
}

// messageID is the form of a message's id between its angle brackets, and
// mediaType a file's type without its parameters.
var (
	messageID = regexp.MustCompile(`^[!-;=?-~]{1,250}$`)
	mediaType = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,63}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$`)
)

// toldToAll is the message in blob, of size bytes, as anyone may read it: a
// message its owner sent is kept with those it went to as blind copies, and
// passed on as it is it would name them. One that names none is the blob itself.
func (m *mailbox) toldToAll(ctx context.Context, blob string, size int64) (string, error) {
	body, err := m.download(ctx, blob)
	if err != nil {
		return "", err
	}
	defer body.Close()
	r := bufio.NewReaderSize(body, 32<<10)
	head, out, err := headToldToAll(r)
	if err != nil || out == 0 {
		return blob, err
	}
	return m.Upload(ctx, io.MultiReader(bytes.NewReader(head), r), size-int64(out))
}

// maxHead is how large the headers of a message passed on whole may be.
const maxHead = 1 << 20

// headToldToAll reads a message's headers from r, to the empty line that ends
// them, and answers them without the blind copies, and how many bytes that took
// out. It goes by lines and by no parser of addresses: one that does not read
// is left out like any other.
func headToldToAll(r *bufio.Reader) (head []byte, out int, err error) {
	begins, drop, read := true, false, 0
	for {
		part, err := r.ReadSlice('\n') // a long line comes in several
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			return nil, 0, err
		}
		if read += len(part); read > maxHead {
			return nil, 0, provider.ErrTooLarge
		}
		ends := begins && len(bytes.TrimRight(part, "\r\n")) == 0
		if begins && !ends && part[0] != ' ' && part[0] != '\t' { // else it goes on with the field before
			name, _, _ := bytes.Cut(part, []byte(":"))
			name = bytes.TrimSpace(name)
			drop = bytes.EqualFold(name, []byte("Bcc")) || bytes.EqualFold(name, []byte("Resent-Bcc"))
		}
		if drop && !ends {
			out += len(part)
		} else {
			head = append(head, part...)
		}
		if ends || errors.Is(err, io.EOF) {
			return head, out, nil
		}
		begins = part[len(part)-1] == '\n'
	}
}

// messageIDs are those of ids that are one: a stranger wrote them.
func messageIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if messageID.MatchString(id) {
			out = append(out, id)
		}
	}
	return out
}

// plainName is a file's name as another sender gave it, with nothing in it
// that could end a line, and of a name's length.
func plainName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError {
			return -1
		}
		return r
	}, provider.Undirected(s))
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	if strings.TrimSpace(s) == "" {
		return "attachment"
	}
	return s
}

func plainType(s string) string {
	if mediaType.MatchString(s) {
		return s
	}
	return "application/octet-stream"
}

// maxReferences are the ids a reply carries of the messages before it.
const maxReferences = 20

// blobForm reports whether s could be a blob's id: the server's own check says
// the rest.
func blobForm(s string) bool { return idForm.MatchString(s) }

// draft is the draft id, with what more is asked of it.
func (m *mailbox) draft(ctx context.Context, id string, more []string) (email, error) {
	e, err := m.email(ctx, id, map[string]any{"properties": append([]string{"id", "keywords"}, more...)})
	if err == nil && !e.Keywords["$draft"] {
		err = provider.ErrNotADraft
	}
	return e, err
}

func (m *mailbox) Send(ctx context.Context, id string) (provider.Outcome, error) {
	var out provider.Outcome
	e, err := m.draft(ctx, id, []string{"mailboxIds", "size", "from", "sender", "replyTo", "to", "cc", "bcc"})
	if err != nil {
		return out, err
	}
	// Read of the message as it will go: a mail app may have written it.
	switch n := len(e.To) + len(e.Cc) + len(e.Bcc); {
	case len(e.From) != 1 || !strings.EqualFold(e.From[0].Email, m.address) || len(e.Sender) != 0 || len(e.ReplyTo) != 0:
		return out, provider.ErrNotOwnDraft
	case n == 0:
		return out, provider.ErrNoRecipient
	case n > provider.MaxRecipients:
		return out, provider.ErrTooMany
	case e.Size > provider.MaxSend:
		return out, provider.ErrTooBig
	}
	var who struct {
		List []struct{ ID, Email string } `json:"list"`
	}
	if err := m.call(ctx, "Identity/get", map[string]any{"ids": nil}, &who); err != nil {
		return out, err
	}
	identity := ""
	for _, i := range who.List {
		if strings.EqualFold(i.Email, m.address) {
			identity = i.ID
			break
		}
	}
	if identity == "" {
		return out, errors.New("mail: the mailbox has no identity of its own address to send as")
	}
	sent, err := m.folderOf(ctx, "sent")
	if err != nil {
		return out, err
	}
	after := map[string]any{"keywords/$draft": nil, "keywords/$seen": true}
	if sent != "" { // else it stays where it is, no draft any more
		after["mailboxIds"] = map[string]bool{sent: true}
	}
	var a changed
	then, err := m.calls(ctx, "EmailSubmission/set", map[string]any{"create": map[string]any{"s": map[string]any{"emailId": id, "identityId": identity}},
		"onSuccessUpdateEmail": map[string]any{"#s": after}}, &a)
	if err == nil {
		err = a.refused("EmailSubmission/set")
	}
	if err != nil {
		return out, err
	}
	// The server has it. What was to be done to the message has an answer of its own.
	if len(then) == 1 {
		var name string
		var done changed
		out.Filed = json.Unmarshal(then[0][0], &name) == nil && name == "Email/set" && json.Unmarshal(then[0][1], &done) == nil && done.refused(name) == nil
	}
	if out.Missed, out.Sent = m.missed(ctx, a.Created["s"].ID); !out.Sent {
		_, err = m.set(ctx, "Email/set", map[string]any{"update": map[string]any{id: map[string]any{"keywords/$draft": true, "mailboxIds": e.MailboxIDs}}})
		out.Filed, out.Draft = false, err == nil
		return out, nil
	}
	if !out.Filed {
		// The mark alone, then: while it is there the message can be sent again.
		_, err = m.set(ctx, "Email/set", map[string]any{"update": map[string]any{id: map[string]any{"keywords/$draft": nil}}})
		out.Filed = err == nil
	}
	return out, nil
}

// missed are those the submission id was refused for, and whether it went to
// anyone. The server makes a submission whatever it answers for each person: a
// mailbox that is not there, or its own limit, stands only here, and nothing
// else ever says it. One that can't be read is taken as sent, as it may have been.
func (m *mailbox) missed(ctx context.Context, id string) (out []provider.Missed, sent bool) {
	var got struct {
		List []struct {
			Status map[string]struct {
				Delivered string `json:"delivered"`
				Reply     string `json:"smtpReply"`
			} `json:"deliveryStatus"`
		} `json:"list"`
	}
	if id == "" || m.call(ctx, "EmailSubmission/get", map[string]any{"ids": []string{id}, "properties": []string{"id", "deliveryStatus"}}, &got) != nil || len(got.List) != 1 {
		return nil, true
	}
	all := got.List[0].Status
	for _, who := range slices.Sorted(maps.Keys(all)) {
		if s := all[who]; s.Delivered == "no" {
			out = append(out, provider.Missed{Address: provider.Undirected(who), Later: strings.HasPrefix(s.Reply, "4")})
		}
	}
	return out, len(all) == 0 || len(out) < len(all)
}

// each is one change of every message named. One that is gone is passed over.
func (m *mailbox) each(ctx context.Context, ids []string, change map[string]any) error {
	update := make(map[string]any, len(ids))
	for _, id := range ids {
		if !idForm.MatchString(id) {
			return provider.ErrNoMessage
		}
		update[id] = change
	}
	if len(update) == 0 || len(change) == 0 {
		return nil
	}
	var a changed
	if err := m.call(ctx, "Email/set", map[string]any{"update": update}, &a); err != nil {
		return err
	}
	for id, e := range a.NotUpdated {
		if e.Type == "notFound" {
			delete(a.NotUpdated, id)
		}
	}
	return a.refused("Email/set")
}

func (m *mailbox) Move(ctx context.Context, ids []string, folder string) error {
	if !idForm.MatchString(folder) {
		return provider.ErrNoMessage
	}
	return m.each(ctx, ids, map[string]any{"mailboxIds": map[string]bool{folder: true}})
}

func (m *mailbox) Mark(ctx context.Context, ids []string, seen, flagged *bool) error {
	change := map[string]any{}
	for k, v := range map[string]*bool{"keywords/$seen": seen, "keywords/$flagged": flagged} {
		switch {
		case v == nil:
		case *v:
			change[k] = true
		default:
			change[k] = nil
		}
	}
	return m.each(ctx, ids, change)
}

func (m *mailbox) Delete(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if !idForm.MatchString(id) {
			return provider.ErrNoMessage
		}
	}
	if len(ids) == 0 {
		return nil
	}
	trash, err := m.folderOf(ctx, "trash")
	switch {
	case err != nil:
		return err
	case trash == "":
		return errors.New("mail: the mailbox has no trash")
	}
	es, err := m.emails(ctx, ids, map[string]any{"properties": []string{"id", "mailboxIds"}})
	if err != nil {
		return err
	}
	update, destroy := map[string]any{}, []string{}
	for _, e := range es { // one that is gone already is as was asked
		if e.MailboxIDs[trash] && len(e.MailboxIDs) == 1 {
			destroy = append(destroy, e.ID)
		} else {
			update[e.ID] = map[string]any{"mailboxIds": map[string]bool{trash: true}}
		}
	}
	args := map[string]any{}
	if len(update) > 0 {
		args["update"] = update
	}
	if len(destroy) > 0 {
		args["destroy"] = destroy
	}
	if len(args) == 0 {
		return nil
	}
	var a changed
	if err := m.call(ctx, "Email/set", args, &a); err != nil {
		return err
	}
	for _, es := range []map[string]*SetError{a.NotUpdated, a.NotDestroyed} {
		for id, e := range es { // gone since it was read: as was asked too
			if e.Type == "notFound" {
				delete(es, id)
			}
		}
	}
	return a.refused("Email/set")
}
