package drive

import (
	"context"
	"strconv"
)

// Entry is a node as a member sees it in a list.
type Entry struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Changed int64  `json:"changed"`
	Trashed int64  `json:"trashed,omitempty"`
	// Owner is whose drive it is in, when not the caller's; AddedBy who made
	// it, when not its owner.
	Owner   string `json:"owner,omitempty"`
	AddedBy string `json:"added_by,omitempty"`
	// Mine: the caller owns it. Write: the caller may put things into it (a
	// folder) or replace it (a file).
	Mine  bool `json:"mine"`
	Write bool `json:"write"`
}

// Crumb is one folder of the way down to a listed folder.
type Crumb struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Listing is one page of a list.
type Listing struct {
	// Path is the way down to the folder listed, the folder last; empty for
	// the root, the trash and what is shared with the caller. For a folder
	// of another member's drive it starts at the folder that was shared: the
	// folders above it are not the caller's to know.
	Path  []Crumb `json:"path"`
	Nodes []Entry `json:"nodes"`
	// Next continues the list when it is not empty.
	Next string `json:"next,omitempty"`
}

// What a list is of.
const (
	ListFolder = ""       // a folder's nodes (folder 0: the root of the caller's drive)
	ListTrash  = "trash"  // what the caller put in the trash
	ListShared = "shared" // what other members shared with the caller
)

// entry is a node at a place, as who sees it.
func entry(r Reads, who int64, at Place) Entry {
	n := at.node()
	e := Entry{ID: n.ID, Kind: n.Kind, Name: n.Name, Size: n.Size, Changed: n.Changed, Trashed: n.Trashed,
		Mine: who == n.Owner, Write: May(who, ActAdd, at) && !at.InTrash()}
	if !e.Mine {
		m, _ := r.Member(n.Owner)
		e.Owner = m.Name
	}
	if n.AddedBy != 0 && n.AddedBy != n.Owner {
		m, _ := r.Member(n.AddedBy)
		e.AddedBy = m.Name
	}
	return e
}

// List answers one page of a folder who may read, of who's trash, or of what
// is shared with who. after is the Next of the page before.
func (d *Drive) List(ctx context.Context, who int64, of string, folder int64, after string) (out Listing, err error) {
	out = Listing{Path: []Crumb{}, Nodes: []Entry{}}
	err = d.view(ctx, who, func(r Reads) error {
		switch of {
		case ListTrash, ListShared:
			from, _ := strconv.ParseInt(after, 10, 64)
			nodes := r.Trash(who, from, d.limits.Page)
			if of == ListShared {
				nodes = r.SharedWith(who, from, d.limits.Page)
			}
			for _, n := range nodes {
				at, ok := placeOf(r, who, n.ID)
				if ok && May(who, ActRead, at) { // a share gives nothing in the trash
					out.Nodes = append(out.Nodes, entry(r, who, at))
				}
			}
			if len(nodes) == d.limits.Page {
				out.Next = strconv.FormatInt(nodes[len(nodes)-1].ID, 10)
			}
			return nil
		case ListFolder:
		default:
			return ErrNotFound
		}
		at := Place{Owner: who}
		if folder != 0 {
			var err error
			at, err = find(r, who, folder)
			switch {
			case err != nil:
				return err
			case !at.node().IsFolder():
				return ErrNotAFolder
			case at.InTrash():
				return ErrTrashed
			}
			out.Path = crumbs(who, at)
		}
		nodes := r.Children(at.Owner, folder, after, d.limits.Page)
		var held map[int64]bool
		if who != at.Owner {
			held = r.SharesOf(who, nodes)
		}
		for _, n := range nodes {
			under := Place{Owner: at.Owner, Chain: append(at.Chain[:len(at.Chain):len(at.Chain)], n), Shared: map[int64]bool{}}
			for id, write := range at.Shared {
				under.Shared[id] = write
			}
			if write, ok := held[n.ID]; ok {
				under.Shared[n.ID] = write
			}
			out.Nodes = append(out.Nodes, entry(r, who, under))
		}
		if len(nodes) == d.limits.Page {
			out.Next = Fold(nodes[len(nodes)-1].Name)
		}
		return nil
	})
	return out, err
}

