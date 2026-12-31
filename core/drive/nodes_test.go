package drive_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// TestFoldersAndTheirNames: a folder is made in the caller's root or in a
// folder; a name is unique in its folder whatever its case, and free again
// in another folder; a rename keeps the rule; names that may not be are
// refused.
func TestFoldersAndTheirNames(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		docs := r.mkdir("ann", 0, "Docs")
		in := r.mkdir("ann", docs, "Docs") // the same name one folder down
		if _, err := r.d.AddFolder(r.ctx, ann, 0, "DOCS"); !errors.Is(err, drive.ErrNameTaken) {
			t.Fatalf("a second folder of one name, but for case: %v", err)
		}
		for _, bad := range []string{"", ".", "..", "a/b", "a\nb", strings.Repeat("a", 256)} {
			if _, err := r.d.AddFolder(r.ctx, ann, 0, bad); !errors.Is(err, drive.ErrBadName) {
				t.Errorf("a folder named %.10q: %v", bad, err)
			}
			if _, err := r.d.Rename(r.ctx, ann, docs, bad); !errors.Is(err, drive.ErrBadName) {
				t.Errorf("a rename to %.10q: %v", bad, err)
			}
		}
		pics := r.mkdir("ann", 0, "Pics")
		if _, err := r.d.Rename(r.ctx, ann, pics, "docs"); !errors.Is(err, drive.ErrNameTaken) {
			t.Fatalf("a rename onto a taken name: %v", err)
		}
		n, err := r.d.Rename(r.ctx, ann, pics, "PICS") // its own name in another case
		if err != nil || n.Name != "PICS" {
			t.Fatalf("a rename that changes only the case: %+v, %v", n, err)
		}
		if n, err := r.d.Rename(r.ctx, ann, pics, "PICS"); err != nil || n.Name != "PICS" {
			t.Fatalf("a rename to the name it has: %+v, %v", n, err)
		}
		if got := r.names("ann", 0); !equal(got, []string{"Docs", "PICS"}) {
			t.Fatalf("the root holds %v", got)
		}
		if got := r.names("ann", docs); !equal(got, []string{"Docs"}) {
			t.Fatalf("Docs holds %v", got)
		}
		// Nothing is made in what is no folder, or in a folder that is not there.
		f := r.put("ann", in, "a.txt", 1)
		if _, err := r.d.AddFolder(r.ctx, ann, f.ID, "x"); !errors.Is(err, drive.ErrNotAFolder) {
			t.Fatalf("a folder in a file: %v", err)
		}
		if _, err := r.d.AddFolder(r.ctx, ann, 999999, "x"); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a folder in no folder: %v", err)
		}
		if q := r.figures("ann"); q.Nodes != 4 {
			t.Fatalf("the drive counts %d nodes, want 4", q.Nodes)
		}
	})
}

// TestTheBoundsOfATree: folders nest so deep and no deeper, a folder holds
// so many nodes and no more, and a drive so many in all: each refused at its
// figure, on a new folder and on a move.
func TestTheBoundsOfATree(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		l := r.limits() // 4 deep, 5 a folder, 12 a drive
		// Deep: a chain of 4 folders, and no fifth.
		at := int64(0)
		var chain []int64
		for i := 0; i < l.Depth; i++ {
			at = r.mkdir("ann", at, "d")
			chain = append(chain, at)
		}
		if _, err := r.d.AddFolder(r.ctx, ann, at, "d"); !errors.Is(err, drive.ErrTooDeep) {
			t.Fatalf("a folder %d deep: %v", l.Depth+1, err)
		}
		r.put("ann", at, "a file at the bottom", 1) // a file is no deeper than its folder
		// A move is checked with everything the node carries: two folders
		// under the first folder make three deep, and four deep at the fourth.
		two := r.mkdir("ann", 0, "two")
		r.mkdir("ann", two, "under")
		if _, err := r.d.Move(r.ctx, ann, two, chain[2]); !errors.Is(err, drive.ErrTooDeep) {
			t.Fatalf("a move that makes a folder 5 deep: %v", err)
		}
		if _, err := r.d.Move(r.ctx, ann, two, chain[1]); err != nil {
			t.Fatalf("a move that makes a folder 4 deep: %v", err)
		}
		// Wide: the root holds d and 4 more, and no sixth.
		for _, name := range []string{"a", "b", "c", "e"} {
			r.mkdir("ann", 0, name)
		}
		if _, err := r.d.AddFolder(r.ctx, ann, 0, "f"); !errors.Is(err, drive.ErrFolderFull) {
			t.Fatalf("a sixth node in a folder: %v", err)
		}
		if _, err := r.d.Move(r.ctx, ann, two, 0); !errors.Is(err, drive.ErrFolderFull) {
			t.Fatalf("a move into a full folder: %v", err)
		}
		if _, err := r.begin("ann", drive.Upload{Name: "g", Size: 1}); !errors.Is(err, drive.ErrFolderFull) {
			t.Fatalf("an upload into a full folder: %v", err)
		}
		// In all: 4 + 1 + 2 + 4 = 11 nodes; one more, and no thirteenth.
		under := chain[0]
		r.mkdir("ann", under, "twelfth")
		if q := r.figures("ann"); q.Nodes != l.DriveNodes {
			t.Fatalf("the drive counts %d nodes, want %d", q.Nodes, l.DriveNodes)
		}
		if _, err := r.d.AddFolder(r.ctx, ann, under, "thirteenth"); !errors.Is(err, drive.ErrTooManyNodes) {
			t.Fatalf("one node more than a drive holds: %v", err)
		}
		if _, err := r.begin("ann", drive.Upload{Folder: under, Name: "thirteenth", Size: 1}); !errors.Is(err, drive.ErrTooManyNodes) {
			t.Fatalf("an upload that would be one node more than a drive holds: %v", err)
		}
	})
}

