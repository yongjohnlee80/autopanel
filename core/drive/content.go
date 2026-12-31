package drive

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// THE LIFE OF A CONTENT — a content is one upload. The store holds its
// state, and nothing else does. Every step here is one transaction, holding
// the drive, that moves a content from one named state to another or is
// refused. So a step that is repeated, comes late or races another has one
// answer, and the bytes it counts move once.
//
//	begin    none to pending         the browser, a verb
//	claim    pending to sending      the drive's process, with the ticket, once
//	renew    sending to sending      the drive's process, while bytes move
//	commit   sending to whole        the drive's process, with the wrapped key;
//	         or to dead when there is no place left to put the file
//	abort    sending to dead         the drive's process
//	expire   pending or sending to dead: not claimed in time, the lease run out, or too old
//	purge    whole or kept to dead   the owner (nodes.go), or its days are over (tidy.go)
//	gone     dead to no row          the drive's process, after the grace
//
// A content's bytes are counted by its state and move only when its state
// does: reserved is the pending and sending contents' sizes, used the whole
// and kept ones'.
//
// Decision: docs/decisions/drive.md#the-life-of-a-content

// same reports whether two secrets are equal, in the same time whatever
// differs.
func same(a, b []byte) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare(a, b) == 1
}

// TicketHash is what the store keeps of a ticket.
func TicketHash(ticket string) []byte {
	sum := sha256.Sum256([]byte(ticket))
	return sum[:]
}

// died is c made dead at a time: nothing may read it, its key is erased, it
// counts against no drive, and its object is owed a delete.
func died(c Content, at int64) Content {
	c.State, c.Owner, c.Node, c.Name, c.Key, c.Died = Dead, 0, 0, "", nil, at
	return c
}

// Upload is what an upload asks for: a file of a name in a folder, or a new
// content for a file that is there.
type Upload struct {
	Folder  int64 // the folder it goes into; 0: the root of the caller's drive
	Name    string
	Replace bool  // put it in the place of the file of that name, when there is one
	File    int64 // instead of a folder and a name: the file whose content it replaces
	Number  bool  // when the name is taken, take the next free one: "report (2).pdf"
	Size    int64 // its bytes, exactly
}

// Begin asks for an upload and answers its ticket: good once, in the
// session that asked, for as long as a ticket may wait. Nothing exists yet
// but a reservation of the file's size.
func (d *Drive) Begin(ctx context.Context, who int64, session []byte, ask Upload) (ticket string, err error) {
	if ask.Size < 0 || ask.Size > d.limits.File {
		return "", limit{ErrTooLarge, d.limits.File, "bytes a file"}
	}
	owner, named := who, ask.File
	if named == 0 {
		named = ask.Folder
	}
	if named != 0 {
		if owner, err = d.ownerOf(ctx, named); err != nil {
			return "", err
		}
	}
	secret, object := make([]byte, 32), make([]byte, 32)
	if err := errors.Join(d.random(secret), d.random(object)); err != nil {
		return "", err
	}
	ticket = base64.RawURLEncoding.EncodeToString(secret)
	err = d.change(ctx, who, owner, func(tx Tx) error {
		if _, ok := d.stands(tx, who, Credential{Session: session}); !ok {
			return ErrNotMember
		}
		target, err := d.asked(tx, who, owner, ask)
		if err != nil {
			return err
		}
		q := tx.Quota()
		if q.Used+q.Reserved+ask.Size > q.Allowed {
			trash, kept := tx.Held(owner)
			return full{free: q.Allowed - q.Used - q.Reserved, trash: trash, kept: kept}
		}
		tx.LockUploads()
		if mine, all := tx.Uploads(who); mine >= d.limits.UploadsMember || all >= d.limits.UploadsAll {
			return limit{ErrBusy, int64(d.limits.UploadsMember), "a member, and " + strconv.Itoa(d.limits.UploadsAll) + " in all"}
		}
		tx.AddContent(Content{Owner: owner, By: who, Object: strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(object)),
			Format: Format, Size: ask.Size, Chunk: d.limits.Chunk, State: Pending, For: target,
			Ticket: TicketHash(ticket), Session: session, Begun: d.at()})
		q.Reserved += ask.Size
		tx.SetQuota(q)
		return nil
	})
	if err != nil {
		return "", err
	}
	return ticket, nil
}

