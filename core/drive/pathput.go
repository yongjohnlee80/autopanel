package drive

import (
	"context"
	"encoding/base32"
	"errors"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// A FILE SENT TO A PATH — a device's upload. The request that asks is the one
// that sends, so there is no ticket: the begin claims the content too. What
// differs from the page's is where the file goes. The path is walked at the
// begin and again at the commit, and the file goes there or nowhere: it never
// follows one that was moved and never takes another name, since the client
// goes on asking for the path it named.
//
// The sender says the path and the conditions again at the commit. That gives
// it nothing: the folder and the name must be the begin's, and the right is
// the device's own at that moment.
//
// Decision: docs/decisions/drive.md#a-file-sent-to-a-path

// Unsized is the size of an upload that did not say it.
const Unsized = -1

// spotPut is where a path puts a file: the file it replaces, or the folder and
// the name of a new one.
type spotPut struct {
	owner  int64
	file   Node // no ID: a new one
	parent int64
	name   string // the path's last, composed
}

// putWhere finds it as things are now.
func (d *Drive) putWhere(r Reads, who int64, by Credential, path []string) (s spotPut, err error) {
	if scope, ok := d.stands(r, who, by); !ok {
		return s, ErrNotMember
	} else if !scope.Write {
		return s, ErrNotYours
	}
	if len(path) == 0 {
		return s, ErrNameTaken
	}
	s.name = norm.NFC.String(path[len(path)-1])
	w, err := d.walk(r, who, by, path)
	switch {
	case errors.Is(err, ErrNotFound):
		in, err := d.placeFor(r, who, by, path)
		switch {
		case err != nil:
			return s, err
		case in.took:
			return s, ErrNameTaken
		case !May(who, ActAdd, in.in):
			return s, ErrNotYours
		case !ValidName(s.name):
			return s, ErrBadName
		}
		s.owner, s.parent = in.in.Owner, in.folder()
		return s, nil
	case err != nil:
		return s, err
	case !w.node || w.at.node().IsFolder():
		return s, ErrNameTaken
	case !May(who, ActAdd, w.at):
		return s, ErrNotYours
	}
	s.owner, s.file, s.parent = w.at.Owner, w.at.node(), w.at.node().Parent
	return s, nil
}

// reserve is how much is reserved for an upload that did not say its size once
// want bytes of it have come and have are reserved: some ahead, so that it is
// asked for seldom, but never more than there is.
func (d *Drive) reserve(tx Tx, owner, have, want int64) (int64, error) {
	if want <= have && have > 0 {
		return have, nil
	}
	q := tx.Quota()
	free := q.Allowed - q.Used - q.Reserved
	switch {
	case want > d.limits.File:
		return 0, limit{ErrTooLarge, d.limits.File, "bytes a file"}
	case want-have > free && want > have:
		trash, kept := tx.Held(owner)
		return 0, full{free: free, trash: trash, kept: kept}
	}
	got := max(want, min(want+d.limits.Ahead, have+free, d.limits.File))
	q.Reserved += got - have
	tx.SetQuota(q)
	return got, nil
}

// BeginAt begins an upload to a path, and gives it to its one sender. size is
// Unsized when the client did not say it: then what is reserved, the Size
// answered, grows with what comes (GrowAt), and the commit says the size.
func (d *Drive) BeginAt(ctx context.Context, who int64, by Credential, path []string, size int64, c Conditions) (out Claimed, err error) {
	if size > d.limits.File {
		return Claimed{}, limit{ErrTooLarge, d.limits.File, "bytes a file"}
	}
	object, attempt, unused := make([]byte, 32), make([]byte, 16), make([]byte, 32)
	if err := errors.Join(d.random(object), d.random(attempt), d.random(unused)); err != nil {
		return Claimed{}, err
	}
	err = d.atPath(ctx, who, by, path, func(tx Tx, owner int64) error {
		s, err := d.putWhere(tx, who, by, path)
		if err != nil {
			return err
		}
		if err := d.hold(tx, who, by, c); err != nil {
			return err
		}
		if s.owner != owner {
			return ErrNoParent
		}
		if s.file.ID == 0 {
			if err := d.room(tx, owner, s.parent); err != nil {
				return err
			}
		}
		tx.LockUploads()
		if mine, all := tx.Uploads(who); mine >= d.limits.UploadsMember || all >= d.limits.UploadsAll {
			return limit{ErrBusy, int64(d.limits.UploadsMember), "a member, and " + strconv.Itoa(d.limits.UploadsAll) + " in all"}
		}
		held := size
		if size < 0 {
			if held, err = d.reserve(tx, owner, 0, 0); err != nil {
				return err
			}
		} else {
			q := tx.Quota()
			if q.Used+q.Reserved+size > q.Allowed {
				trash, kept := tx.Held(owner)
				return full{free: q.Allowed - q.Used - q.Reserved, trash: trash, kept: kept}
			}
			q.Reserved += size
			tx.SetQuota(q)
		}
		now := d.at()
		// A row has a ticket. This one's was told to nobody.
		row := tx.AddContent(Content{Owner: owner, By: who, Object: strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(object)),
			Format: Format, Size: held, Chunk: d.limits.Chunk, State: Pending, For: Target{Parent: s.parent, Name: s.name, File: s.file.ID},
			Ticket: unused, Device: by.Device, Session: by.Session, Begun: now})
		row.State, row.Attempt, row.Lease = Sending, attempt, now+int64(d.limits.Lease.Seconds())
		tx.SetContent(row)
		out = Claimed{Content: row.ID, Object: row.Object, Size: row.Size, Chunk: row.Chunk, Format: row.Format, Attempt: attempt}
		return nil
	})
	if err != nil {
		return Claimed{}, err
	}
	return out, nil
}

