// Package storage is where contents are kept: the bucket, as the drive needs
// one. It knows objects and their bytes. It knows no name, no folder, no
// member and no key: an object is called by a random string and holds bytes
// that are already encrypted.
//
// Every verb asks the bucket one thing, and none decides anything. What is
// alive, what is removed and when is the core's to say; the storage lists
// what the bucket holds and does what it is told.
//
// Decision: docs/decisions/drive.md#where-contents-are-kept
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

var (
	// ErrNoObject: the bucket itself answered that it holds no such object.
	// It is never the answer for a bucket that cannot be reached, that is
	// not there, or that failed: of those nothing is known, and a caller
	// that took them for "no object" would forget objects that are still
	// kept.
	ErrNoObject = errors.New("drive storage: the bucket holds no such object")
	// ErrNoRange: the object is there and has no byte at the place asked
	// for: the range starts at or past its end.
	ErrNoRange = errors.New("drive storage: the object has no such bytes")
	// ErrOrder: a part was given out of its turn. Parts go one after another
	// from 1; nothing was sent.
	ErrOrder = errors.New("drive storage: a part out of its turn")
	// ErrKeepsOld: the bucket keeps what is removed from it, as an old
	// version of the object. It then answers that it holds no such object,
	// and still holds its bytes.
	ErrKeepsOld = errors.New("drive storage: the bucket keeps old versions of its objects, so what is removed stays there; the drive needs a bucket that keeps none")
)

// A Store is a bucket.
//
// Every call ends when its context does, and sets no time of its own: how
// long a part or a finish may take is the caller's to say.
type Store interface {
	// Put writes a whole object in one call: an object small enough to be
	// held whole. The object exists when Put answers nil.
	Put(ctx context.Context, object string, body []byte) error
	// Begin starts an object that is sent in parts. Nothing is kept of it
	// until it is finished but its parts, which Unfinished lists.
	Begin(ctx context.Context, object string) (Upload, error)

	// Read gives the object's bytes from up to to (not included), and the
	// object's whole length; the caller closes body. A range that ends past
	// the object's end is cut there. ErrNoObject when the bucket holds none;
	// ErrNoRange when the range is of no bytes, or from is at or past the
	// object's end.
	Read(ctx context.Context, object string, from, to int64) (body io.ReadCloser, length int64, err error)
	// Length is how many bytes the object has. ErrNoObject when the bucket
	// holds none.
	Length(ctx context.Context, object string) (int64, error)
	// Remove deletes the object. It is done also when there was none.
	// ErrKeepsOld when the bucket says that it only hid it.
	Remove(ctx context.Context, object string) error

	// Unfinished lists the uploads that were begun and neither finished nor
	// aborted, a page at a time. after is "" for the first page and the next
	// of the page before for each one after it; next is "" on the last. Each
	// upload is listed once.
	Unfinished(ctx context.Context, after string) (page []Unfinished, next string, err error)
	// AbortUpload ends an upload by its object and its name, as Unfinished
	// lists them, and removes its parts. It is done also when there was
	// none.
	AbortUpload(ctx context.Context, object, upload string) error
	// Objects lists every object the bucket holds, a page at a time, as
	// Unfinished does its uploads.
	Objects(ctx context.Context, after string) (page []string, next string, err error)
}

// An Upload is one object on its way in, part after part.
//
// It is used by one sender, one call at a time.
type Upload interface {
	// ID is the bucket's name for the upload, as Unfinished lists it.
	ID() string
	// Part sends part n: 1, then 2, and so on. The bucket holds body until
	// the call ends, and the caller may send the same bytes again when it
	// failed: any failure means the part was not taken, however it came.
	// ErrOrder for a part out of its turn.
	Part(ctx context.Context, n int, body []byte) error
	// Finish makes the parts the object. nil says the bucket answered that
	// it did. An error says only that it did not answer so: the object may
	// be there all the same, and its Length settles it.
	Finish(ctx context.Context) error
	// Abort ends the upload and removes its parts. It is done also when the
	// upload was finished or is gone; a finished object stays.
	Abort(ctx context.Context) error
}

// Unfinished is an upload that was begun and not finished.
type Unfinished struct {
	Object string
	Upload string    // the bucket's name for it
	Begun  time.Time // by the bucket's clock
}