// asked is where an upload asks to go, checked as things are at its begin:
// the caller may write there, and the name is free, or it is a file's and the
// caller asked to replace it, or to have another name.
func (d *Drive) asked(tx Tx, who, owner int64, ask Upload) (Target, error) {
	if ask.File != 0 {
		at, err := find(tx, who, ask.File)
		switch {
		case err != nil:
			return Target{}, err
		case at.node().IsFolder():
			return Target{}, ErrNotFound
		case at.InTrash():
			return Target{}, ErrTrashed
		case !May(who, ActAdd, at):
			return Target{}, ErrNotYours
		}
		return Target{Parent: at.node().Parent, Name: at.node().Name, File: ask.File}, nil
	}
	if _, err := into(tx, who, owner, ask.Folder); err != nil {
		return Target{}, err
	}
	if !ValidName(ask.Name) {
		return Target{}, ErrBadName
	}
	there, taken := tx.Child(owner, ask.Folder, Fold(ask.Name))
	switch {
	case !taken:
		return Target{Parent: ask.Folder, Name: ask.Name}, d.room(tx, owner, ask.Folder)
	case ask.Number:
		// The commit takes the number, as for a name that is taken meanwhile. Here
		// it is only found that there is one.
		if _, free := FreeName(ask.Name, func(fold string) bool { _, is := tx.Child(owner, ask.Folder, fold); return is }); !free {
			return Target{}, ErrNameTaken
		}
		return Target{Parent: ask.Folder, Name: ask.Name}, d.room(tx, owner, ask.Folder)
	case !ask.Replace || there.IsFolder():
		return Target{}, ErrNameTaken
	}
	return Target{Parent: ask.Folder, Name: ask.Name, File: there.ID}, nil
}

// Claimed is what its one sender is told of a content.
type Claimed struct {
	Content int64
	Object  string // the bucket's key to write
	Size    int64
	Chunk   int
	Format  int
	Attempt []byte // every later word about the content carries it
}

// Claim gives a ticket's content to its one sender. who and session are the
// member and the session of the request that carries the ticket, as the core
// itself found them. Of two requests with one ticket, one claims it; the
// ticket is then spent.
func (d *Drive) Claim(ctx context.Context, ticket string, who int64, session []byte) (out Claimed, err error) {
	hash := TicketHash(ticket)
	owner, err := d.store.TicketOwner(ctx, hash)
	if err == nil && owner == 0 {
		err = ErrNoUpload
	}
	attempt := make([]byte, 16)
	if err = errors.Join(err, d.random(attempt)); err != nil {
		return Claimed{}, err
	}
	err = d.store.Change(ctx, owner, d.limits.Quota, func(tx Tx) error {
		c, ok := tx.ContentByTicket(hash)
		now := d.at()
		if !ok || c.State != Pending || now-c.Begun > int64(d.limits.Ticket.Seconds()) ||
			c.By != who || len(session) == 0 || !same(c.Session, session) {
			return ErrNoUpload
		}
		if _, ok := d.stands(tx, who, c.began()); !ok {
			return ErrNoUpload
		}
		c.State, c.Attempt, c.Lease = Sending, attempt, now+int64(d.limits.Lease.Seconds())
		tx.SetContent(c)
		out = Claimed{Content: c.ID, Object: c.Object, Size: c.Size, Chunk: c.Chunk, Format: c.Format, Attempt: attempt}
		return nil
	})
	return out, err
}

// sending runs fn holding the drive of a content that is being sent by the
// holder of attempt. A word about any other content is refused the same way.
func (d *Drive) sending(ctx context.Context, id int64, attempt []byte, fn func(tx Tx, c Content) error) error {
	owner, err := d.store.ContentOwner(ctx, id)
	if err == nil && owner == 0 {
		err = ErrStopped
	}
	if err != nil {
		return err
	}
	return d.store.Change(ctx, owner, d.limits.Quota, func(tx Tx) error {
		c, ok := tx.Content(id)
		if !ok || len(c.Attempt) == 0 || !same(c.Attempt, attempt) {
			return ErrStopped
		}
		return fn(tx, c)
	})
}

// Renew keeps a sender's lease: it is alive for the lease's time from now.
// For a session's upload it is answered by the content's state and nothing
// else: accepted while the content is still being sent, refused once it is
// dead. A renewal is also a sign of life of the session that uploads, which
// would otherwise go idle under a long upload.
//
// A device's upload is refused too once the device may not write: revoked,
// ended or made read-only. No one is at a page to end what a lost device is
// sending, so it ends here and not at the commit.
func (d *Drive) Renew(ctx context.Context, id int64, attempt []byte) error {
	return d.sending(ctx, id, attempt, func(tx Tx, c Content) error {
		if c.State != Sending {
			return ErrStopped
		}
		if c.Device != 0 {
			if s, ok := d.stands(tx, c.By, c.began()); !ok || !s.Write {
				return ErrStopped
			}
		}
		now := d.at()
		c.Lease = now + int64(d.limits.Lease.Seconds())
		tx.SetContent(c)
		if c.Device != 0 {
			return nil
		}
		if s, ok := tx.Session(c.Session); ok && now-s.Seen >= 60 && d.live(s, d.now()) {
			tx.TouchSession(c.Session, now)
		}
		return nil
	})
}

