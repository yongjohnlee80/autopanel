package drive

import "context"

// Store keeps the drives. The rules are this package's: the store reads and
// writes rows, inside the two kinds of transaction below.
//
// Decision: docs/decisions/drive.md#one-writer-a-drive
type Store interface {
	// Change runs fn in one transaction that holds owner's drive. Its first
	// statement takes the drive's quota row (made with allowed bytes when
	// the member has none yet), before anything is read: a drive has one
	// writer at a time, and what fn reads it reads after the wait, as it is
	// committed then. The transaction is committed when fn returns nil and
	// the store has not failed, and leaves nothing otherwise.
	Change(ctx context.Context, owner, allowed int64, fn func(tx Tx) error) error
	// View runs fn over the store as it is at one moment. It changes nothing.
	View(ctx context.Context, fn func(r Reads) error) error

	// NodeOwner is the member whose drive a node is in; 0 when there is no
	// such node. A node never changes its owner, so this is read before the
	// drive is held, to know which drive to hold.
	NodeOwner(ctx context.Context, id int64) (int64, error)
	// ContentOwner is the drive a content counts against; 0 when there is no
	// such content, or it is dead. TicketOwner is the same by a ticket's hash.
	ContentOwner(ctx context.Context, id int64) (int64, error)
	TicketOwner(ctx context.Context, ticket []byte) (int64, error)
	// Due are the contents an expiry is owed to: pending ones begun before
	// begun, and sending ones whose lease ended before lease or that were
	// begun before oldest: by ID after the one given, at most limit.
	Due(ctx context.Context, begun, lease, oldest, after int64, limit int) ([]int64, error)
	// Trashed are the nodes put in the trash themselves at or before before,
	// and Replaced the kept contents replaced at or before it: by ID after
	// the one given, at most limit.
	Trashed(ctx context.Context, before, after int64, limit int) ([]int64, error)
	Replaced(ctx context.Context, before, after int64, limit int) ([]int64, error)
	// Gone deletes a dead content's row when it died, and its lease ended,
	// before before. It answers what it found: its state ("" for no row),
	// and whether the row went.
	Gone(ctx context.Context, id, before int64) (state string, gone bool, err error)
	// Dead are the contents that are dead, by ID after the one given, at most
	// limit; over says which died, and whose lease ended, at or before
	// before. Every one has a row until Gone.
	Dead(ctx context.Context, before, after int64, limit int) ([]DeadContent, error)
	// StatesOf are the states of the contents that own these objects' names.
	// A name no content has is not among them.
	StatesOf(ctx context.Context, objects []string) (map[string]string, error)
	// AnyContent reports whether any content has a row, in any state: a dead
	// one is still owed a delete in the bucket.
	AnyContent(ctx context.Context) (bool, error)
	// Living reports whether any content is not dead.
	Living(ctx context.Context) (bool, error)
	// DeadCount is how many contents are dead.
	DeadCount(ctx context.Context) (int64, error)
	// DeadSince is how many have been dead since before or longer.
	DeadSince(ctx context.Context, before int64) (int64, error)
	// ForgetDead deletes the rows of every dead content, when they are
	// exactly count and no content in another state has a row, with an entry
	// of the audit log; else it changes nothing. It answers how many are
	// dead, and whether another has a row.
	ForgetDead(ctx context.Context, count int64, action, subject, detail string) (dead int64, others bool, err error)
	// Quotas are every drive's figures, by its owner's name.
	Quotas(ctx context.Context) ([]Quota, error)
}

