// Package webmail is the mail page's process and the socket it asks the core
// on. The process reads one member's mailbox for one request at a time, with
// what the core hands it for that request, and keeps none of it: no session,
// no credential, no mail.
//
// Decision: docs/decisions/mail.md#the-mail-pages-process
package webmail

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	coremail "github.com/yongjohnlee80/autopanel/core/mail"
)

// THE CORE'S SOCKET — one question and one answer a connection, each one line
// of JSON of at most AskMessage bytes, within AskTime. The core answers at
// most AskInFlight at once; one more is told it is busy. The socket is the
// mail page's process's alone (peercred), speaks nothing else, and reaches no
// verb.

const (
	AskMessage  = 8 << 10
	AskTime     = 2 * time.Second
	AskInFlight = 16
)

// Ask is a browser's request as it came: what the core checks a session, an
// origin and a second token from. The process reads none of it.
type Ask struct {
	Session   string `json:"session"`
	CSRF      string `json:"csrf"`
	Origin    string `json:"origin"`
	FetchSite string `json:"fetch_site"`
	Authority string `json:"authority"` // the host the request was sent to
	Client    string `json:"client"`    // the address the gate named
	Call      bool   `json:"call"`      // a POST, which must carry the page's own origin and the second token
}

// Answer is whose mailbox the request is for, and how it is entered. The
// statuses are core/mail's Way…, and those of the session below.
type Answer = coremail.BoxAnswer

const (
	Unauthorised = "unauthorised" // no live session
	Forbidden    = "forbidden"    // not this host's own page
	CrossOrigin  = "cross-origin" // not with this session's token, or not from this host's own page
	MustChange   = "must-change"  // a passphrase to change first
	Busy         = "busy"         // too many questions at once
)

// Core is what the socket asks.
type Core interface {
	MailBox(ctx context.Context, ask Ask) Answer
}

// ServeCore answers the mail page's process on l from core until l closes. A
// peer that is not allowed is the listener's to refuse (peercred).
func ServeCore(l net.Listener, core Core) error {
	slots := make(chan struct{}, AskInFlight)
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(AskTime))
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				_ = json.NewEncoder(c).Encode(Answer{Status: Busy})
				return
			}
			line, err := readLine(c)
			var q Ask
			if err != nil || json.Unmarshal(line, &q) != nil {
				return // no question: no answer
			}
			ctx, cancel := context.WithTimeout(context.Background(), AskTime)
			defer cancel()
			_ = json.NewEncoder(c).Encode(core.MailBox(ctx, q))
		}()
	}
}

// readLine is one line of at most AskMessage bytes.
func readLine(r io.Reader) ([]byte, error) {
	line, err := bufio.NewReader(io.LimitReader(r, AskMessage+1)).ReadBytes('\n')
	if err == nil && len(line) > AskMessage {
		err = errors.New("webmail: a message too long")
	}
	return line, err
}

// Client asks the core at a socket.
type Client struct{ sock string }

// NewClient asks the core at sock.
func NewClient(sock string) Client { return Client{sock} }

// MailBox asks the core. Any failure, and an answer that lacks what its status
// promises, is WayUnavailable: no answer is never a yes.
func (k Client) MailBox(ctx context.Context, q Ask) Answer {
	down := Answer{Status: coremail.WayUnavailable}
	line, err := json.Marshal(q)
	if err != nil || len(line)+1 > AskMessage {
		return Answer{Status: Unauthorised} // no cookie or token of ours is so long
	}
	ctx, cancel := context.WithTimeout(ctx, AskTime)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", k.sock)
	if err != nil {
		return down
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	if _, err := c.Write(append(line, '\n')); err != nil {
		return down
	}
	got, err := readLine(c)
	var a Answer
	if err != nil || json.Unmarshal(got, &a) != nil || a.Status == "" ||
		a.Status == coremail.WayOK && (a.Account == "" || a.Address == "" || a.Secret == "") {
		return down
	}
	return a
}