// Abort ends an upload its sender gives up: the content is dead and its
// reservation is given back. Said again, or of a content already dead or
// gone, it is done; of a content that is whole it is refused.
func (d *Drive) Abort(ctx context.Context, id int64, attempt []byte) error {
	err := d.sending(ctx, id, attempt, func(tx Tx, c Content) error {
		if c.State != Sending {
			return ErrStopped
		}
		d.giveBack(tx, c)
		return nil
	})
	if errors.Is(err, ErrStopped) && d.isDead(ctx, id) {
		return nil
	}
	return err
}

// isDead reports whether a content is dead, or gone.
func (d *Drive) isDead(ctx context.Context, id int64) (dead bool) {
	_ = d.store.View(ctx, func(r Reads) error {
		c, ok := r.Content(id)
		dead = !ok || c.State == Dead
		return nil
	})
	return dead
}

// giveBack makes a pending or sending content dead and returns its
// reservation to its drive.
func (d *Drive) giveBack(tx Tx, c Content) {
	q := tx.Quota()
	q.Reserved -= c.Size
	tx.SetQuota(q)
	tx.SetContent(died(c, d.at()))
}

// File is what a commit answers: the file the upload became.
type File struct {
	ID   int64  `json:"id"`
	Name string `json:"name"` // as it was kept: with a number when its name was taken meanwhile
	Size int64  `json:"size"`
}

// Commit makes a content whole: the object is in the bucket, whole and
// checked, and wrapped is its key as the drive's key of generation keyGen
// wraps it. The file's row is written here, last.
//
// An upload can take hours, so the commit takes nothing from the begin on
// trust. Holding the drive, it reads again the member, the session, the
// target as it is now and the right, and works out where the file goes. When
// there is no place left where the caller may write it, the content is dead
// and the commit is refused.
//
// Said again with the same attempt it gives the same answer and changes
// nothing, while the content is whole and after a newer upload replaced it.
//
// Decision: docs/decisions/drive.md#what-the-commit-does
func (d *Drive) Commit(ctx context.Context, id int64, attempt, wrapped []byte, keyGen int) (out File, err error) {
	if len(wrapped) != WrappedKey || keyGen <= 0 {
		return File{}, ErrBadKey
	}
	refused := false
	err = d.sending(ctx, id, attempt, func(tx Tx, c Content) error {
		switch c.State {
		case Whole, Kept:
			// What it answered then, from its own row: since, the file may have
			// been renamed by an owner who took the sender's right away.
			out = File{ID: c.Node, Name: c.Name, Size: c.Size}
			return nil
		case Sending:
		default:
			return ErrStopped
		}
		file, parent, name, ok := d.target(tx, c)
		if !ok {
			d.giveBack(tx, c)
			refused = true // the transaction is kept: the content is dead
			return nil
		}
		out = d.whole(tx, c, c.Size, file, parent, name, wrapped, keyGen)
		return nil
	})
	if err == nil && refused {
		err = ErrStopped
	}
	return out, err
}

// whole makes c, of size bytes, the content of file, or of a new one of that
// name in parent when file has no ID.
func (d *Drive) whole(tx Tx, c Content, size int64, file Node, parent int64, name string, wrapped []byte, keyGen int) File {
	now, replaced := d.at(), false
	q := tx.Quota()
	if file.ID != 0 {
		// The content the file had is kept before the new one is whole:
		// a file has one content.
		if old, ok := tx.Content(file.Content); ok {
			if d.placeholder(old, c, now) {
				old = died(old, now) // of no bytes: no figure moves
			} else {
				old.State, old.Kept = Kept, now
			}
			tx.SetContent(old)
		}
		file.Changed = now
		tx.SetNode(file)
		replaced = true
	} else {
		file, _ = tx.AddNode(Node{Owner: c.Owner, Parent: parent, Kind: KindFile, Name: name, AddedBy: c.By, Created: now, Changed: now})
		q.Nodes++
	}
	q.Reserved -= c.Size
	q.Used += size
	c.State, c.Node, c.Name, c.Key, c.KeyGen, c.Whole, c.Size = Whole, file.ID, file.Name, wrapped, keyGen, now, size
	tx.SetContent(c)
	tx.SetQuota(q)
	if replaced {
		d.trimmed(tx, file.ID)
	}
	return File{ID: file.ID, Name: file.Name, Size: size}
}