// TestMovingWithinADrive: a node moves into a folder of its drive and to the
// root; never into itself or under itself, into a file, onto a taken name,
// or into another member's drive, which is refused as such only when the
// caller may know that folder.
func TestMovingWithinADrive(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann, bob := r.who("ann"), r.who("bob")
		a := r.mkdir("ann", 0, "a")
		b := r.mkdir("ann", a, "b")
		c := r.mkdir("ann", b, "c")
		f := r.put("ann", 0, "f.txt", 3)
		for name, to := range map[string]int64{"into itself": a, "under itself": b, "two under itself": c} {
			if _, err := r.d.Move(r.ctx, ann, a, to); !errors.Is(err, drive.ErrCycle) {
				t.Errorf("a move %s: %v", name, err)
			}
		}
		if _, err := r.d.Move(r.ctx, ann, a, f.ID); !errors.Is(err, drive.ErrNotAFolder) {
			t.Fatalf("a move into a file: %v", err)
		}
		if _, err := r.d.Move(r.ctx, ann, f.ID, c); err != nil {
			t.Fatal(err)
		}
		if got := r.names("ann", c); !equal(got, []string{"f.txt"}) {
			t.Fatalf("c holds %v", got)
		}
		if n, err := r.d.Move(r.ctx, ann, f.ID, c); err != nil || n.ID != f.ID {
			t.Fatalf("a move to where it is: %+v, %v", n, err)
		}
		// Onto a taken name.
		r.mkdir("ann", 0, "F.TXT")
		if _, err := r.d.Move(r.ctx, ann, f.ID, 0); !errors.Is(err, drive.ErrNameTaken) {
			t.Fatalf("a move onto a taken name: %v", err)
		}
		// Up to the root, with what it carries.
		if _, err := r.d.Move(r.ctx, ann, c, 0); err != nil {
			t.Fatal(err)
		}
		if got := r.names("ann", 0); !equal(got, []string{"a", "c", "F.TXT"}) {
			t.Fatalf("the root holds %v", got)
		}
		// Another member's drive: bob's folder is not ann's to know of, until
		// bob shares it; then it is known, and still no place for ann's node.
		theirs := r.mkdir("bob", 0, "bob's")
		if _, err := r.d.Move(r.ctx, ann, c, theirs); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a move into a folder the caller may not know of: %v", err)
		}
		r.share("bob", theirs, "ann", drive.AccessWrite)
		if _, err := r.d.Move(r.ctx, ann, c, theirs); !errors.Is(err, drive.ErrOtherDrive) {
			t.Fatalf("a move into another member's drive: %v", err)
		}
		if _, err := r.d.Move(r.ctx, bob, theirs, a); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("bob moving into ann's private folder: %v", err)
		}
		r.figures("ann")
		r.figures("bob")
	})
}

