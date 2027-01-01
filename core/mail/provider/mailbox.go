package provider

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// A MAILBOX — what the mail page's process does as one joined mailbox,
// with the app password the core hands it for one request. It is not the core's
// Server: it signs in as the mailbox, and can reach no other account.
//
// Every answer is bounded, whatever a message holds: the bounds below are the
// implementation's to keep.

// Mailboxes is a Product whose mailboxes can be read by an app password made
// for UseWebmail.
type Mailboxes interface {
	// Mailbox is the mailbox of the account accountID at base, signing in as
	// address with secret. It asks the server nothing by itself.
	Mailbox(base, accountID, address, secret string) Mailbox
}

// The bounds of what is read.
const (
	PageSize       = 50        // messages a page of a list
	MaxText        = 256 << 10 // bytes of a message's plain text
	MaxHTML        = 1 << 20   // and of its HTML
	MaxBodyParts   = 8         // parts either is made of; the rest are not read
	MaxAttachments = 100       // attachments listed
	MaxPeople      = 100       // addresses listed of each header
)

// The bounds of what is written.
const (
	MaxUpload     = 18 << 20 // bytes of one file to attach
	MaxDraftText  = 200 << 10
	MaxSubject    = 998 // a header line's length
	MaxDraftFiles = 25
	MaxRecipients = 50       // of a message, To, Cc and Bcc together
	MaxSend       = 25 << 20 // bytes of a message as it is sent
	MaxChanged    = PageSize // messages one Move, Mark or Delete names
)

// Mailbox reads and writes one mailbox. An id is one it gave before, or came from a
// browser: one that is not of the server's form, and one of another account's,
// is ErrNoMessage.
type Mailbox interface {
	Address() string // the mailbox's own
	Folders(ctx context.Context) ([]Folder, error)
	// List is a page of messages, newest first: of a folder, or of all with
	// folder "". query, when not "", keeps those holding its words. from is how
	// many to pass over.
	List(ctx context.Context, folder, query string, from int) (Page, error)
	Message(ctx context.Context, id string) (Message, error)
	// HTML is the message's own HTML, as it was sent and cut at MaxHTML: it is
	// not safe to show. ErrNoMessage when it has none.
	HTML(ctx context.Context, id string) (string, error)
	// File is the message's n-th attachment, counted from 0 as Message lists
	// them, and its bytes, which the caller closes. They end with an error when
	// ctx does.
	File(ctx context.Context, id string, n int) (Attachment, io.ReadCloser, error)
	// Raw is the message as it was received, and its size.
	Raw(ctx context.Context, id string) (size int64, _ io.ReadCloser, _ error)

	// Upload keeps size bytes of a file for a draft to take, and answers the
	// id to name there. The server lets go of one no draft took, within the
	// hour.
	Upload(ctx context.Context, body io.Reader, size int64) (string, error)
	// SaveDraft makes a draft, From the mailbox's own address and no other, and
	// answers its id. With d.Replaces that draft is removed once the new one is
	// there; one that is no draft any more is left, and is ErrNotADraft.
	// ErrGone when a file it names is not there any more.
	SaveDraft(ctx context.Context, d Draft) (string, error)
	// Send sends a draft and files it with the sent messages, as one act of the
	// server's. ErrNotADraft when it is none: it was sent already, or never was
	// one. ErrNotOwnDraft when it says it is from anyone but the mailbox. No
	// error says that the server took it, and not yet that it took it for
	// anybody: Outcome says that.
	Send(ctx context.Context, id string) (Outcome, error)
	// Move files messages in one folder, and no other. Move, Mark and Delete pass
	// over a message that is gone.
	Move(ctx context.Context, ids []string, folder string) error
	// Mark sets or clears what is not nil.
	Mark(ctx context.Context, ids []string, seen, flagged *bool) error
	// Delete moves messages to the trash; one that is there already is removed
	// for good.
	Delete(ctx context.Context, ids []string) error
}

// Draft is a message being written.
type Draft struct {
	Replaces    string // the draft it takes the place of; "" for a new one. What that one answers, this one does
	Answers     string // the message it is a reply to; "" for none. One that is gone is no thread, and no error
	To, Cc, Bcc []Person
	Subject     string
	Text        string
	Files       []DraftFile
}

