package provider

import (
	"context"
	"errors"
	"io"
	"time"
)

// A MAILBOX, READ — what the mail page's process does as one joined mailbox,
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

// Mailbox reads one mailbox. An id is one it gave before, or came from a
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
)