// TestASharedFolder: what a reader, a writer and another member may do in
// practice, through the operations; who owns what a writer adds; what a
// share means when things move; and when a removed share or a disabled
// member takes effect.
func TestASharedFolder(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann, rae, wim, zoe := r.who("ann"), r.who("rae"), r.who("wim"), r.who("zoe")
		team := r.mkdir("ann", 0, "team")
		private := r.mkdir("ann", 0, "private")
		secret := r.put("ann", private, "secret.txt", 5)
		plan := r.put("ann", team, "plan.txt", 7)
		r.share("ann", team, "rae", drive.AccessRead)
		r.share("ann", team, "wim", drive.AccessWrite)

		// List, read: the owner, the reader and the writer; nobody else.
		for _, who := range []string{"ann", "rae", "wim"} {
			if got := r.names(who, team); !equal(got, []string{"plan.txt"}) {
				t.Fatalf("%s lists %v in team", who, got)
			}
		}
		if _, err := r.d.List(r.ctx, zoe, drive.ListFolder, team, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("another member listing the folder: %v", err)
		}
		// What is not shared is "no such file" to all three, as a node that
		// does not exist is: the same refusal.
		for _, who := range []int64{rae, wim, zoe} {
			for _, id := range []int64{private, secret.ID, 424242} {
				if _, err := r.d.List(r.ctx, who, drive.ListFolder, id, ""); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("member %d listing %d: %v", who, id, err)
				}
				if _, err := r.d.Rename(r.ctx, who, id, "x"); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("member %d renaming %d: %v", who, id, err)
				}
				if err := r.d.Trash(r.ctx, who, id); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("member %d trashing %d: %v", who, id, err)
				}
				if _, err := r.d.Shares(r.ctx, who, id); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("member %d asking who %d is shared with: %v", who, id, err)
				}
				if _, err := r.begin(map[int64]string{rae: "rae", wim: "wim", zoe: "zoe"}[who], drive.Upload{Folder: id, Name: "x", Size: 1}); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("member %d uploading into %d: %v", who, id, err)
				}
			}
		}

		// A reader changes nothing.
		if _, err := r.d.AddFolder(r.ctx, rae, team, "x"); !errors.Is(err, drive.ErrNotYours) {
			t.Fatalf("a reader adding a folder: %v", err)
		}
		if _, err := r.d.Rename(r.ctx, rae, plan.ID, "x"); !errors.Is(err, drive.ErrNotYours) {
			t.Fatalf("a reader renaming: %v", err)
		}
		if _, err := r.begin("rae", drive.Upload{Folder: team, Name: "x", Size: 1}); !errors.Is(err, drive.ErrNotYours) {
			t.Fatalf("a reader uploading: %v", err)
		}
		if _, err := r.begin("rae", drive.Upload{File: plan.ID, Size: 1}); !errors.Is(err, drive.ErrNotYours) {
			t.Fatalf("a reader replacing a file: %v", err)
		}

		// A writer adds, renames and moves within. What it adds is the folder
		// owner's, and counts in the owner's drive.
		sub, err := r.d.AddFolder(r.ctx, wim, team, "sub")
		if err != nil {
			t.Fatal(err)
		}
		notes := r.put("wim", team, "notes.txt", 11)
		if _, err := r.d.Rename(r.ctx, wim, plan.ID, "plan-2.txt"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Move(r.ctx, wim, plan.ID, sub.ID); err != nil {
			t.Fatal(err)
		}
		l, err := r.d.List(r.ctx, ann, drive.ListFolder, team, "")
		if err != nil || len(l.Nodes) != 2 {
			t.Fatalf("ann's list of team: %+v, %v", l, err)
		}
		for _, e := range l.Nodes {
			if !e.Mine || e.AddedBy != "wim" || e.Owner != "" {
				t.Errorf("what wim added, as ann sees it: %+v", e)
			}
		}
		if q := r.figures("wim"); q.Used != 0 || q.Nodes != 0 {
			t.Fatalf("the writer's own drive was charged: %+v", q)
		}
		r.holds("ann", 5+7+11, 0)

		// A writer does not share on, trash, purge, restore, rename the folder
		// it was given, or move a node out of it.
		for what, err := range map[string]error{
			"sharing on":                    r.d.SetShare(r.ctx, wim, team, "zoe", drive.AccessRead),
			"sharing a node under it on":    r.d.SetShare(r.ctx, wim, notes.ID, "zoe", drive.AccessRead),
			"putting a node in the trash":   r.d.Trash(r.ctx, wim, notes.ID),
			"purging":                       r.d.Purge(r.ctx, wim, notes.ID, false),
			"purging old contents":          r.d.Purge(r.ctx, wim, notes.ID, true),
			"moving a node out to the root": second(r.d.Move(r.ctx, wim, notes.ID, 0)),
			"renaming the folder given":     second(r.d.Rename(r.ctx, wim, team, "ours")),
			"moving the folder given":       second(r.d.Move(r.ctx, wim, team, sub.ID)),
			"restoring":                     second(r.d.Restore(r.ctx, wim, notes.ID)),
			"asking who it is shared with":  second(r.d.Shares(r.ctx, wim, team)),
		} {
			if !errors.Is(err, drive.ErrNotYours) {
				t.Errorf("a writer %s: %v", what, err)
			}
		}

		// A node moved out of the shared folder is no longer shared; one
		// moved in is.
		if _, err := r.d.Move(r.ctx, ann, notes.ID, private); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Rename(r.ctx, wim, notes.ID, "x"); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a node moved out of the shared folder: %v", err)
		}
		if _, err := r.d.Move(r.ctx, ann, secret.ID, team); err != nil {
			t.Fatal(err)
		}
		if got := r.names("rae", team); !equal(got, []string{"secret.txt", "sub"}) {
			t.Fatalf("the reader lists %v after a node moved in", got)
		}

		// The way down to a listed folder starts at the folder shared: the
		// folders above it are the owner's to know.
		outer := r.mkdir("ann", 0, "outer")
		if _, err := r.d.Move(r.ctx, ann, team, outer); err != nil {
			t.Fatal(err)
		}
		l, err = r.d.List(r.ctx, rae, drive.ListFolder, sub.ID, "")
		if err != nil || len(l.Path) != 2 || l.Path[0].Name != "team" || l.Path[1].Name != "sub" {
			t.Fatalf("the reader's way down to sub: %+v, %v", l.Path, err)
		}
		if l.Nodes[0].Owner != "ann" || l.Nodes[0].Mine || l.Nodes[0].Write {
			t.Fatalf("a node of ann's as the reader sees it: %+v", l.Nodes[0])
		}
		l, _ = r.d.List(r.ctx, ann, drive.ListFolder, sub.ID, "")
		if len(l.Path) != 3 || l.Path[0].Name != "outer" {
			t.Fatalf("the owner's way down to sub: %+v", l.Path)
		}
		l, _ = r.d.List(r.ctx, wim, drive.ListFolder, sub.ID, "")
		if !l.Nodes[0].Write || l.Nodes[0].Mine {
			t.Fatalf("a node of ann's as the writer sees it: %+v", l.Nodes[0])
		}

		// What is shared with a member is listed for them; a share gives
		// nothing while its node is in the trash.
		l, err = r.d.List(r.ctx, rae, drive.ListShared, 0, "")
		if err != nil || len(l.Nodes) != 1 || l.Nodes[0].ID != team || l.Nodes[0].Owner != "ann" {
			t.Fatalf("what is shared with the reader: %+v, %v", l, err)
		}
		r.must(r.d.Trash(r.ctx, ann, outer))
		if l, _ := r.d.List(r.ctx, rae, drive.ListShared, 0, ""); len(l.Nodes) != 0 {
			t.Fatalf("a share in the trash is listed: %+v", l.Nodes)
		}
		if _, err := r.d.List(r.ctx, wim, drive.ListFolder, team, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a shared folder in the trash, as its writer finds it: %v", err)
		}
		if _, err := r.d.Restore(r.ctx, ann, outer); err != nil {
			t.Fatal(err)
		}

		// A disabled member's shares give nothing while the member is
		// disabled, and all of it again once enabled.
		r.disable("wim", true)
		if _, err := r.d.List(r.ctx, wim, drive.ListFolder, team, ""); !errors.Is(err, drive.ErrNotMember) {
			t.Fatalf("a disabled member listing: %v", err)
		}
		if _, err := r.d.AddFolder(r.ctx, wim, team, "x"); !errors.Is(err, drive.ErrNotMember) {
			t.Fatalf("a disabled member adding: %v", err)
		}
		if err := r.d.SetShare(r.ctx, ann, team, "wim", drive.AccessRead); !errors.Is(err, drive.ErrNoMember) {
			t.Fatalf("sharing with a disabled member: %v", err)
		}
		r.disable("wim", false)
		if _, err := r.d.AddFolder(r.ctx, wim, team, "back"); err != nil {
			t.Fatalf("an enabled member's share: %v", err)
		}

		// Removing a share takes effect at the next thing asked.
		r.share("ann", team, "wim", drive.AccessNone)
		if _, err := r.d.AddFolder(r.ctx, wim, team, "x"); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("after the share was removed: %v", err)
		}
		// An administrator is a member like any other: the role gives nothing.
		adm := r.admin("adm")
		if _, err := r.d.List(r.ctx, adm, drive.ListFolder, team, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("an administrator listing a member's folder: %v", err)
		}
		if _, err := r.d.Rename(r.ctx, adm, secret.ID, "x"); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("an administrator renaming a member's file: %v", err)
		}
		r.figures("ann")
	})
}

