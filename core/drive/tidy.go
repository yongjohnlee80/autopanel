package drive

import (
	"context"
	"errors"
)

// Tidied is what one pass ended.
type Tidied struct {
	Uploads  int // uploads whose time was over
	Trashed  int // nodes purged from the trash, each with what was under it
	Replaced int // old contents of replaced files
}

// Tidy ends what the clock ends: the uploads whose time is over, then what
// has been in the trash, and the old contents that have been kept, for
// longer than either is held. The core runs it by itself, whether the drive is
// on or off. It touches no bucket: what it makes dead is owed a delete there.
//
// Each end is a transaction of its own that holds the drive and reads again
// what it ends, so what was restored or purged meanwhile is left as it is.
// One that fails is left for the next pass and keeps back none of the others.
//
// Decision: docs/decisions/drive.md#the-trash
func (d *Drive) Tidy(ctx context.Context) (out Tidied, err error) {
	out.Uploads, err = d.Expire(ctx)
	before := d.at() - int64(d.limits.Held.Seconds())
	var failed error
	past := func(list func(ctx context.Context, before, after int64, limit int) ([]int64, error)) lister {
		return func(ctx context.Context, after int64, limit int) ([]int64, error) {
			return list(ctx, before, after, limit)
		}
	}
	out.Trashed, failed = d.eachDue(ctx, past(d.store.Trashed), d.store.NodeOwner, func(tx Tx, id int64) bool {
		n, ok := tx.Node(id)
		if !ok || n.Trashed == 0 || n.Trashed > before {
			return false
		}
		d.remove(tx, n, n.Kind+", its days in the trash over")
		return true
	})
	err = errors.Join(err, failed)
	out.Replaced, failed = d.eachDue(ctx, past(d.store.Replaced), d.store.ContentOwner, func(tx Tx, id int64) bool {
		c, ok := tx.Content(id)
		if !ok || c.State != Kept || c.Kept > before {
			return false
		}
		node := c.Node
		tx.SetContent(died(c, d.at()))
		d.purged(tx, node, c.Size, 0, "an old content, its days over")
		return true
	})
	return out, errors.Join(err, failed)
}

// lister is a list of what is due, by ID after the one given, at most limit.
type lister func(ctx context.Context, after int64, limit int) ([]int64, error)

// eachDue ends what list lists, a page at a time, each in a transaction that
// holds the drive ownerOf names. It answers how many were ended: end said so,
// and the transaction was kept. One that fails is passed over, so it is met
// once a pass, and its error is answered beside the others'.
func (d *Drive) eachDue(ctx context.Context, list lister,
	ownerOf func(ctx context.Context, id int64) (int64, error),
	end func(tx Tx, id int64) bool) (ended int, failed error) {
	const page = 100
	after := int64(0)
	for {
		ids, err := list(ctx, after, page)
		if err != nil {
			return ended, errors.Join(failed, err)
		}
		for _, id := range ids {
			after = id
			owner, err := ownerOf(ctx, id)
			if err == nil && owner != 0 {
				did := false
				err = d.store.Change(ctx, owner, d.limits.Quota, func(tx Tx) error {
					did = end(tx, id)
					return nil
				})
				if err == nil && did {
					ended++
				}
			}
			if ctx.Err() != nil {
				return ended, errors.Join(failed, ctx.Err())
			}
			failed = errors.Join(failed, err)
		}
		if len(ids) < page {
			return ended, failed
		}
	}
}

// Owed are the dead contents whose objects and parts are owed a delete, by ID
// after the one given: a page of them, and whether there may be more. Whether
// a grace is over is told as it was at asOf, which is now for 0 and is
// answered. A sweep gives the first page's to every later one: what it learned
// of the bucket since then is from after each grace it is told is over.
func (d *Drive) Owed(ctx context.Context, after, asOf int64) (page []DeadContent, more bool, at int64, err error) {
	const most = 100
	if at = d.at(); asOf > 0 {
		at = min(at, asOf)
	}
	page, err = d.store.Dead(ctx, at-int64(d.limits.Grace.Seconds()), after, most)
	return page, len(page) == most, at, err
}

// Owing reports whether any content is dead: whether the bucket is owed a
// delete.
func (d *Drive) Owing(ctx context.Context) (bool, error) {
	one, err := d.store.Dead(ctx, 0, 0, 1)
	return len(one) > 0, err
}

// Unsent are those of the names, each of an unfinished upload the bucket has,
// that no content being sent owns: nobody will finish them. The names were
// listed before they are asked for, so an upload begun since is not among them.
func (d *Drive) Unsent(ctx context.Context, objects []string) ([]string, error) {
	return d.without(ctx, objects, func(state string) bool { return state == Sending })
}

// Unknown are those of the names, each of an object the bucket has, that no
// content has, in any state.
func (d *Drive) Unknown(ctx context.Context, objects []string) ([]string, error) {
	return d.without(ctx, objects, func(state string) bool { return state != "" })
}

func (d *Drive) without(ctx context.Context, objects []string, holds func(state string) bool) (out []string, err error) {
	states, err := d.store.StatesOf(ctx, objects)
	if err != nil {
		return nil, err // never "none of them": a sweep would take that for leave
	}
	for _, o := range objects {
		if !holds(states[o]) {
			out = append(out, o)
		}
	}
	return out, nil
}

// Astray are the members whose drive's figures are not what its rows add up
// to. There are none unless something is wrong.
func (d *Drive) Astray(ctx context.Context) (names []string, err error) {
	qs, err := d.store.Quotas(ctx)
	if err != nil {
		return nil, err
	}
	for _, q := range qs {
		// Read again, both at one moment: the list is older by now.
		err := d.store.View(ctx, func(r Reads) error {
			kept, ok := r.QuotaOf(q.Owner)
			sums := r.Sums(q.Owner)
			if ok && (kept.Used != sums.Used || kept.Reserved != sums.Reserved || kept.Nodes != sums.Nodes) {
				m, _ := r.Member(q.Owner)
				names = append(names, m.Name)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return names, nil
}
