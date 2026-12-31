package stalwart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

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
	if d.Replaces != "" {
		if _, err := m.draft(ctx, d.Replaces, nil); err != nil {
			return "", err
		}
	}
	msg := map[string]any{"mailboxIds": map[string]bool{drafts: true}, "keywords": map[string]bool{"$draft": true, "$seen": true},
		"from": addresses([]provider.Person{{Address: m.address}}), "to": addresses(d.To), "cc": addresses(d.Cc), "bcc": addresses(d.Bcc), "subject": d.Subject,
		"bodyValues": map[string]any{"text": map[string]string{"value": d.Text}}, "textBody": []map[string]string{{"partId": "text", "type": "text/plain"}}}
	if d.Answers != "" {
		e, err := m.email(ctx, d.Answers, map[string]any{"properties": []string{"id", "messageId", "references", "inReplyTo"}})
		if err != nil {
			return "", err
		}
		if len(e.MessageID) == 1 { // else there is nothing to answer by
			from := e.References
			if len(from) == 0 && len(e.InReplyTo) == 1 {
				from = e.InReplyTo
			}
			refs := append(append([]string{}, from...), e.MessageID[0])
			if len(refs) > maxReferences { // the first says the thread, the last what is answered
				refs = append(refs[:1], refs[len(refs)-maxReferences+1:]...)
			}
			msg["inReplyTo"], msg["references"] = e.MessageID, refs
		}
	}
	files := make([]map[string]any, 0, len(d.Files))
	held := map[string]email{} // the messages files are taken from, each read once
	for _, f := range d.Files {
		part := map[string]any{"blobId": f.Upload, "name": f.Name, "type": f.Type, "disposition": "attachment"}
		if f.Message != "" {
			e, ok := held[f.Message]
			if !ok {
				if e, err = m.email(ctx, f.Message, map[string]any{"properties": []string{"id", "attachments"}, "bodyProperties": partProperties}); err != nil {
					return "", err
				}
				held[f.Message] = e
			}
			if f.N < 0 || f.N >= len(e.Attachments) || e.Attachments[f.N].BlobID == nil {
				return "", provider.ErrGone
			}
			a := e.Attachments[f.N]
			part["blobId"], part["name"], part["type"] = *a.BlobID, a.Name, a.Type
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

func (m *mailbox) Send(ctx context.Context, id string) error {
	e, err := m.draft(ctx, id, []string{"mailboxIds", "size", "from", "sender", "replyTo", "to", "cc", "bcc"})
	if err != nil {
		return err
	}
	// Read of the message as it will go: a mail app may have written it.
	switch n := len(e.To) + len(e.Cc) + len(e.Bcc); {
	case len(e.From) != 1 || !strings.EqualFold(e.From[0].Email, m.address) || len(e.Sender) != 0 || len(e.ReplyTo) != 0:
		return provider.ErrNotOwnDraft
	case n == 0:
		return provider.ErrNoRecipient
	case n > provider.MaxRecipients:
		return provider.ErrTooMany
	case e.Size > provider.MaxSend:
		return provider.ErrTooBig
	}
	var who struct {
		List []struct{ ID, Email string } `json:"list"`
	}
	if err := m.call(ctx, "Identity/get", map[string]any{"ids": nil}, &who); err != nil {
		return err
	}
	identity := ""
	for _, i := range who.List {
		if strings.EqualFold(i.Email, m.address) {
			identity = i.ID
			break
		}
	}
	if identity == "" {
		return errors.New("mail: the mailbox has no identity of its own address to send as")
	}
	sent, err := m.folderOf(ctx, "sent")
	if err != nil {
		return err
	}
	after := map[string]any{"keywords/$draft": nil, "keywords/$seen": true}
	if sent != "" { // else it stays where it is, no draft any more
		after["mailboxIds"] = map[string]bool{sent: true}
	}
	_, err = m.set(ctx, "EmailSubmission/set", map[string]any{"create": map[string]any{"s": map[string]any{"emailId": id, "identityId": identity}},
		"onSuccessUpdateEmail": map[string]any{"#s": after}})
	return err
}

// each is one change of every message named, all or none asked for.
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
	_, err := m.set(ctx, "Email/set", map[string]any{"update": update})
	return err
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
	_, err = m.set(ctx, "Email/set", args)
	return err
}