func second[T any](_ T, err error) error { return err }

// TestSharingRules: with a named, enabled member who is not the owner; to
// read, to change, or not at all; with so many members and no more; and a
// share set again replaces the one before.
func TestSharingRules(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		f := r.mkdir("ann", 0, "f")
		r.who("bob")
		for what, c := range map[string]struct {
			member, access string
			want           error
		}{
			"with nobody of that name": {"nobody", drive.AccessRead, drive.ErrNoMember},
			"with its owner":           {"ann", drive.AccessRead, drive.ErrBadShare},
			"in no known way":          {"bob", "admin", drive.ErrBadShare},
			"in no way at all":         {"bob", "", drive.ErrBadShare},
		} {
			if err := r.d.SetShare(r.ctx, ann, f, c.member, c.access); !errors.Is(err, c.want) {
				t.Errorf("sharing %s: %v", what, err)
			}
		}
		r.share("ann", f, "bob", drive.AccessRead)
		r.share("ann", f, "bob", drive.AccessWrite) // the same member again: replaced
		r.share("ann", f, "cat", drive.AccessRead)
		r.who("dan")
		if err := r.d.SetShare(r.ctx, ann, f, "dan", drive.AccessRead); !errors.Is(err, drive.ErrTooManyShares) {
			t.Fatalf("a third member, of two: %v", err)
		}
		r.share("ann", f, "cat", drive.AccessWrite) // one who holds a share may have it changed at the limit
		got, err := r.d.Shares(r.ctx, ann, f)
		if err != nil || len(got) != 2 || got[0] != (drive.Shared{Member: "bob", Access: drive.AccessWrite}) || got[1] != (drive.Shared{Member: "cat", Access: drive.AccessWrite}) {
			t.Fatalf("the shares: %+v, %v", got, err)
		}
		r.share("ann", f, "bob", drive.AccessNone)
		r.share("ann", f, "bob", drive.AccessNone) // ending a share that is not there is done
		r.share("ann", f, "dan", drive.AccessRead)
		if got, _ := r.d.Shares(r.ctx, ann, f); len(got) != 2 || got[0].Member != "cat" || got[1].Member != "dan" {
			t.Fatalf("the shares after one ended: %+v", got)
		}
		// Nothing in the trash is shared.
		r.must(r.d.Trash(r.ctx, ann, f))
		if err := r.d.SetShare(r.ctx, ann, f, "bob", drive.AccessRead); !errors.Is(err, drive.ErrTrashed) {
			t.Fatalf("sharing what is in the trash: %v", err)
		}
	})
}