// placeholder reports whether old is the empty file some devices' clients put
// before the real one: replaced within a minute by the same device, it is not
// kept as something the file once held.
func (d *Drive) placeholder(old, by Content, now int64) bool {
	return old.Size == 0 && old.Device != 0 && old.Device == by.Device && now-old.Whole <= 60
}

// target works out where a content that is whole goes, as things are now.
// It answers the file it replaces, or the folder and the name of a new file;
// ok is false when there is no place left where its member may write it.
//
//	begun as a replacement, the file still there   that file, where it is now, renamed or moved or neither
//	begun as a replacement, the file in the trash  a new file, in the folder and under the name asked for
//	  or purged
//	a new file, its name free                      that name
//	a new file, its name taken meanwhile           the next free name: "report (2).pdf" up to (9)
//	the folder moved                               in it, where it is now
//	the folder in the trash or purged; the member  no place
//	  disabled, signed out, or no longer allowed
//	  to write there; the device that sent it
//	  revoked, read-only or bound elsewhere; no name free; no room
func (d *Drive) target(tx Tx, c Content) (file Node, parent int64, name string, ok bool) {
	who := c.By
	scope, ok := d.stands(tx, who, c.began())
	if !ok || !scope.Write {
		return Node{}, 0, "", false
	}
	if c.For.File != 0 {
		if at, found := placeOf(tx, who, c.For.File); found && at.Owner == c.Owner && !at.node().IsFolder() && !at.InTrash() {
			return at.node(), 0, "", scope.Holds(at) && May(who, ActAdd, at)
		}
	}
	at := Place{Owner: c.Owner}
	if c.For.Parent != 0 {
		var found bool
		at, found = placeOf(tx, who, c.For.Parent)
		if !found || at.Owner != c.Owner || !at.node().IsFolder() || at.InTrash() {
			return Node{}, 0, "", false
		}
	}
	if !scope.Holds(at) || !May(who, ActAdd, at) || d.room(tx, c.Owner, c.For.Parent) != nil {
		return Node{}, 0, "", false
	}
	name, ok = FreeName(c.For.Name, func(fold string) bool {
		_, taken := tx.Child(c.Owner, c.For.Parent, fold)
		return taken
	})
	return Node{}, c.For.Parent, name, ok
}

// Expire makes dead every upload that was not claimed in its ticket's time,
// whose sender's lease ran out, or that is older than an upload may be: each
// in a transaction of its own, which gives its reservation back once. It
// answers how many it ended. One that fails is left for the next time, and
// keeps back none of the others.
func (d *Drive) Expire(ctx context.Context) (ended int, err error) {
	now := d.at()
	return d.eachDue(ctx, func(ctx context.Context, after int64, limit int) ([]int64, error) {
		return d.store.Due(ctx, now-int64(d.limits.Ticket.Seconds()), now, now-int64(d.limits.Upload.Seconds()), after, limit)
	}, d.store.ContentOwner, func(tx Tx, id int64) bool {
		c, ok := tx.Content(id)
		if !ok || !d.due(c, now) {
			return false
		}
		d.giveBack(tx, c)
		return true
	})
}

// due reports whether an expiry is owed to c at now. The lease's time is
// read here, by the sweep, and by the sender: no other step looks at it.
func (d *Drive) due(c Content, now int64) bool {
	switch c.State {
	case Pending:
		return now-c.Begun > int64(d.limits.Ticket.Seconds())
	case Sending:
		return c.Lease < now || now-c.Begun > int64(d.limits.Upload.Seconds())
	}
	return false
}

// Gone forgets a dead content once the bucket holds nothing of it. Its row
// is a marker that stays for a grace, counted from its death or from its
// lease's end, whichever is later: a write the bucket had already taken can
// land after its sender is dead, and the object is removed again after the
// grace. Asked sooner, it is refused and the row stays; asked of a content
// with no row, it is done.
func (d *Drive) Gone(ctx context.Context, id int64) error {
	state, gone, err := d.store.Gone(ctx, id, d.at()-int64(d.limits.Grace.Seconds()))
	switch {
	case err != nil:
		return err
	case gone || state == "":
		return nil
	case state == Dead:
		return ErrNotYet
	}
	return ErrStopped
}
