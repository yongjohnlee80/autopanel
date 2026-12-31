// Package drive is the members' drive: folders and files, shared with other
// members by name. It holds the structure and the rules: what the store
// keeps, who may do what, and the life of a content from the upload that is
// asked for to the object that is removed. A file's bytes are never here:
// they are encrypted by a process of their own and kept in a bucket.
//
// Decision: docs/decisions/drive.md
package drive

import (
	"errors"
	"strconv"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
)

// What a node is.
const (
	KindFolder = "folder"
	KindFile   = "file"
)

// Node is a folder or a file of one member's drive.
type Node struct {
	ID     int64
	Owner  int64 // the member whose drive it is in; never changed
	Parent int64 // 0: the drive's root
	Kind   string
	Name   string // as the member typed it; unique in its folder among nodes not in the trash, compared folded
	// Size and Content are a file's: its plaintext bytes, and its content's
	// row. Both are read from its whole content, and are 0 for a folder.
	Size    int64
	Content int64
	AddedBy int64 // who made it; 0 when that member is gone
	Trashed int64 // when it was put in the trash; 0: not
	Created int64
	Changed int64
}

// IsFolder reports whether n is a folder.
func (n Node) IsFolder() bool { return n.Kind == KindFolder }

// The states of a content.
//
// Decision: docs/decisions/drive.md#the-life-of-a-content
const (
	Pending = "pending" // asked for; its ticket not yet used
	Sending = "sending" // claimed by its one sender, whose lease is kept
	Whole   = "whole"   // a file's content
	Kept    = "kept"    // the content a file had before it was replaced
	Dead    = "dead"    // nothing may read it; its key is erased; its object is owed a delete
)

// Format is the encryption format a new content is written in, and
// WrappedKey the length of a content's key as that format wraps it: a
// 12-byte nonce, the 32-byte key and a 16-byte tag.
const (
	Format     = format.Version
	WrappedKey = format.Wrapped
)

// Target is where an upload was asked to go.
type Target struct {
	Parent int64  // the folder; 0: the drive's root
	Name   string // the name asked for
	File   int64  // the file it replaces, when it was begun as a replacement
}

// Content is one upload: one key, one object, written once.
type Content struct {
	ID      int64
	Owner   int64  // the drive whose quota it counts against; 0 once dead
	By      int64  // the member who began it; 0 when that member is gone
	Node    int64  // the file it is, or was, the content of: whole and kept
	Object  string // the bucket's key: random, nothing of the name
	Key     []byte // its key, wrapped by the drive's key; empty until the commit and when dead
	KeyGen  int    // which drive key wrapped it
	Format  int
	Size    int64 // plaintext bytes
	Chunk   int   // plaintext bytes a chunk
	State   string
	For     Target
	Name    string // the name its file had at the commit, which is the commit's answer for good; whole and kept
	Ticket  []byte // the SHA-256 of its ticket; the ticket is kept nowhere
	Session []byte // the SHA-256 of the cookie of the session that began it; empty for a device's
	Device  int64  // the device that began it; 0 for a session's
	Attempt []byte // 16 random bytes, set when its one sender claims it
	Lease   int64  // until when its sender is taken to be alive
	Begun   int64
	Whole   int64 // when it was committed
	Kept    int64 // when it was replaced
	Died    int64 // when it became dead
}

// DeadContent is a content whose object, and whose parts, are owed a delete.
type DeadContent struct {
	ID     int64
	Object string
	Died   int64
	Over   bool // its grace is over: once the bucket holds nothing of it, its row may go
}

// Share gives a member a node, and what is under a folder.
type Share struct {
	Node, Member int64
	Write        bool
}

// Quota is a drive's figures. Used plus Reserved is never above Allowed.
type Quota struct {
	Owner    int64
	Allowed  int64 // bytes the drive may hold
	Used     int64 // its whole and kept contents
	Reserved int64 // its pending and sending contents
	Nodes    int64 // its folders and files, the trash included
}

// Member is a user as the drive knows one.
type Member struct {
	ID         int64
	Name       string
	Disabled   bool
	MustChange bool // a passphrase to change before anything else
}

// Session is a browser session as the drive reads one.
type Session struct {
	User    int64
	Host    string
	Created int64
	Seen    int64
}

// Limits are the drive's bounds. Each is a setting; these are what a host
// with 2 GB carries beside mail and the gate.
//
// Decision: docs/decisions/drive.md#the-bounds
type Limits struct {
	File          int64         // the largest file
	Ahead         int64         // what is reserved past what came of an upload that did not say its size
	Quota         int64         // what a new drive is allowed
	Chunk         int           // plaintext bytes a chunk
	UploadsMember int           // uploads at once, a member
	UploadsAll    int           // and in all
	Ticket        time.Duration // how long a ticket may wait to be claimed
	Lease         time.Duration // how long a sender is taken to be alive after a renewal
	Upload        time.Duration // an upload ends after this, whatever moves
	Grace         time.Duration // how long a dead content's row stays
	Held          time.Duration // how long the trash, and a replaced file's old content, are kept
	FolderNodes   int           // folders and files in one folder
	Depth         int           // folders deep
	DriveNodes    int64         // folders and files in one drive, the trash included
	Page          int           // nodes a list answers at once
	Shares        int           // members one node is shared with
	Previous      int           // contents a file had that are kept
	Devices       int           // devices a member has
}