// TestListsArePages: a folder is never answered whole; each page continues
// where the one before ended, in the order of the folded names.
func TestListsArePages(t *testing.T) {
	each(t, func() drive.Limits { l := small(); l.FolderNodes, l.DriveNodes = 20, 50; return l }(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		in := r.mkdir("ann", 0, "in")
		for _, name := range []string{"delta", "Alpha", "charlie", "Bravo", "echo", "Foxtrot", "golf"} {
			r.mkdir("ann", in, name)
		}
		l, err := r.d.List(r.ctx, ann, drive.ListFolder, in, "")
		if err != nil || len(l.Nodes) != 3 || l.Next == "" {
			t.Fatalf("the first page: %+v, %v", l, err)
		}
		if got := r.names("ann", in); !equal(got, []string{"Alpha", "Bravo", "charlie", "delta", "echo", "Foxtrot", "golf"}) {
			t.Fatalf("the pages together: %v", got)
		}
		// The trash and what is shared are pages too.
		for _, name := range []string{"Alpha", "Bravo", "charlie", "delta"} {
			l, _ := r.d.List(r.ctx, ann, drive.ListFolder, in, "")
			for _, e := range l.Nodes {
				if e.Name == name {
					r.must(r.d.Trash(r.ctx, ann, e.ID))
				}
			}
		}
		var seen []string
		after := ""
		for pages := 0; ; pages++ {
			l, err := r.d.List(r.ctx, ann, drive.ListTrash, 0, after)
			if err != nil || pages > 3 {
				t.Fatalf("the trash, page %d: %v", pages, err)
			}
			for _, e := range l.Nodes {
				seen = append(seen, e.Name)
				if e.Trashed == 0 || e.Write {
					t.Errorf("a node in the trash: %+v", e)
				}
			}
			if after = l.Next; after == "" {
				break
			}
		}
		if len(seen) != 4 {
			t.Fatalf("the trash holds %v", seen)
		}
		if _, err := r.d.List(r.ctx, ann, "everything", 0, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a list of no known kind: %v", err)
		}
		f := r.put("ann", in, "a file", 1)
		if _, err := r.d.List(r.ctx, ann, drive.ListFolder, f.ID, ""); !errors.Is(err, drive.ErrNotAFolder) {
			t.Fatalf("listing a file: %v", err)
		}
	})
}

