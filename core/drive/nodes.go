package drive

import (
	"context"
	"crypto/rand"
	"strconv"
	"time"
)

// Drive is the drive's rules over a store.
type Drive struct {
	store  Store
	limits Limits
	now    func() time.Time
	random func(b []byte) error
	// live reports whether a session is still one at a time: the browser
	// login's own rule for a session of the application host.
	live func(s Session, at time.Time) bool
}

// New is the drive over store, within limits. live is the browser login's
// rule for a session's life.
func New(store Store, limits Limits, live func(s Session, at time.Time) bool) *Drive {
	return &Drive{store: store, limits: limits, now: time.Now, live: live,
		random: func(b []byte) error { _, err := rand.Read(b); return err }}
}

// Limits are the bounds the drive keeps.
func (d *Drive) Limits() Limits { return d.limits }

func (d *Drive) at() int64 { return d.now().Unix() }

// active reports whether who is a member, enabled as the transaction sees it.
func active(r Reads, who int64) bool {
	m, ok := r.Member(who)
	return ok && !m.Disabled
}

// placeOf is where a node is now, with the shares who holds along the way.
func placeOf(r Reads, who, id int64) (Place, bool) {
	chain := r.Chain(id)
	if len(chain) == 0 {
		return Place{}, false
	}
	p := Place{Owner: chain[0].Owner, Chain: chain}
	if who != p.Owner {
		p.Shared = r.SharesOf(who, chain)
	}
	return p, true
}

func (p Place) node() Node { return p.Chain[len(p.Chain)-1] }

// find is a node where it is, as who may know of it. A node that is not
// there and one who may not read are the same answer.
func find(r Reads, who, id int64) (Place, error) {
	p, ok := placeOf(r, who, id)
	if !ok || !May(who, ActRead, p) {
		return Place{}, ErrNotFound
	}
	return p, nil
}

// into is the folder (0: the root of owner's drive) as a place who may put
// something into.
func into(r Reads, who, owner, folder int64) (Place, error) {
	if folder == 0 {
		at := Place{Owner: owner}
		if !May(who, ActAdd, at) {
			return Place{}, ErrNotFound
		}
		return at, nil
	}
	at, err := find(r, who, folder)
	switch {
	case err != nil:
		return Place{}, err
	case !at.node().IsFolder():
		return Place{}, ErrNotAFolder
	case at.InTrash():
		return Place{}, ErrTrashed
	case !May(who, ActAdd, at):
		return Place{}, ErrNotYours
	}
	return at, nil
}

// room reports whether a folder and its drive can hold one node more.
func (d *Drive) room(tx Tx, owner, folder int64) error {
	switch {
	case tx.Count(owner, folder) >= d.limits.FolderNodes:
		return limit{ErrFolderFull, int64(d.limits.FolderNodes), "folders and files in a folder"}
	case tx.Quota().Nodes >= d.limits.DriveNodes:
		return limit{ErrTooManyNodes, d.limits.DriveNodes, "folders and files in a drive"}
	}
	return nil
}

// ownerOf is the drive a node is in: which drive a change must hold.
func (d *Drive) ownerOf(ctx context.Context, node int64) (int64, error) {
	owner, err := d.store.NodeOwner(ctx, node)
	if err == nil && owner == 0 {
		err = ErrNotFound
	}
	return owner, err
}

// change runs fn holding owner's drive, for a member found enabled inside
// the transaction: a member disabled before it got the drive changes nothing.
func (d *Drive) change(ctx context.Context, who, owner int64, fn func(tx Tx) error) error {
	return d.store.Change(ctx, owner, d.limits.Quota, func(tx Tx) error {
		if !active(tx, who) {
			return ErrNotMember
		}
		return fn(tx)
	})
}

// view runs fn over one moment of the store, for a member found enabled in it.
func (d *Drive) view(ctx context.Context, who int64, fn func(r Reads) error) error {
	return d.store.View(ctx, func(r Reads) error {
		if !active(r, who) {
			return ErrNotMember
		}
		return fn(r)
	})
}

// onNode runs fn holding the drive a node is in, with the node as who may
// know of it.
func (d *Drive) onNode(ctx context.Context, who, id int64, fn func(tx Tx, at Place) error) error {
	owner, err := d.ownerOf(ctx, id)
	if err != nil {
		return err
	}
	return d.change(ctx, who, owner, func(tx Tx) error {
		at, err := find(tx, who, id)
		if err != nil {
			return err
		}
		return fn(tx, at)
	})
}