// GrowAt reserves room for an upload that did not say its size, of which size
// bytes have come, and answers how much is reserved now. Said again it changes
// nothing. When there is no room the upload goes on holding what it has: its
// sender gives it up.
func (d *Drive) GrowAt(ctx context.Context, id int64, attempt []byte, size int64) (reserved int64, err error) {
	err = d.sending(ctx, id, attempt, func(tx Tx, c Content) error {
		if c.State != Sending || c.Device == 0 {
			return ErrStopped
		}
		got, err := d.reserve(tx, c.Owner, c.Size, size)
		if err != nil {
			return err
		}
		if reserved = got; got != c.Size {
			c.Size = got
			tx.SetContent(c)
		}
		return nil
	})
	return reserved, err
}

// PutEnd is what the sender says at the end of an upload to a path.
type PutEnd struct {
	Path []string
	If   Conditions
	Size int64 // what came
}

// CommitAt is Commit of an upload to a path. When the path leads elsewhere by
// now, or a condition does not hold, or there is no right or no room, the
// content is dead and the answer says which. Without a condition the last save
// wins, and what it replaced is kept. made is whether no file was there.
func (d *Drive) CommitAt(ctx context.Context, id int64, attempt, wrapped []byte, keyGen int, end PutEnd) (out File, made bool, err error) {
	if len(wrapped) != WrappedKey || keyGen <= 0 || end.Size < 0 {
		return File{}, false, ErrBadKey
	}
	var refused error
	err = d.sending(ctx, id, attempt, func(tx Tx, c Content) error {
		refused = nil
		switch c.State {
		case Whole, Kept:
			out, made = File{ID: c.Node, Name: c.Name, Size: c.Size}, c.For.File == 0
			return nil
		case Sending:
		default:
			return ErrStopped
		}
		s, err := d.landing(tx, c, end)
		if err != nil {
			d.giveBack(tx, c)
			refused = err // the transaction is kept: the content is dead
			return nil
		}
		made = s.file.ID == 0
		out = d.whole(tx, c, end.Size, s.file, s.parent, s.name, wrapped, keyGen)
		return nil
	})
	if err == nil {
		err = refused
	}
	if err != nil {
		return File{}, false, err
	}
	return out, made, nil
}

// landing is where a content that came whole goes, or why it goes nowhere.
func (d *Drive) landing(tx Tx, c Content, end PutEnd) (spotPut, error) {
	if c.Device == 0 {
		return spotPut{}, ErrStopped
	}
	s, err := d.putWhere(tx, c.By, c.began(), end.Path)
	switch {
	case errors.Is(err, ErrNotMember):
		return s, ErrStopped
	case err != nil:
		return s, err
	case s.owner != c.Owner, s.parent != c.For.Parent, s.name != c.For.Name:
		return s, ErrNoParent // another folder has that path now
	}
	if err := d.hold(tx, c.By, c.began(), end.If); err != nil {
		return s, err
	}
	if s.file.ID == 0 {
		if err := d.room(tx, c.Owner, s.parent); err != nil {
			return s, err
		}
	}
	if end.Size > c.Size {
		if end.Size > d.limits.File {
			return s, limit{ErrTooLarge, d.limits.File, "bytes a file"}
		}
		if q := tx.Quota(); q.Used+q.Reserved-c.Size+end.Size > q.Allowed {
			return s, full{free: q.Allowed - q.Used - q.Reserved}
		}
	}
	return s, nil
}