// TestTheTrash: removing is putting in the trash. What is there keeps
// counting against the quota and gives its name back to the folder; it is
// restored whole, into the folder it was in, or purged, which gives the
// space back. Only the owner does any of it.
func TestTheTrash(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		box := r.mkdir("ann", 0, "box")
		inner := r.mkdir("ann", box, "inner")
		a := r.put("ann", box, "a.txt", 10)
		b := r.put("ann", inner, "b.txt", 20)
		r.holds("ann", 30, 0)

		// Not in the trash: nothing to restore, nothing to purge.
		if _, err := r.d.Restore(r.ctx, ann, a.ID); !errors.Is(err, drive.ErrNotTrashed) {
			t.Fatalf("restoring what is not in the trash: %v", err)
		}
		if err := r.d.Purge(r.ctx, ann, a.ID, false); !errors.Is(err, drive.ErrNotTrashed) {
			t.Fatalf("purging what is not in the trash: %v", err)
		}
		if err := r.d.Purge(r.ctx, ann, 0, false); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("purging the root: %v", err)
		}

		// In the trash: still counted, its name free, and nothing done to it
		// but restoring and purging.
		r.must(r.d.Trash(r.ctx, ann, a.ID))
		r.holds("ann", 30, 0)
		if u, _ := r.d.QuotaOf(r.ctx, ann); u.Trash != 10 || u.Used != 30 {
			t.Fatalf("the figures with a file in the trash: %+v", u)
		}
		if got := r.names("ann", box); !equal(got, []string{"inner"}) {
			t.Fatalf("box holds %v with a.txt in the trash", got)
		}
		if err := r.d.Trash(r.ctx, ann, a.ID); !errors.Is(err, drive.ErrTrashed) {
			t.Fatalf("trashing twice: %v", err)
		}
		if _, err := r.d.Rename(r.ctx, ann, a.ID, "x"); !errors.Is(err, drive.ErrTrashed) {
			t.Fatalf("renaming in the trash: %v", err)
		}
		if _, err := r.d.Move(r.ctx, ann, a.ID, inner); !errors.Is(err, drive.ErrTrashed) {
			t.Fatalf("moving out of the trash: %v", err)
		}
		// A second a.txt takes the name; the first then has no place to come
		// back to until the name is free.
		again := r.put("ann", box, "A.TXT", 1)
		if _, err := r.d.Restore(r.ctx, ann, a.ID); !errors.Is(err, drive.ErrNameTaken) {
			t.Fatalf("restoring onto a taken name: %v", err)
		}
		if _, err := r.d.Rename(r.ctx, ann, again.ID, "other.txt"); err != nil {
			t.Fatal(err)
		}
		if n, err := r.d.Restore(r.ctx, ann, a.ID); err != nil || n.Trashed != 0 {
			t.Fatalf("restoring: %+v, %v", n, err)
		}

		// A folder goes with what is under it, and nothing goes into it or
		// moves within it meanwhile.
		r.must(r.d.Trash(r.ctx, ann, box))
		if u, _ := r.d.QuotaOf(r.ctx, ann); u.Trash != 31 {
			t.Fatalf("the trash holds %d bytes, want 31", u.Trash)
		}
		for what, err := range map[string]error{
			"listing a folder in the trash":        second(r.d.List(r.ctx, ann, drive.ListFolder, inner, "")),
			"a folder into a folder in the trash":  second(r.d.AddFolder(r.ctx, ann, inner, "x")),
			"an upload into a folder in the trash": second(r.begin("ann", drive.Upload{Folder: inner, Name: "x", Size: 1})),
			"replacing a file in the trash":        second(r.begin("ann", drive.Upload{File: b.ID, Size: 1})),
			"a move into a folder in the trash":    second(r.d.Move(r.ctx, ann, r.mkdir("ann", 0, "late"), inner)),
			"trashing what is in the trash":        r.d.Trash(r.ctx, ann, b.ID),
		} {
			if !errors.Is(err, drive.ErrTrashed) {
				t.Errorf("%s: %v", what, err)
			}
		}
		if _, err := r.d.Restore(r.ctx, ann, b.ID); !errors.Is(err, drive.ErrFolderTrashed) {
			t.Fatalf("restoring a node whose folder is in the trash: %v", err)
		}
		// Purging one file of it gives that file's bytes back; purging the
		// folder gives the rest, and every node of it is gone.
		r.must(r.d.Purge(r.ctx, ann, b.ID, false))
		r.holds("ann", 11, 0)
		r.must(r.d.Purge(r.ctx, ann, box, false))
		r.holds("ann", 0, 0)
		if q := r.figures("ann"); q.Nodes != 1 { // "late"
			t.Fatalf("%d nodes are left, want 1", q.Nodes)
		}
		if err := r.d.Purge(r.ctx, ann, box, false); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("purging what is gone: %v", err)
		}
		if l, _ := r.d.List(r.ctx, ann, drive.ListTrash, 0, ""); len(l.Nodes) != 0 {
			t.Fatalf("the trash still lists %+v", l.Nodes)
		}
	})
}