// AddFolder makes a folder in a folder (0: the root of who's own drive) that
// who may put things into. In a shared folder it is the folder owner's.
func (d *Drive) AddFolder(ctx context.Context, who, folder int64, name string) (out Node, err error) {
	owner := who
	if folder != 0 {
		if owner, err = d.ownerOf(ctx, folder); err != nil {
			return Node{}, err
		}
	}
	err = d.change(ctx, who, owner, func(tx Tx) error {
		at, err := into(tx, who, owner, folder)
		switch {
		case err != nil:
			return err
		case !ValidName(name):
			return ErrBadName
		case len(at.Chain) >= d.limits.Depth:
			return limit{ErrTooDeep, int64(d.limits.Depth), "folders deep"}
		}
		if err := d.room(tx, owner, folder); err != nil {
			return err
		}
		now := d.at()
		made, taken := tx.AddNode(Node{Owner: owner, Parent: folder, Kind: KindFolder, Name: name, AddedBy: who, Created: now, Changed: now})
		if taken {
			return ErrNameTaken
		}
		q := tx.Quota()
		q.Nodes++
		tx.SetQuota(q)
		out = made
		return nil
	})
	return out, err
}

// Rename gives a node another name: its owner, or a writer of a folder it
// is under.
func (d *Drive) Rename(ctx context.Context, who, id int64, name string) (out Node, err error) {
	err = d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		switch {
		case at.InTrash():
			return ErrTrashed
		case !May(who, ActRename, at):
			return ErrNotYours
		case !ValidName(name):
			return ErrBadName
		}
		out = at.node()
		if out.Name == name {
			return nil
		}
		out.Name, out.Changed = name, d.at()
		if tx.SetNode(out) {
			return ErrNameTaken
		}
		return nil
	})
	return out, err
}

// Move puts a node into another folder of the same drive (0: its root). Its
// owner moves it anywhere; a writer only within a folder they were given.
func (d *Drive) Move(ctx context.Context, who, id, to int64) (out Node, err error) {
	err = d.onNode(ctx, who, id, func(tx Tx, from Place) error {
		if from.InTrash() {
			return ErrTrashed
		}
		dest := Place{Owner: from.Owner}
		if to != 0 {
			var err error
			dest, err = find(tx, who, to)
			switch {
			case err != nil:
				return err
			case dest.Owner != from.Owner:
				return ErrOtherDrive
			case !dest.node().IsFolder():
				return ErrNotAFolder
			case dest.InTrash():
				return ErrTrashed
			}
		}
		if !MayMove(who, from, dest) {
			return ErrNotYours
		}
		for _, above := range dest.Chain {
			if above.ID == id {
				return ErrCycle
			}
		}
		out = from.node()
		if out.Parent == to {
			return nil
		}
		switch {
		case len(dest.Chain)+tx.Height(id) > d.limits.Depth:
			return limit{ErrTooDeep, int64(d.limits.Depth), "folders deep"}
		case tx.Count(from.Owner, to) >= d.limits.FolderNodes:
			return limit{ErrFolderFull, int64(d.limits.FolderNodes), "folders and files in a folder"}
		}
		out.Parent, out.Changed = to, d.at()
		if tx.SetNode(out) {
			return ErrNameTaken
		}
		return nil
	})
	return out, err
}

// Trash puts a node in the trash, with what is under it: its owner only.
// It still counts against the quota, and its name is free again.
func (d *Drive) Trash(ctx context.Context, who, id int64) error {
	return d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		switch {
		case !May(who, ActOwn, at):
			return ErrNotYours
		case at.InTrash():
			return ErrTrashed
		}
		n := at.node()
		n.Trashed, n.Changed = d.at(), d.at()
		tx.SetNode(n)
		return nil
	})
}

// Restore takes a node out of the trash, back into the folder it was in.
func (d *Drive) Restore(ctx context.Context, who, id int64) (out Node, err error) {
	err = d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		out = at.node()
		above := Place{Owner: at.Owner, Chain: at.Chain[:len(at.Chain)-1]}
		switch {
		case !May(who, ActOwn, at):
			return ErrNotYours
		case above.InTrash():
			return ErrFolderTrashed
		case out.Trashed == 0:
			return ErrNotTrashed
		case tx.Count(at.Owner, out.Parent) >= d.limits.FolderNodes:
			return limit{ErrFolderFull, int64(d.limits.FolderNodes), "folders and files in a folder"}
		}
		out.Trashed, out.Changed = 0, d.at()
		if tx.SetNode(out) {
			return ErrNameTaken
		}
		return nil
	})
	return out, err
}

// Purge removes a node that is in the trash for good, with what is under it:
// its owner only. Each file's contents become dead in this transaction, which
// erases their keys and gives their bytes back; their objects are removed
// from the bucket after.
//
// With old, nothing is removed but the contents files had before they were
// replaced: the node's own (id 0: the whole drive's), in the trash or not.
//
// Decision: docs/decisions/drive.md#the-trash
func (d *Drive) Purge(ctx context.Context, who, id int64, old bool) error {
	if id == 0 {
		if !old {
			return ErrNotFound
		}
		return d.change(ctx, who, who, func(tx Tx) error {
			d.purged(tx, 0, tx.Deaden(0, true, d.at()), 0, "old contents")
			return nil
		})
	}
	return d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		switch {
		case !May(who, ActOwn, at):
			return ErrNotYours
		case old:
			d.purged(tx, id, tx.Deaden(id, true, d.at()), 0, "old contents")
			return nil
		case !at.InTrash():
			return ErrNotTrashed
		}
		d.remove(tx, at.node(), at.node().Kind)
		return nil
	})
}