// Reads is the store as one transaction sees it.
//
// No call answers an error. The first failure of the store ends the
// transaction: every call after it does nothing and answers zero values, and
// Change or View returns that failure whatever fn returned. So a rule reads
// straight down, and what it decided from zero values after a failure is
// thrown away with the transaction.
type Reads interface {
	Node(id int64) (Node, bool)
	// Chain is the node and every folder above it, the top one first; none
	// when there is no such node.
	Chain(id int64) []Node
	// Child is the node of that folded name in a folder (parent 0: the
	// root) of owner's drive, among those not in the trash.
	Child(owner, parent int64, fold string) (Node, bool)
	// Children are the nodes of a folder that are not in the trash, by their
	// folded name, after the one given: at most limit. Count is how many
	// there are.
	Children(owner, parent int64, after string, limit int) []Node
	Count(owner, parent int64) int
	// Trash are the nodes of owner's drive that were put in the trash
	// themselves, by ID after the one given.
	Trash(owner, after int64, limit int) []Node
	// SharedWith are the nodes shared with member themselves, by ID after
	// the one given.
	SharedWith(member, after int64, limit int) []Node
	// Shares are a node's; SharesOf the shares member holds on those nodes:
	// a node's ID, and whether the share is to change.
	Shares(node int64) []Share
	SharesOf(member int64, nodes []Node) map[int64]bool
	// Height is how many folders deep the node is with what is under it: 0
	// for a file, 1 for an empty folder. Under is how many nodes it is with
	// what is under it.
	Height(id int64) int
	Under(id int64) int64
	// QuotaOf is a drive's figures; false when the member has no drive yet.
	QuotaOf(owner int64) (Quota, bool)
	// Sums are a drive's figures counted from its rows: what its contents'
	// sizes add up to by state, and how many nodes it has. QuotaOf is what
	// the drive's row says; the two are equal unless something is wrong.
	Sums(owner int64) Quota
	// Held is what a member could purge: the bytes of the files in the
	// trash, and of the old contents of replaced files.
	Held(owner int64) (trash, kept int64)

	Content(id int64) (Content, bool)
	ContentByTicket(ticket []byte) (Content, bool)
	// Previous are the kept contents of a file that were replaced after a time,
	// the latest first (by when, then by ID), after the one given by both (0:
	// from the first), at most limit. PreviousOver are those beyond the latest
	// keep of them.
	Previous(node, since, kept, id int64, limit int) []Content
	PreviousOver(node int64, keep int) []Content
	// Uploads are the uploads asked for and not yet whole or dead: member's,
	// and everyone's.
	Uploads(member int64) (mine, all int)

	Member(id int64) (Member, bool)
	MemberNamed(name string) (Member, bool)
	Session(hash []byte) (Session, bool)
	// Device is a device by its ID, DeviceByHash by what is kept of its
	// secret, and Devices are a member's, the oldest first.
	Device(id int64) (Device, bool)
	DeviceByHash(hash []byte) (Device, bool)
	Devices(member int64) []Device
}

// Tx is a transaction that holds one drive.
type Tx interface {
	Reads
	// Quota is the drive's figures as the transaction found them, and as it
	// last set them. SetQuota writes them.
	Quota() Quota
	SetQuota(q Quota)

	// AddNode makes a node and answers it with its ID; taken is true, and
	// nothing is made, when its folder has that name.
	AddNode(n Node) (made Node, taken bool)
	// SetNode writes a node's name, folder, trash time and change time;
	// taken as for AddNode.
	SetNode(n Node) (taken bool)
	// RemoveNode deletes a node with what is under it and their shares. A
	// file's contents are detached first (Deaden): a node that still has one
	// is not deleted, and the transaction fails.
	RemoveNode(id int64)
	// Deaden makes dead every whole and kept content of the files at and
	// under a node (only its kept ones when keptOnly), at the time given,
	// and answers their bytes.
	Deaden(node int64, keptOnly bool, at int64) (freed int64)
	// DeadenDrive makes dead every content of the drive, and RemoveNodes
	// deletes every node of it.
	DeadenDrive(at int64)
	RemoveNodes()

	SetShare(s Share)
	RemoveShare(node, member int64)

	AddContent(c Content) Content
	SetContent(c Content)

	// LockUploads holds what counts the uploads at once until the
	// transaction ends, so two begins in two drives cannot both take the
	// last place.
	LockUploads()
	TouchSession(hash []byte, at int64)
	AddDevice(v Device) Device
	RemoveDevice(id int64)
	TouchDevice(id, at int64)
	// Audit writes an entry of the audit log with the change.
	Audit(action, subject, detail string)
}