// TestAnAdministratorsPart: an administrator sets a member's quota, never
// below what the drive holds; sees each drive's size; and removes a drive
// whole, after which its member can be removed. None of it reads a name.
func TestAnAdministratorsPart(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		adm, ann := r.admin("adm"), r.who("ann")
		in := r.mkdir("ann", 0, "in")
		f := r.put("ann", in, "a.txt", 400)
		r.share("ann", in, "bob", drive.AccessWrite)
		sending := r.sent("ann", drive.Upload{Folder: in, Name: "b.txt", Size: 300})

		if _, err := r.d.SetQuota(r.ctx, adm, "nobody", 10); !errors.Is(err, drive.ErrNoMember) {
			t.Fatalf("a quota for nobody: %v", err)
		}
		if _, err := r.d.SetQuota(r.ctx, adm, "ann", 699); !errors.Is(err, drive.ErrQuotaInUse) {
			t.Fatalf("a quota below what the drive holds and has reserved: %v", err)
		}
		u, err := r.d.SetQuota(r.ctx, adm, "ann", 700)
		if err != nil || u.Allowed != 700 || u.Used != 400 || u.Reserved != 300 {
			t.Fatalf("a quota of exactly what it holds: %+v, %v", u, err)
		}
		if _, err := r.begin("ann", drive.Upload{Folder: in, Name: "c.txt", Size: 1}); !errors.Is(err, drive.ErrQuotaFull) {
			t.Fatalf("one byte more than the quota: %v", err)
		}
		// A member who never used the drive gets a row with the quota set.
		if u, err := r.d.SetQuota(r.ctx, adm, "bob", 123); err != nil || u.Allowed != 123 {
			t.Fatalf("a quota for a member with no drive yet: %+v, %v", u, err)
		}
		all, err := r.d.Usages(r.ctx)
		if err != nil || len(all) != 2 || all[0].Member != "ann" || all[0].Used != 400 || all[0].Nodes != 2 || all[1].Member != "bob" || all[1].Allowed != 123 {
			t.Fatalf("each drive's size: %+v, %v", all, err)
		}

		// A member with a drive is not removed; one whose drive was removed is.
		// The refusal says what is in the way, when it is only a folder or only
		// an upload under way too.
		r.mkdir("dan", 0, "a folder")
		if err := r.st.Users().RemoveUser(r.ctx, r.who("dan")); !errors.Is(err, auth.ErrHasDrive) {
			t.Fatalf("removing a member with only a folder: %v", err)
		}
		if err := r.st.Users().RemoveUser(r.ctx, ann); !errors.Is(err, auth.ErrHasDrive) {
			t.Fatalf("removing a member with a drive: %v", err)
		}
		if _, err := r.begin("cat", drive.Upload{Name: "c.txt", Size: 0}); err != nil {
			t.Fatal(err)
		}
		if err := r.st.Users().RemoveUser(r.ctx, r.who("cat")); !errors.Is(err, auth.ErrHasDrive) {
			t.Fatalf("removing a member whose upload is under way: %v", err)
		}
		if err := r.d.RemoveDrive(r.ctx, adm, "nobody"); !errors.Is(err, drive.ErrNoMember) {
			t.Fatalf("removing nobody's drive: %v", err)
		}
		r.must(r.d.RemoveDrive(r.ctx, adm, "ann"))
		r.holds("ann", 0, 0)
		if q := r.figures("ann"); q.Nodes != 0 || q.Allowed != 700 {
			t.Fatalf("the drive after it was removed: %+v", q)
		}
		// Every content of it is dead: its key is erased, and its sender is
		// refused at its next word.
		if err := r.d.Renew(r.ctx, sending.Content, sending.Attempt); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a renewal after the drive was removed: %v", err)
		}
		if c, ok := r.content(sending.Content); !ok || c.State != drive.Dead {
			t.Fatalf("the upload under way: %+v", c)
		}
		if _, err := r.d.List(r.ctx, r.who("bob"), drive.ListFolder, in, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("the shared folder of a removed drive: %v", err)
		}
		if _, err := r.d.Rename(r.ctx, ann, f.ID, "x"); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a file of a removed drive: %v", err)
		}
		r.must(r.st.Users().RemoveUser(r.ctx, ann))
	})
}

