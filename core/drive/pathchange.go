package drive

import (
	"context"
	"errors"
	"slices"

	"golang.org/x/text/unicode/norm"
)

// CHANGES BY PATH — what a device changes without sending a file's bytes: a
// folder made, a node put in the trash, a node renamed or moved. The rules are
// the page's (access.go, nodes.go). What differs is how the thing is named: the
// path is walked in the transaction that changes it, so what is changed is
// what the path leads to then, and the conditions of a request are compared
// there with what is there.
//
// Decision: docs/decisions/drive.md#changes-by-path

var (
	// ErrNoParent is a path whose folder is not there.
	ErrNoParent = errors.New("drive: there is no such folder to put it in")
	// ErrCondition is a request that asked for things to be as they are not.
	ErrCondition = errors.New("drive: it is not as the request asked it to be")
)

// Marks is what a request asks of the content at a path. A folder has no
// mark: only Any and NoneAny ask something of it.
type Marks struct {
	Path    []string
	Match   []int64 // it is one of these
	Any     bool    // it is there, whatever it is
	None    []int64 // it is none of these
	NoneAny bool    // it is not there
	Until   int64   // it is there, and was last changed no later: 0 asks nothing. What has no such time is as it was
}

// Conditions are what must hold for a request to be done: every one of Must,
// and when there are any, one of Either.
type Conditions struct {
	Must   []Marks
	Either []Marks
}

// hold compares conditions with what is there now. A path that leads nowhere,
// or out of the device's scope, is as one where nothing is.
func (d *Drive) hold(r Reads, who int64, by Credential, c Conditions) error {
	is := func(m Marks) bool {
		w, err := d.walk(r, who, by, m.Path)
		there, mark := err == nil, int64(0)
		if there && w.node {
			mark = w.at.node().Content
		}
		switch {
		case m.Any && !there, m.NoneAny && there:
			return false
		case m.Until != 0 && (!there || w.node && w.at.node().Changed > m.Until):
			return false
		case len(m.Match) > 0 && (mark == 0 || !slices.Contains(m.Match, mark)):
			return false
		}
		return mark == 0 || !slices.Contains(m.None, mark)
	}
	for _, m := range c.Must {
		if !is(m) {
			return ErrCondition
		}
	}
	if len(c.Either) > 0 && !slices.ContainsFunc(c.Either, is) {
		return ErrCondition
	}
	return nil
}

// spotFor is where a path would put something: the folder it is in, the name
// it would have, and what has that name now.
type spotFor struct {
	in   Place // the folder, or the root of a drive
	name string
	is   way // when taken
	took bool
}

// placeFor finds it, for a device that may write. The folder must be there; the
// two folders of a device's root, and those of the members who share, take
// nothing.
func (d *Drive) placeFor(r Reads, who int64, by Credential, path []string) (s spotFor, err error) {
	if scope, ok := d.stands(r, who, by); !ok {
		return s, ErrNotMember
	} else if !scope.Write || len(path) == 0 {
		return s, ErrNotYours
	}
	up, err := d.walk(r, who, by, path[:len(path)-1])
	switch {
	case errors.Is(err, ErrNotFound):
		return s, ErrNoParent
	case err != nil:
		return s, err
	case !up.node && !up.own:
		return s, ErrNotYours
	case up.node && !up.at.node().IsFolder():
		return s, ErrNoParent
	}
	// A new name is kept composed, as most clients and the page write it.
	s.in, s.name = up.at, norm.NFC.String(path[len(path)-1])
	s.is, s.took = d.step(r, who, up, path[len(path)-1])
	return s, nil
}

func (s spotFor) folder() int64 {
	if len(s.in.Chain) == 0 {
		return 0
	}
	return s.in.node().ID
}