// crumbs is the way down to a place as who may know it: all of it in who's
// own drive, and from the first folder shared with who in another's.
func crumbs(who int64, at Place) []Crumb {
	out := []Crumb{}
	seen := who == at.Owner
	for _, n := range at.Chain {
		if _, shared := at.Shared[n.ID]; shared {
			seen = true
		}
		if seen {
			out = append(out, Crumb{ID: n.ID, Name: n.Name})
		}
	}
	return out
}

// THE ADMINISTRATOR'S PART — an administrator sets a member's quota, sees
// each drive's size, and removes a member's drive whole. None of it reads a
// name or a file. The role is checked by the verb's area, as every
// administrative verb's is.

// memberID is the member of that name, enabled or not.
func (d *Drive) memberID(ctx context.Context, name string) (id int64, err error) {
	err = d.store.View(ctx, func(r Reads) error {
		m, ok := r.MemberNamed(name)
		if !ok {
			return ErrNoMember
		}
		id = m.ID
		return nil
	})
	return id, err
}

// Figures are a drive's figures twice: as its row keeps them, and as its
// contents and nodes add up to. They differ only when something is wrong,
// which the host's checks report.
func (d *Drive) Figures(ctx context.Context, owner int64) (kept, counted Quota, err error) {
	err = d.store.View(ctx, func(r Reads) error {
		kept, _ = r.QuotaOf(owner)
		counted = r.Sums(owner)
		counted.Allowed = kept.Allowed
		return nil
	})
	return kept, counted, err
}

// Usages are every drive's figures.
func (d *Drive) Usages(ctx context.Context) ([]Usage, error) {
	qs, err := d.store.Quotas(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Usage, 0, len(qs))
	err = d.store.View(ctx, func(r Reads) error {
		for _, q := range qs {
			m, _ := r.Member(q.Owner)
			trash, kept := r.Held(q.Owner)
			out = append(out, Usage{Member: m.Name, Allowed: q.Allowed, Used: q.Used, Reserved: q.Reserved, Trash: trash, Kept: kept, Nodes: q.Nodes})
		}
		return nil
	})
	return out, err
}

// SetQuota sets what a member's drive may hold. A figure below what the
// drive holds is refused: used plus reserved is never above allowed.
func (d *Drive) SetQuota(ctx context.Context, who int64, member string, allowed int64) (out Usage, err error) {
	owner, err := d.memberID(ctx, member)
	if err != nil {
		return Usage{}, err
	}
	err = d.change(ctx, who, owner, func(tx Tx) error {
		q := tx.Quota()
		if allowed < q.Used+q.Reserved {
			return limit{ErrQuotaInUse, q.Used + q.Reserved, "bytes are held or reserved"}
		}
		q.Allowed = allowed
		tx.SetQuota(q)
		tx.Audit("drive.quota.set", "user "+member, strconv.FormatInt(allowed, 10)+" bytes")
		out = Usage{Member: member, Allowed: q.Allowed, Used: q.Used, Reserved: q.Reserved, Nodes: q.Nodes}
		return nil
	})
	return out, err
}

// RemoveDrive removes a member's drive whole: every folder, file and share
// of it. Every content of it becomes dead in this transaction, so its keys
// are erased here and an upload under way is refused at its next word; the
// objects are removed from the bucket after.
func (d *Drive) RemoveDrive(ctx context.Context, who int64, member string) error {
	owner, err := d.memberID(ctx, member)
	if err != nil {
		return err
	}
	return d.change(ctx, who, owner, func(tx Tx) error {
		tx.DeadenDrive(d.at())
		tx.RemoveNodes()
		q := tx.Quota()
		q.Used, q.Reserved, q.Nodes = 0, 0, 0
		tx.SetQuota(q)
		tx.Audit("drive.remove", "user "+member, "")
		return nil
	})
}
