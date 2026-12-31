package drive

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// THE DRIVE BY PATH — a device names what it means by a path, name by name
// from its own root, where the page names a node. The path is walked at every
// request, in the transaction that answers it. Nothing in it is an ID, and
// nothing a device kept from before gives it a right.
//
//	/                                   the two folders below; or, for a device
//	                                    of one folder, that folder
//	/My files/...                       the member's own drive
//	/Shared with me/<owner>/<name>/...  what other members shared with them
//
// Decision: docs/decisions/drive.md#the-drive-by-path

// The two folders of a device's root. They are no nodes: nobody can rename,
// move or remove them.
const (
	OwnFiles    = "My files"
	SharedFiles = "Shared with me"
)

// Spot is a folder or a file as a device sees it.
type Spot struct {
	Name    string // as it is on the path; "" for the device's root
	Folder  bool
	File    int64 // a file's node
	Content int64 // and its content: its mark
	Size    int64
	Made    int64 // 0 for a folder that is no node
	Changed int64
}

// Room is a drive's figures, for its owner alone.
type Room struct{ Used, Free int64 }

// Look is what is at a path.
type Look struct {
	Spot
	Room  *Room  // in the member's own drive
	Nodes []Spot // a page of a folder, by the folded name; when it was asked for
	Next  string // continues the page when it is not empty: Fold of its last name
}

// way is where a path leads: a node, or one of the folders that are none.
type way struct {
	at     Place // a node, or the root of the member's own drive (no chain)
	node   bool
	name   string // the last name, as it is kept or was made for the path
	own    bool   // the root of the member's own drive
	top    bool   // the device's root, with its two folders
	shared bool   // the folder of those who share
	owner  string // one of them
}

// LookAt answers what is at a path, as who may see it by that credential, and
// with list one page of a folder after the name given. What is not there, what
// is in the trash and what who may not know of are one answer: ErrNotFound.
func (d *Drive) LookAt(ctx context.Context, who int64, by Credential, path []string, list bool, after string) (out Look, err error) {
	err = d.store.View(ctx, func(r Reads) error {
		out = Look{}
		w, err := d.walk(r, who, by, path)
		if err != nil {
			return err
		}
		out.Spot = w.spot()
		if (w.own || w.node) && w.at.Owner == who || w.top {
			q, ok := r.QuotaOf(who)
			if !ok {
				q.Allowed = d.limits.Quota
			}
			out.Room = &Room{Used: q.Used, Free: max(0, q.Allowed-q.Used-q.Reserved)}
		}
		if !list || !out.Folder {
			return nil
		}
		switch {
		case w.top:
			out.Nodes = []Spot{{Name: OwnFiles, Folder: true}, {Name: SharedFiles, Folder: true}}
		case w.shared:
			for _, name := range sharers(sharedWith(r, who, d.limits.Page)) {
				out.Nodes = append(out.Nodes, Spot{Name: name, Folder: true})
			}
		case w.owner != "" && !w.node:
			for _, s := range sharedWith(r, who, d.limits.Page) {
				if s.owner == w.owner {
					out.Nodes = append(out.Nodes, spotOf(s.node, s.name))
				}
			}
		default:
			folder := int64(0)
			if w.node {
				folder = w.at.node().ID
			}
			nodes := r.Children(w.at.Owner, folder, after, d.limits.Page)
			for _, n := range nodes {
				out.Nodes = append(out.Nodes, spotOf(n, n.Name))
			}
			if len(nodes) == d.limits.Page {
				out.Next = Fold(nodes[len(nodes)-1].Name)
			}
			return nil
		}
		// A folder that is no node is made whole, and cut like any other.
		slices.SortFunc(out.Nodes, func(a, b Spot) int { return strings.Compare(Fold(a.Name), Fold(b.Name)) })
		if after != "" {
			i, _ := slices.BinarySearchFunc(out.Nodes, after, func(s Spot, name string) int {
				if Fold(s.Name) <= name {
					return -1
				}
				return 1
			})
			out.Nodes = out.Nodes[i:]
		}
		if len(out.Nodes) > d.limits.Page {
			out.Nodes = out.Nodes[:d.limits.Page]
			out.Next = Fold(out.Nodes[len(out.Nodes)-1].Name)
		}
		return nil
	})
	if err != nil {
		return Look{}, err
	}
	return out, nil
}

// ReadAt is Read of the file at a path: the first question of a device's
// download. While the bytes move, Read is asked by the file it answered.
func (d *Drive) ReadAt(ctx context.Context, who int64, by Credential, path []string) (out Source, changed int64, err error) {
	err = d.store.View(ctx, func(r Reads) error {
		w, err := d.walk(r, who, by, path)
		if err != nil {
			return err
		}
		if !w.node {
			return ErrNotFound
		}
		out, err = source(r, w.at, 0)
		changed = w.at.node().Changed
		return err
	})
	if err != nil {
		return Source{}, 0, err
	}
	return out, changed, nil
}

func (w way) spot() Spot {
	if w.node {
		return spotOf(w.at.node(), w.name)
	}
	return Spot{Name: w.name, Folder: true}
}

func spotOf(n Node, name string) Spot {
	s := Spot{Name: name, Folder: n.IsFolder(), Made: n.Created, Changed: n.Changed}
	if !s.Folder {
		s.File, s.Content, s.Size = n.ID, n.Content, n.Size
	}
	return s
}

