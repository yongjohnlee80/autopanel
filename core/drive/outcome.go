package drive

import "context"

// WHAT BECAME OF AN UPLOAD — an upload's answer can be lost on its way. The one
// who began it asks by its ticket, whose hash stays on its row to the end, and
// is told for certain. A list of the folder would prove nothing: the file can
// have taken another name, or been renamed, replaced or removed since.
//
// Decision: docs/decisions/drive.md#what-became-of-an-upload

// The outcomes.
const (
	OutcomeWaiting = "waiting"  // its ticket can still be used
	OutcomeSending = "sending"  // its sender is alive, or was a moment ago
	OutcomeKept    = "kept"     // it was committed
	OutcomeNot     = "not_kept" // it was not, and never will be
)

// Where a content that was kept is now.
const (
	NowFile     = "file"     // it is its file's
	NowTrash    = "trash"    // and the file is in the trash
	NowReplaced = "replaced" // a newer one took its place, and it is an earlier version
	NowRemoved  = "removed"  // it was purged
)

// Outcome is what became of an upload. ID and Name are the file's as it is now,
// and Now where the content is, only while its member may read that file: a
// share can be gone. Then the outcome is told alone.
type Outcome struct {
	State string `json:"state"`
	Now   string `json:"now,omitempty"`
	ID    int64  `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
}

// Outcome answers what became of the upload of a ticket, to the member who
// began it, from any session of theirs. No row is ErrNotFound, which is not
// "not kept": a row goes a while after its content is dead.
func (d *Drive) Outcome(ctx context.Context, who int64, ticket string) (Outcome, error) {
	hash := TicketHash(ticket)
	out, late, err := d.outcome(ctx, who, hash)
	if err != nil || late == 0 {
		return out, err
	}
	// Its sender's time is over, and only the expiry says that it is dead: a
	// commit that is on its way may still be first.
	if err := d.end(ctx, late); err != nil {
		return Outcome{}, err
	}
	out, _, err = d.outcome(ctx, who, hash)
	return out, err
}

// Cancel ends the upload of a ticket that no sender has claimed, and answers
// what became of it. Its bytes may still be on their way: a claim that comes
// after this is refused, so "not kept" is for good, and the place and the room it
// held are free at once. One that has a sender, or is over, is left as it is: the
// sender learns from its browser that it is gone.
func (d *Drive) Cancel(ctx context.Context, who int64, ticket string) (Outcome, error) {
	hash := TicketHash(ticket)
	owner, err := d.store.TicketOwner(ctx, hash)
	if err != nil {
		return Outcome{}, err
	}
	if owner != 0 {
		err := d.change(ctx, who, owner, func(tx Tx) error {
			if c, ok := tx.ContentByTicket(hash); ok && c.By == who && c.State == Pending {
				d.giveBack(tx, c)
			}
			return nil
		})
		if err != nil {
			return Outcome{}, err
		}
	}
	return d.Outcome(ctx, who, ticket)
}

// outcome reads it at one moment. late is the content of a sender whose time is
// over.
func (d *Drive) outcome(ctx context.Context, who int64, hash []byte) (out Outcome, late int64, err error) {
	err = d.view(ctx, who, func(r Reads) error {
		out, late = Outcome{}, 0
		c, ok := r.ContentByTicket(hash)
		if !ok || c.By != who {
			return ErrNotFound
		}
		switch c.State {
		case Pending:
			// Claim refuses it by the same two looks, for good: a ticket's time does
			// not come back, nor does a session that is over.
			out.State = OutcomeWaiting
			if _, stands := d.stands(r, who, c.began()); !stands || d.due(c, d.at()) {
				out.State = OutcomeNot
			}
		case Sending:
			out.State = OutcomeSending
			if d.due(c, d.at()) {
				late = c.ID
			}
		case Dead:
			out.State = OutcomeNot
			if c.Whole != 0 {
				out.State, out.Now = OutcomeKept, NowRemoved
			}
		default:
			out.State = OutcomeKept
			at, ok := placeOf(r, who, c.Node)
			if !ok || !May(who, ActRead, at) {
				return nil
			}
			out.ID, out.Name, out.Now = at.node().ID, at.node().Name, NowFile
			switch {
			case c.State == Kept:
				out.Now = NowReplaced
			case at.InTrash():
				out.Now = NowTrash
			}
		}
		return nil
	})
	return out, late, err
}

// end makes the content id dead when its time is over, as Expire does.
func (d *Drive) end(ctx context.Context, id int64) error {
	owner, err := d.store.ContentOwner(ctx, id)
	if err != nil || owner == 0 {
		return err
	}
	return d.store.Change(ctx, owner, d.limits.Quota, func(tx Tx) error {
		if c, ok := tx.Content(id); ok && d.due(c, d.at()) {
			d.giveBack(tx, c)
		}
		return nil
	})
}
