package mail

import "errors"

// A MEMBER'S MAILBOX — the join of one user of AutoPanel to one account of
// the mail server. The mail page reads and sends as that account, for that
// user and nobody else.
//
// One row is a join (mail_box, migration 000014): at most one mailbox a user
// and one user a mailbox. The store and the mail server cannot commit
// together, so a join is journaled: its row says how far each step got, and
// an end left half made is finished by asking for it again. Every write of a
// row names the generation it read, and a write that finds another changes
// nothing.
//
// Decision: docs/decisions/mail.md#a-members-mailbox-is-a-join

// Box is one join.
type Box struct {
	UserID   int64
	UserName string // the user's name, as the store reads it with the row; not written
	Account  string // the mail server's id of the account
	Address  string // the account's address when it was joined
	State    string // BoxJoining, BoxJoined, BoxEnding or BoxBroken
	Gen      int64  // the row's generation: 1 at its insert, and one more at every write
	WayID    string // the mailbox's app password at the mail server; "" while there is none
	WayMade  int64  // when that one was made, Unix seconds; 0 while there is none
	JoinedAt int64
	JoinedBy string
}

// The states of a join.
const (
	BoxJoining = "joining" // the row is written; what the join needs at the mail server is not all there yet
	BoxJoined  = "joined"
	BoxEnding  = "ending" // the join is being ended; what it made at the mail server is not all gone yet
	BoxBroken  = "broken" // the account is not the one that was joined: only ending it is left
)

var (
	// ErrBoxTaken: the user has a mailbox already, or the mailbox a user.
	ErrBoxTaken = errors.New("mail: the user has a mailbox, or the mailbox has a user")
	// ErrNoBox: the account is joined to no user.
	ErrNoBox = errors.New("mail: the account is joined to no user")
	// ErrNoSuchUser: the user a join names is not there.
	ErrNoSuchUser = errors.New("mail: no such user")
)