// DefaultLimits are the bounds a host starts with.
func DefaultLimits() Limits {
	return Limits{
		File:          5 << 30,
		Ahead:         64 << 20,
		Quota:         5 << 30,
		Chunk:         format.Chunk,
		UploadsMember: 2,
		UploadsAll:    4,
		Ticket:        15 * time.Minute,
		Lease:         2 * time.Minute,
		Upload:        6 * time.Hour,
		Grace:         time.Hour,
		Held:          30 * 24 * time.Hour,
		FolderNodes:   10000,
		Depth:         16,
		DriveNodes:    200000,
		Page:          200,
		Shares:        64,
		Previous:      100,
		Devices:       20,
	}
}

var (
	// ErrNotFound is a node that is not there, and one the caller may not
	// know of: the two are told apart nowhere.
	ErrNotFound       = errors.New("drive: no such file")
	ErrNotYours       = errors.New("drive: that is not yours to change")
	ErrBadName        = errors.New("drive: a name is 1 to 255 bytes, with no slash and no control character, and not . or ..")
	ErrNameTaken      = errors.New("drive: the folder has something of that name")
	ErrNotAFolder     = errors.New("drive: that is no folder")
	ErrTrashed        = errors.New("drive: that is in the trash")
	ErrNotTrashed     = errors.New("drive: that is not in the trash")
	ErrFolderTrashed  = errors.New("drive: its folder is in the trash")
	ErrCycle          = errors.New("drive: a folder cannot move into itself or anything under it")
	ErrTooDeep        = errors.New("drive: folders nest too deep")
	ErrFolderFull     = errors.New("drive: the folder is full")
	ErrTooManyNodes   = errors.New("drive: the drive holds too many folders and files")
	ErrOtherDrive     = errors.New("drive: a folder or a file stays in its owner's drive")
	ErrNoMember       = errors.New("drive: no such member")
	ErrBadShare       = errors.New("drive: a share is read, write or none, with a member who is not the owner")
	ErrTooManyShares  = errors.New("drive: shared with too many members")
	ErrQuotaFull      = errors.New("drive: the drive is full")
	ErrTooLarge       = errors.New("drive: the file is too large")
	ErrBusy           = errors.New("drive: too many uploads at once")
	ErrQuotaInUse     = errors.New("drive: the drive holds more than that")
	ErrOff            = errors.New("drive: the drive is off on this host")
	ErrNoDevice       = errors.New("drive: no such device")
	ErrBadDevice      = errors.New("drive: a device has a name of 1 to 64 letters, a folder you may open or none, and an end to come or none")
	ErrTooManyDevices = errors.New("drive: too many devices")
	ErrPassphrase     = errors.New("drive: that is not the passphrase")
	ErrWait           = errors.New("drive: too many wrong passphrases; wait and try again")
	ErrNotMember      = errors.New("drive: the drive is a member's, signed in")

	// What the drive's own process is answered. None of them says more: a
	// sender that is refused stops, whatever the reason.
	ErrNoUpload = errors.New("drive: no such upload")        // a ticket that is unknown, used, over, or another session's
	ErrStopped  = errors.New("drive: the upload is over")    // a word about a content that is no longer being sent
	ErrNotYet   = errors.New("drive: its grace is not over") // a dead content's row asked to go too soon
	ErrBadKey   = errors.New("drive: that is no wrapped key")
)

// full is ErrQuotaFull saying what a member could purge: what the trash
// holds, and the old contents of replaced files.
type full struct{ free, trash, kept int64 }

func (f full) Error() string { return ErrQuotaFull.Error() + ": " + f.PublicDetail() }
func (f full) Unwrap() error { return ErrQuotaFull }

// PublicDetail is the figures, in bytes: nothing but the caller's own drive.
func (f full) PublicDetail() string {
	return strconv.FormatInt(f.free, 10) + " bytes are free; the trash holds " + strconv.FormatInt(f.trash, 10) +
		" bytes and replaced files' old contents " + strconv.FormatInt(f.kept, 10)
}

// limit is one of the bound errors saying its figure.
type limit struct {
	err    error
	figure int64
	unit   string
}

func (l limit) Error() string { return l.err.Error() + ": " + l.PublicDetail() }
func (l limit) Unwrap() error { return l.err }
func (l limit) PublicDetail() string {
	return "at most " + strconv.FormatInt(l.figure, 10) + " " + l.unit
}