// walk follows a path from the credential's root.
func (d *Drive) walk(r Reads, who int64, by Credential, path []string) (way, error) {
	scope, ok := d.stands(r, who, by)
	if !ok {
		return way{}, ErrNotMember
	}
	var w way
	if scope.Folder != 0 {
		at, err := find(r, who, scope.Folder)
		if err != nil || at.InTrash() || !at.node().IsFolder() {
			return way{}, ErrNotFound
		}
		w = way{at: at, node: true}
	} else {
		w = way{top: true}
	}
	for _, name := range path {
		next, ok := d.step(r, who, w, name)
		if !ok {
			return way{}, ErrNotFound
		}
		w = next
	}
	return w, nil
}

// step is one name further down.
func (d *Drive) step(r Reads, who int64, w way, name string) (way, bool) {
	switch {
	case w.top:
		switch named(name, []string{OwnFiles, SharedFiles}) {
		case 0:
			return way{at: Place{Owner: who}, own: true, name: OwnFiles}, true
		case 1:
			return way{shared: true, name: SharedFiles}, true
		}
		return way{}, false
	case w.shared:
		owners := sharers(sharedWith(r, who, d.limits.Page))
		if i := named(name, owners); i >= 0 {
			return way{owner: owners[i], name: owners[i]}, true
		}
		return way{}, false
	case w.owner != "" && !w.node:
		var names []string
		var nodes []int64
		for _, s := range sharedWith(r, who, d.limits.Page) {
			if s.owner == w.owner {
				names, nodes = append(names, s.name), append(nodes, s.node.ID)
			}
		}
		if i := named(name, names); i >= 0 {
			at, err := find(r, who, nodes[i])
			return way{at: at, node: true, name: names[i]}, err == nil
		}
		return way{}, false
	}
	folder := int64(0)
	if w.node {
		if !w.at.node().IsFolder() {
			return way{}, false
		}
		folder = w.at.node().ID
	}
	n, ok := r.Child(w.at.Owner, folder, Fold(name))
	if !ok {
		// A Mac sends a name with its accents apart; the page keeps it as it
		// was typed, mostly composed.
		if whole := norm.NFC.String(name); whole != name {
			n, ok = r.Child(w.at.Owner, folder, Fold(whole))
		}
	}
	if !ok {
		return way{}, false
	}
	at, err := find(r, who, n.ID) // the right is asked of the node itself, never taken from the way to it
	return way{at: at, node: true, name: n.Name}, err == nil && !at.InTrash()
}

// named is which of names a name on a path is, -1 for none: the one that is it
// but for case, and only when there is none, the one that is it with its
// accents composed. Two names that differ in that alone are two names, and each
// is found by its own.
func named(given string, names []string) int {
	for _, fold := range []string{Fold(given), Fold(norm.NFC.String(given))} {
		if i := slices.IndexFunc(names, func(n string) bool { return Fold(n) == fold }); i >= 0 {
			return i
		}
	}
	return -1
}

// alias is Numbered, for a name that is made for a path and kept nowhere: no
// longer than a name may be, since a device sends it back. What is too long is
// cut before the number, and an ending that leaves no room goes with it.
func alias(name string, n int) string {
	if whole := Numbered(name, n); len(whole) <= MaxName {
		return whole
	}
	tag, stem, ending := " ("+strconv.Itoa(n)+")", name, ""
	if i := strings.LastIndexByte(name, '.'); i > 0 && len(name)-i <= MaxName/2 {
		stem, ending = name[:i], name[i:]
	}
	room := MaxName - len(tag) - len(ending)
	for len(stem) > room {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + tag + ending
}

// share is a node other members shared with one, under the name it has among
// what its owner shared.
type share struct {
	owner string
	name  string
	node  Node
}

// sharedWith are what other members shared with who, by the node's ID. Two of
// one owner may have one name, being in different folders: the first keeps it
// and the others are numbered, "report (2).pdf", past any name that is there.
func sharedWith(r Reads, who int64, page int) (out []share) {
	taken := map[string]map[string]bool{} // an owner's names, folded
	for after := int64(0); ; {
		nodes := r.SharedWith(who, after, page)
		for _, n := range nodes {
			after = n.ID
			at, ok := placeOf(r, who, n.ID)
			if !ok || !May(who, ActRead, at) {
				continue
			}
			m, ok := r.Member(n.Owner)
			if !ok {
				continue
			}
			if taken[m.Name] == nil {
				taken[m.Name] = map[string]bool{}
			}
			taken[m.Name][Fold(n.Name)] = true
			out = append(out, share{owner: m.Name, name: n.Name, node: n})
		}
		if len(nodes) < page {
			break
		}
	}
	given := map[string]bool{}
	for i, s := range out {
		key := func(name string) string { return s.owner + "/" + Fold(name) }
		if given[key(s.name)] {
			for n := 2; ; n++ {
				name := alias(s.name, n)
				if !given[key(name)] && !taken[s.owner][Fold(name)] {
					out[i].name = name
					break
				}
			}
		}
		given[key(out[i].name)] = true
	}
	return out
}

// sharers are the members who share something, each once.
func sharers(all []share) (names []string) {
	for _, s := range all {
		if !slices.Contains(names, s.owner) {
			names = append(names, s.owner)
		}
	}
	return names
}