// TestATransactionsFirstFailureEndsIt: after the store fails inside a
// transaction, every call of it does nothing and answers zero values, and the
// transaction leaves nothing, whatever its rule went on to answer.
func TestATransactionsFirstFailureEndsIt(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		kept := r.mkdir("ann", 0, "kept")
		var made, after drive.Node
		var found, taken bool
		err := r.drives().Change(r.ctx, ann, 1, func(tx drive.Tx) error {
			made, _ = tx.AddNode(drive.Node{Owner: ann, Kind: drive.KindFolder, Name: "lost", Created: 1, Changed: 1})
			tx.SetShare(drive.Share{Node: made.ID, Member: 999999}) // no such member: the store refuses
			_, found = tx.Node(kept)
			after, taken = tx.AddNode(drive.Node{Owner: ann, Kind: drive.KindFolder, Name: "later", Created: 1, Changed: 1})
			q := tx.Quota()
			q.Nodes = 99
			tx.SetQuota(q)
			return nil // the rule saw nothing wrong
		})
		if err == nil || made.ID == 0 {
			t.Fatalf("a transaction whose store failed was committed: the folder %+v, %v", made, err)
		}
		if found || taken || after.ID != 0 {
			t.Fatalf("after the failure: a node was found (%v), a name taken (%v), a node made (%+v)", found, taken, after)
		}
		if got := r.names("ann", 0); !equal(got, []string{"kept"}) {
			t.Fatalf("the drive holds %v after a failed transaction", got)
		}
		if q := r.figures("ann"); q.Nodes != 1 {
			t.Fatalf("the drive counts %d nodes after a failed transaction", q.Nodes)
		}
		// The rule's own refusal leaves nothing either, and is what is answered.
		err = r.drives().Change(r.ctx, ann, 1, func(tx drive.Tx) error {
			tx.AddNode(drive.Node{Owner: ann, Kind: drive.KindFolder, Name: "refused", Created: 1, Changed: 1})
			return drive.ErrNotYours
		})
		if !errors.Is(err, drive.ErrNotYours) || !equal(r.names("ann", 0), []string{"kept"}) {
			t.Fatalf("a refused transaction: %v; the drive holds %v", err, r.names("ann", 0))
		}
		// A view fails the same way, and a cancelled call is a failure.
		gone, cancel := context.WithCancel(r.ctx)
		cancel()
		if err := r.drives().View(gone, func(rd drive.Reads) error { rd.Node(kept); return nil }); err == nil {
			t.Fatal("a view of a cancelled call answered")
		}
		if _, err := r.d.AddFolder(gone, ann, 0, "x"); err == nil {
			t.Fatal("a change of a cancelled call answered")
		}
	})
}

// TestAShareWithADisabledMemberCanBeEnded: it gives nothing while they are
// disabled, and would again once they are enabled. It is not given or changed
// meanwhile, and a disabled member with no share is as one who is not there.
func TestAShareWithADisabledMemberCanBeEnded(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann, dir := r.who("ann"), r.mkdir("ann", 0, "dir")
		r.share("ann", dir, "bob", drive.AccessWrite)
		r.who("cat")
		r.disable("bob", true)
		r.disable("cat", true)
		for _, access := range []string{drive.AccessRead, drive.AccessWrite} {
			r.is(r.d.SetShare(r.ctx, ann, dir, "bob", access), drive.ErrNoMember)
		}
		r.is(r.d.SetShare(r.ctx, ann, dir, "cat", drive.AccessNone), drive.ErrNoMember)
		if s, err := r.d.Shares(r.ctx, ann, dir); err != nil || len(s) != 1 || s[0].Access != drive.AccessWrite {
			t.Fatalf("before it is ended: %+v, %v", s, err)
		}
		r.must(r.d.SetShare(r.ctx, ann, dir, "bob", drive.AccessNone))
		if s, err := r.d.Shares(r.ctx, ann, dir); err != nil || len(s) != 0 {
			t.Errorf("after it: %+v, %v", s, err)
		}
		r.disable("bob", false)
		if l, err := r.d.List(r.ctx, r.who("bob"), drive.ListShared, 0, ""); err != nil || len(l.Nodes) != 0 {
			t.Errorf("enabled again, bob has %+v, %v", l.Nodes, err)
		}
	})
}