// atPath runs fn holding the drive a path leads into: the owner's of its
// nearest folder that is a node, or who's own. The drive is found before it is
// held, so fn finds it again, and is refused when it is another by then.
func (d *Drive) atPath(ctx context.Context, who int64, by Credential, path []string, fn func(tx Tx, owner int64) error) error {
	owner := who
	err := d.store.View(ctx, func(r Reads) error {
		if _, ok := d.stands(r, who, by); !ok {
			return ErrNotMember
		}
		for n := len(path); n >= 0; n-- {
			if w, err := d.walk(r, who, by, path[:n]); err == nil {
				if w.node {
					owner = w.at.Owner
				}
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return d.change(ctx, who, owner, func(tx Tx) error { return fn(tx, owner) })
}

// MakeAt makes a folder at a path.
func (d *Drive) MakeAt(ctx context.Context, who int64, by Credential, path []string, c Conditions) error {
	return d.atPath(ctx, who, by, path, func(tx Tx, owner int64) error {
		s, err := d.placeFor(tx, who, by, path)
		if err != nil {
			return err
		}
		if err := d.hold(tx, who, by, c); err != nil {
			return err
		}
		switch {
		case s.took:
			return ErrNameTaken
		case s.in.Owner != owner:
			return ErrNoParent
		case !May(who, ActAdd, s.in):
			return ErrNotYours
		case !ValidName(s.name):
			return ErrBadName
		case len(s.in.Chain) >= d.limits.Depth:
			return limit{ErrTooDeep, int64(d.limits.Depth), "folders deep"}
		}
		if err := d.room(tx, owner, s.folder()); err != nil {
			return err
		}
		now := d.at()
		if _, taken := tx.AddNode(Node{Owner: owner, Parent: s.folder(), Kind: KindFolder, Name: s.name, AddedBy: who, Created: now, Changed: now}); taken {
			return ErrNameTaken
		}
		q := tx.Quota()
		q.Nodes++
		tx.SetQuota(q)
		return nil
	})
}

// TrashAt puts what is at a path in the trash, a folder with what is under it.
// It is its owner's alone to do, as in the page. With alone it is asked of one
// thing, and a folder is refused: the request is not about what is in it.
func (d *Drive) TrashAt(ctx context.Context, who int64, by Credential, path []string, alone bool, c Conditions) error {
	return d.atPath(ctx, who, by, path, func(tx Tx, owner int64) error {
		w, err := d.changed(tx, who, by, path)
		if err != nil {
			return err
		}
		if err := d.hold(tx, who, by, c); err != nil {
			return err
		}
		if w.at.Owner != owner {
			return ErrNotFound
		}
		if !May(who, ActOwn, w.at) {
			return ErrNotYours
		}
		n := w.at.node()
		if alone && n.IsFolder() {
			return ErrCondition
		}
		n.Trashed, n.Changed = d.at(), d.at()
		tx.SetNode(n)
		return nil
	})
}

// changed is the node a path leads to, for a device that may write. The
// device's root and the folders that are no nodes are nobody's to change.
func (d *Drive) changed(r Reads, who int64, by Credential, path []string) (way, error) {
	scope, ok := d.stands(r, who, by)
	if !ok {
		return way{}, ErrNotMember
	}
	w, err := d.walk(r, who, by, path)
	switch {
	case err != nil:
		return way{}, err
	case !scope.Write || !w.node || len(path) == 0:
		return way{}, ErrNotYours
	}
	return w, nil
}

// MoveTo gives what is at one path another: a new folder, a new name, or both,
// in one transaction. A file that has that path goes to the trash when
// overwrite is set, which its owner alone may do; a folder never does. made is
// whether nothing was there.
func (d *Drive) MoveTo(ctx context.Context, who int64, by Credential, from, to []string, overwrite bool, c Conditions) (made bool, err error) {
	err = d.atPath(ctx, who, by, from, func(tx Tx, owner int64) error {
		made = false
		w, err := d.changed(tx, who, by, from)
		if err != nil {
			return err
		}
		s, err := d.placeFor(tx, who, by, to)
		if err != nil {
			return err
		}
		if err := d.hold(tx, who, by, c); err != nil {
			return err
		}
		n := w.at.node()
		itself := s.took && s.is.node && s.is.at.node().ID == n.ID
		switch {
		case w.at.Owner != owner:
			return ErrNotFound
		case s.in.Owner != owner:
			return ErrOtherDrive
		case n.Parent != s.folder() && !MayMove(who, w.at, s.in):
			return ErrNotYours
		case n.Name != s.name && !May(who, ActRename, w.at):
			return ErrNotYours
		case !ValidName(s.name):
			return ErrBadName
		case slices.ContainsFunc(s.in.Chain, func(above Node) bool { return above.ID == n.ID }):
			return ErrCycle
		case s.took && !itself && !overwrite:
			return ErrCondition // Overwrite: F is one
		case s.took && !itself && s.is.at.node().IsFolder():
			return ErrNameTaken
		case s.took && !itself && !May(who, ActOwn, s.is.at):
			return ErrNotYours
		}
		if n.Parent == s.folder() && n.Name == s.name {
			return nil
		}
		now := d.at()
		if s.took && !itself {
			old := s.is.at.node()
			old.Trashed, old.Changed = now, now
			tx.SetNode(old)
		}
		if n.Parent != s.folder() {
			switch {
			case len(s.in.Chain)+tx.Height(n.ID) > d.limits.Depth:
				return limit{ErrTooDeep, int64(d.limits.Depth), "folders deep"}
			case tx.Count(owner, s.folder()) >= d.limits.FolderNodes:
				return limit{ErrFolderFull, int64(d.limits.FolderNodes), "folders and files in a folder"}
			}
		}
		n.Parent, n.Name, n.Changed = s.folder(), s.name, now
		if tx.SetNode(n) {
			return ErrNameTaken
		}
		made = !s.took || itself
		return nil
	})
	return made, err
}
