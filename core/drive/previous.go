package drive

import (
	"context"
	"strconv"
	"strings"
)

// WHAT A FILE HELD BEFORE — the contents a file had before it was replaced are
// kept for the trash's days, a hundred of them at most, and its owner can bring
// one back. They are the owner's alone, in a shared folder too: a share gives a
// member what a file holds from now on, and what it held before was never shown
// to them.
//
// Decision: docs/decisions/drive.md#earlier-versions

// Previous is a content a file had.
type Previous struct {
	Content int64  `json:"content"`
	Size    int64  `json:"size"`
	Kept    int64  `json:"kept"` // when it was replaced
	By      string `json:"by"`   // who uploaded it; "" when that member is gone
}

// PreviousPage is a page of them, the latest first.
type PreviousPage struct {
	Versions []Previous `json:"versions"`
	Next     string     `json:"next,omitempty"`
}

// versionsPage is how many a page holds.
const versionsPage = 100

// keptAfter is the time at or before which a kept content's days are over: the
// pass's rule (Tidy). One that it has not come to yet is not there any more.
func (d *Drive) keptAfter() int64 { return d.at() - int64(d.limits.Held.Seconds()) }

// versioned is the file id as its owner may ask about what it held.
func versioned(who int64, at Place) error {
	switch {
	case !May(who, ActOwn, at):
		return ErrNotYours
	case at.node().IsFolder():
		return ErrNotFound
	case at.InTrash():
		return ErrTrashed
	}
	return nil
}

// Previous lists what the file id held, after the place a page before ended at.
func (d *Drive) Previous(ctx context.Context, who, id int64, after string) (out PreviousPage, err error) {
	from, last, ok := cursor(after)
	if !ok {
		return PreviousPage{}, ErrNotFound
	}
	err = d.view(ctx, who, func(r Reads) error {
		out = PreviousPage{Versions: []Previous{}}
		at, err := find(r, who, id)
		if err == nil {
			err = versioned(who, at)
		}
		if err != nil {
			return err
		}
		kept := r.Previous(id, d.keptAfter(), from, last, versionsPage+1)
		more := len(kept) > versionsPage
		if more {
			kept = kept[:versionsPage]
		}
		for _, c := range kept {
			by, _ := r.Member(c.By)
			out.Versions = append(out.Versions, Previous{Content: c.ID, Size: c.Size, Kept: c.Kept, By: by.Name})
		}
		if more {
			c := kept[len(kept)-1]
			out.Next = strconv.FormatInt(c.Kept, 10) + "." + strconv.FormatInt(c.ID, 10)
		}
		return nil
	})
	return out, err
}

// cursor reads the place a page ended at; "" is before the first.
func cursor(after string) (kept, id int64, ok bool) {
	if after == "" {
		return 0, 0, true
	}
	a, b, found := strings.Cut(after, ".")
	kept, errA := strconv.ParseInt(a, 10, 64)
	id, errB := strconv.ParseInt(b, 10, 64)
	return kept, id, found && errA == nil && errB == nil && kept > 0 && id > 0
}

// RestorePrevious gives the file id a content it had. The one it has now is
// kept from now on, so this is undone the same way. No byte moves in the
// bucket, and what the drive uses stays the same sum.
func (d *Drive) RestorePrevious(ctx context.Context, who, id, content int64) (out Entry, err error) {
	err = d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		if err := versioned(who, at); err != nil {
			return err
		}
		was, ok := tx.Content(content)
		if !ok || was.State != Kept || was.Node != id || was.Kept <= d.keptAfter() {
			return ErrNotFound
		}
		now, ok := tx.Content(at.node().Content)
		if !ok {
			return ErrNotFound
		}
		// The one it has first: a file has one whole content.
		now.State, now.Kept = Kept, d.at()
		tx.SetContent(now)
		was.State, was.Kept = Whole, 0
		tx.SetContent(was)
		n := at.node()
		n.Changed = d.at()
		tx.SetNode(n)
		if at, err = find(tx, who, id); err != nil {
			return err
		}
		out = entry(tx, who, at)
		return nil
	})
	return out, err
}

// trimmed makes dead what a file holds beyond its hundred, the oldest first,
// and gives its bytes back. It runs in the transaction that replaced one, and
// writes nothing in the audit log: it is no act of a member's, and a client that
// saves every few seconds would fill the log with it.
func (d *Drive) trimmed(tx Tx, node int64) {
	over := tx.PreviousOver(node, d.limits.Previous)
	if len(over) == 0 {
		return
	}
	freed := int64(0)
	for _, c := range over {
		freed += c.Size
		tx.SetContent(died(c, d.at()))
	}
	q := tx.Quota()
	q.Used -= freed
	tx.SetQuota(q)
}