// remove takes a node out of the store with what is under it: its files'
// contents become dead, and their bytes are given back.
func (d *Drive) remove(tx Tx, n Node, what string) {
	nodes := tx.Under(n.ID)
	freed := tx.Deaden(n.ID, false, d.at())
	tx.RemoveNode(n.ID)
	d.purged(tx, n.ID, freed, nodes, what)
}

// purged gives back what a purge freed, and records it: the node's number,
// never its name.
func (d *Drive) purged(tx Tx, id, freed, nodes int64, what string) {
	q := tx.Quota()
	q.Used -= freed
	q.Nodes -= nodes
	tx.SetQuota(q)
	tx.Audit("drive.node.purge", "node "+strconv.FormatInt(id, 10)+" of user "+strconv.FormatInt(q.Owner, 10),
		what+": "+strconv.FormatInt(freed, 10)+" bytes")
}

// The ways a node is shared.
const (
	AccessNone  = "none"
	AccessRead  = "read"
	AccessWrite = "write"
)

// SetShare shares a node of who's with a named, enabled member, to read or to
// change, or ends that share. A folder's share covers what is under it.
func (d *Drive) SetShare(ctx context.Context, who, id int64, member, access string) error {
	return d.onNode(ctx, who, id, func(tx Tx, at Place) error {
		m, ok := tx.MemberNamed(member)
		held := false
		var shares []Share
		if ok && May(who, ActOwn, at) {
			shares = tx.Shares(id)
			for _, s := range shares {
				held = held || s.Member == m.ID
			}
		}
		switch {
		case !May(who, ActOwn, at):
			return ErrNotYours
		case at.InTrash():
			return ErrTrashed
		case access != AccessNone && access != AccessRead && access != AccessWrite:
			return ErrBadShare
		case !ok, m.Disabled && !(held && access == AccessNone): // a share that is there can always be ended
			return ErrNoMember
		case m.ID == at.Owner:
			return ErrBadShare
		}
		if access == AccessNone {
			tx.RemoveShare(id, m.ID)
		} else {
			if !held && len(shares) >= d.limits.Shares {
				return limit{ErrTooManyShares, int64(d.limits.Shares), "members a folder or a file"}
			}
			tx.SetShare(Share{Node: id, Member: m.ID, Write: access == AccessWrite})
		}
		tx.Audit("drive.share.set", "node "+strconv.FormatInt(id, 10)+" of user "+strconv.FormatInt(at.Owner, 10), "member "+m.Name+": "+access)
		return nil
	})
}

// Shared is one member a node is shared with.
type Shared struct {
	Member string `json:"member"`
	Access string `json:"access"`
}

// Shares are the members a node of who's is shared with.
func (d *Drive) Shares(ctx context.Context, who, id int64) (out []Shared, err error) {
	out = []Shared{}
	err = d.view(ctx, who, func(r Reads) error {
		at, err := find(r, who, id)
		switch {
		case err != nil:
			return err
		case !May(who, ActOwn, at):
			return ErrNotYours
		}
		for _, s := range r.Shares(id) {
			m, _ := r.Member(s.Member)
			access := AccessRead
			if s.Write {
				access = AccessWrite
			}
			out = append(out, Shared{Member: m.Name, Access: access})
		}
		return nil
	})
	return out, err
}

// Usage is a drive's figures, in bytes: what it may hold, what it holds, what
// uploads under way have reserved, and what its owner could purge.
type Usage struct {
	Member   string `json:"member,omitempty"`
	Allowed  int64  `json:"allowed"`
	Used     int64  `json:"used"`
	Reserved int64  `json:"reserved"`
	Trash    int64  `json:"trash"`
	Kept     int64  `json:"kept"`
	Nodes    int64  `json:"nodes"`
}

// QuotaOf is who's own drive's figures.
func (d *Drive) QuotaOf(ctx context.Context, who int64) (out Usage, err error) {
	err = d.view(ctx, who, func(r Reads) error {
		q, ok := r.QuotaOf(who)
		if !ok {
			q = Quota{Allowed: d.limits.Quota}
		}
		trash, kept := r.Held(who)
		out = Usage{Allowed: q.Allowed, Used: q.Used, Reserved: q.Reserved, Trash: trash, Kept: kept, Nodes: q.Nodes}
		return nil
	})
	return out, err
}
