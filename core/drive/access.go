package drive

// WHO MAY DO WHAT — one function, called by every verb and for every step
// of an upload. A right is worked out from where a node is now, and is
// stored nowhere on the node.
//
//	                                       owner  shared, read  shared, write  anyone else
//	list, read                             yes    yes           yes            no
//	add into, replace, rename, move within yes    no            yes            no
//	share, move out, trash, restore, purge yes    no            no             no
//
// An administrator is not in the table: the role gives no member's file.
// Whoever asks is a member found enabled for this call, or nobody.
//
// Decision: docs/decisions/drive.md#who-may-do-what

// What may be asked of a node.
const (
	ActRead   = "read"   // list a folder, read a file, learn that it is there
	ActAdd    = "add"    // put a folder or a file into a folder; replace a file's content
	ActRename = "rename" // give it another name
	ActMove   = "move"   // take it out of its folder (MayMove says where it may go)
	ActOwn    = "own"    // share it, move it anywhere in the drive, put it in the trash, restore it, purge it
)

// Place is a node where it is now.
type Place struct {
	Owner int64 // the member whose drive it is
	// Chain is the node and every folder above it, the top one first. Empty:
	// the drive's root.
	Chain []Node
	// Shared are the shares whoever asks holds on the chain's nodes: a node's
	// ID, and whether the share is to change.
	Shared map[int64]bool
}

// InTrash reports whether the node is in the trash: itself, or a folder
// above it.
func (p Place) InTrash() bool {
	for _, n := range p.Chain {
		if n.Trashed != 0 {
			return true
		}
	}
	return false
}

// The widest share a chain gives.
const (
	shareNone = iota
	shareRead
	shareWrite
)

// widest is the widest share whoever asks holds on nodes: a node shared two
// ways has the wider right.
func (p Place) widest(nodes []Node) int {
	w := shareNone
	for _, n := range nodes {
		write, ok := p.Shared[n.ID]
		switch {
		case ok && write:
			return shareWrite
		case ok:
			w = shareRead
		}
	}
	return w
}

// given are the folders above the node that whoever asks may change: where
// a writer's renames and moves are allowed.
func (p Place) given() []int64 {
	var out []int64
	if len(p.Chain) == 0 {
		return nil
	}
	for _, n := range p.Chain[:len(p.Chain)-1] {
		if p.Shared[n.ID] {
			out = append(out, n.ID)
		}
	}
	return out
}

// May reports whether member who may do act at place. Anything it does not
// know is refused. Nobody (who 0) may do nothing, and nothing in the trash
// is anyone's but its owner's.
func May(who int64, act string, at Place) bool {
	if who == 0 || at.Owner == 0 {
		return false
	}
	if who == at.Owner {
		switch act {
		case ActRead, ActAdd, ActRename, ActMove, ActOwn:
			return true
		}
		return false
	}
	if len(at.Chain) == 0 || at.InTrash() {
		return false // the root is shared with nobody; a share gives nothing in the trash
	}
	switch act {
	case ActRead:
		return at.widest(at.Chain) >= shareRead
	case ActAdd:
		return at.widest(at.Chain) == shareWrite
	case ActRename, ActMove:
		// The name and the place of a node are its folder's: a writer changes
		// them under a folder they were given, never those of the node that
		// was given itself.
		return len(at.given()) > 0
	}
	return false
}

// MayMove reports whether who may move the node at from into the folder at
// to: its owner anywhere in the drive; a writer only within a folder they
// were given to change, so never out of it. A move into another member's
// drive is nobody's.
func MayMove(who int64, from, to Place) bool {
	if from.Owner != to.Owner || !May(who, ActMove, from) || !May(who, ActAdd, to) {
		return false
	}
	if who == from.Owner {
		return true
	}
	for _, g := range from.given() {
		for _, n := range to.Chain {
			if n.ID == g {
				return true
			}
		}
	}
	return false
}