// DraftFile is a file of a draft: one that was uploaded, or the n-th of a
// message in the mailbox (the draft it replaces, or one that is forwarded), or
// with Whole that message itself, without the lines that name its blind copies.
type DraftFile struct {
	Upload  string
	Message string
	N       int
	Whole   bool
	Name    string // for an upload and a whole message; a message's file keeps its own
	Type    string
}

// Outcome is what became of a message that was sent.
type Outcome struct {
	// Sent is false when the server refused it for everyone it is for. Draft
	// then says that it is a draft again.
	Sent, Draft bool
	// Filed is false when it went out and is still among the drafts, as one:
	// sent again, it would go out twice.
	Filed bool
	// Missed are those the server refused it for at once: it has no such
	// mailbox, or takes no more for them now. What another host says later
	// comes to the mailbox as a message.
	Missed []Missed
}

// Missed is one a message did not go to. Later: the server takes it another time.
type Missed struct {
	Address string
	Later   bool
}

// Folder is one of a mailbox's folders.
type Folder struct {
	ID     string
	Parent string // the folder it is in; "" at the top
	Name   string
	Role   string // "inbox", "drafts", "sent", "trash", "junk", "archive"; "" for the owner's own
	Total  int
	Unread int
}

// Person is an address with the name it was written with.
type Person struct{ Name, Address string }

// Undirected is s without the marks that turn the direction of what follows
// them. A stranger's name with one would have the address shown beside it, or
// the end of a file's name, read backwards.
func Undirected(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '\u202A' && r <= '\u202E' || r >= '\u2066' && r <= '\u2069' {
			return -1
		}
		return r
	}, s)
}

// Head is a message in a list.
type Head struct {
	ID          string
	From, To    []Person
	Subject     string
	Preview     string
	Received    time.Time
	Size        int64
	Seen        bool
	Flagged     bool
	Draft       bool
	Answered    bool
	Attachments bool
	// Bare: its headers are larger than a list takes. Only its id, size, date
	// and marks are here.
	Bare bool
}

// Page is a page of a list, and how many messages the whole list has.
type Page struct {
	Messages []Head
	Total    int
}

// Message is one message, without its HTML and without its attachments' bytes.
type Message struct {
	Head
	Cc, Bcc, ReplyTo []Person
	Folders          []string // the ids of the folders it is in
	Text             string   // its plain text; "" when it has none
	Cut              bool     // the text is longer than what is here
	HasHTML          bool
	Files            []Attachment
	MoreFiles        bool // it has more than MaxAttachments
}

// Attachment is a file in a message. Name and Type are the sender's words.
type Attachment struct {
	Name string
	Type string
	Size int64
}

var (
	// ErrNoMessage is a message, a part of one, or a folder the mailbox does
	// not have.
	ErrNoMessage = errors.New("the mailbox has no such message")
	// ErrTooLarge is an answer larger than a mailbox's reader takes.
	ErrTooLarge = errors.New("the message is larger than can be shown")
	// ErrNotADraft is a message to be sent or replaced that is no draft.
	ErrNotADraft = errors.New("the message is not a draft, or not any more")
	// ErrNotOwnDraft is a draft that says it is from someone else, or asks for
	// answers to go elsewhere: another program wrote it.
	ErrNotOwnDraft = errors.New("the draft is not from this mailbox's own address")
	// ErrFull is a mailbox that holds as much as it may.
	ErrFull = errors.New("the mailbox is full")
	// ErrMayNotSend is a message the server does not let the mailbox send. It
	// was not sent.
	ErrMayNotSend = errors.New("the mailbox may not send")
	// ErrGone is a file to attach that the server no longer keeps.
	ErrGone = errors.New("a file to attach is not kept any more")
	// ErrNoRecipient is a draft to be sent to nobody.
	ErrNoRecipient = errors.New("the draft has no recipient")
	// ErrTooBig is a message larger than may be sent.
	ErrTooBig = errors.New("the message is larger than may be sent")
	// ErrTooMany is a message to more recipients than may be written to.
	ErrTooMany = errors.New("the message has too many recipients")
)
