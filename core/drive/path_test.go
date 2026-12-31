package drive_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

func names(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

func TestTheDriveByPath(t *testing.T) {
	limits := small()
	limits.FolderNodes, limits.DriveNodes = 50, 100
	for engine, r := range rigs(t, limits) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann, bob := r.who("ann"), r.who("bob")
			docs := r.mkdir("ann", 0, "Docs")
			tax := r.mkdir("ann", docs, "Tax")
			f := r.put("ann", tax, "a.txt", 3)
			r.put("ann", 0, "root.txt", 7)
			composed := r.put("ann", docs, "caf\u00e9.txt", 1)
			gone := r.mkdir("ann", docs, "Gone")
			r.put("ann", gone, "in it", 1)
			r.must(r.d.Trash(r.ctx, ann, gone))
			// bob shares two of one name, one that has the number's name, and a
			// file; and keeps the rest
			x, y := r.mkdir("bob", 0, "X"), r.mkdir("bob", 0, "Y")
			one, two := r.mkdir("bob", x, "Photos"), r.mkdir("bob", y, "Photos")
			three := r.mkdir("bob", 0, "Photos (2)")
			r.put("bob", one, "p1", 1)
			r.put("bob", two, "p2", 1)
			secret := r.put("bob", x, "secret", 1)
			for _, id := range []int64{one, two, three} {
				r.share("bob", id, "ann", "read")
			}
			v, _ := r.device("ann", drive.NewDevice{})
			by := drive.Credential{Device: v.ID}
			look := func(path string) (drive.Look, error) { return r.d.LookAt(r.ctx, ann, by, names(path), true, "") }
			in := func(path string) string {
				t.Helper()
				l, err := look(path)
				if err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				var got []string
				for _, n := range l.Nodes {
					s := n.Name
					if n.Folder {
						s += "/"
					}
					got = append(got, s)
				}
				if l.Next != "" {
					t.Errorf("%s goes on at %q", path, l.Next)
				}
				return strings.Join(got, " ")
			}
			for path, want := range map[string]string{
				"":                                 "My files/ Shared with me/",
				"My files":                         "Docs/ root.txt",
				"my FILES/docs":                    "caf\u00e9.txt Tax/",
				"My files/Docs/Tax":                "a.txt",
				"Shared with me":                   "bob/",
				"Shared with me/bob":               "Photos/ Photos (2)/ Photos (3)/",
				"Shared with me/bob/Photos":        "p1",
				"Shared with me/bob/Photos (3)":    "p2",
				"Shared with me/bob/Photos (2)":    "",
				"My files/Docs/cafe\u0301.txt":     "", // a file has nothing in it
				"My files/Docs/caf\u00e9.txt":      "",
				"Shared with me/BOB/photos (3)/P2": "",
			} {
				if got := in(path); got != want {
					t.Errorf("%q holds %q, want %q", path, got, want)
				}
			}
			for _, path := range []string{"nothing", "My files/nothing", "My files/Docs/Gone", "My files/Docs/Gone/in it", "My files/root.txt/x", "Shared with me/ann",
				"Shared with me/carl", "Shared with me/bob/X", "Shared with me/bob/secret", "Shared with me/bob/Photos (4)", "My files/Shared with me", "bob"} {
				if _, err := look(path); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("%q: %v", path, err)
				}
			}
			l, err := look("My files/Docs/Tax/a.txt")
			if err != nil || l.Folder || l.File != f.ID || l.Size != 3 || l.Content == 0 || l.Changed != r.now() || l.Made != r.now() || l.Room == nil {
				t.Errorf("a file: %+v, %v", l, err)
			}
			if l, _ := look("My files"); l.Room == nil || l.Room.Used != 12 || l.Room.Free != 3000-12 {
				t.Errorf("the member's room: %+v", l.Room)
			}
			for _, path := range []string{"Shared with me", "Shared with me/bob", "Shared with me/bob/Photos"} {
				if l, _ := look(path); l.Room != nil {
					t.Errorf("%s says another member's figures: %+v", path, l.Room)
				}
			}
			if s, _, err := r.d.ReadAt(r.ctx, ann, by, names("My files/Docs/cafe\u0301.txt")); err != nil || s.File != composed.ID {
				t.Errorf("a name with its accent apart: %+v, %v", s, err)
			}
			for _, path := range []string{"", "My files", "My files/Docs", "Shared with me/bob/secret", "My files/Docs/Gone/in it"} {
				if s, _, err := r.d.ReadAt(r.ctx, ann, by, names(path)); !errors.Is(err, drive.ErrNotFound) || s.Key != nil {
					t.Errorf("reading %q: %v", path, err)
				}
			}
			_ = secret
			// a share that ends takes what was under it
			r.must(r.d.SetShare(r.ctx, bob, one, "ann", "none"))
			if got := in("Shared with me/bob"); got != "Photos/ Photos (2)/" {
				t.Errorf("after the first share ended: %q", got)
			}
			if got := in("Shared with me/bob/Photos"); got != "p2" {
				t.Errorf("the one that was numbered: %q", got)
			}
			// what its owner put in the trash, itself or with the folder it is in,
			// is shared with nobody: its name is not said either
			r.must(r.d.Trash(r.ctx, bob, three))
			if got := in("Shared with me/bob"); got != "Photos/" {
				t.Errorf("after one went to the trash: %q", got)
			}
			r.must(r.d.Trash(r.ctx, bob, y))
			if got := in("Shared with me"); got != "" {
				t.Errorf("after the other's folder went too: %q", got)
			}
			if _, err := look("Shared with me/bob"); !errors.Is(err, drive.ErrNotFound) {
				t.Errorf("a member who shares nothing any more: %v", err)
			}
			r.must2(r.d.Restore(r.ctx, bob, y))
			if got := in("Shared with me/bob/Photos"); got != "p2" {
				t.Errorf("taken out of the trash again: %q", got)
			}
			r.disable("ann", true)
			if _, err := look(""); !errors.Is(err, drive.ErrNotMember) {
				t.Errorf("a disabled member: %v", err)
			}
		})
	}
}

// A device of one folder has it as its root, and no path leads out of it.
func TestADeviceOfOneFolderByPath(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			docs := r.mkdir("ann", 0, "Docs")
			r.put("ann", docs, "in", 1)
			r.put("ann", 0, "out", 1)
			theirs := r.mkdir("bob", 0, "Theirs")
			r.put("bob", theirs, "b", 1)
			r.share("bob", theirs, "ann", "read")
			mine, _ := r.device("ann", drive.NewDevice{Folder: docs})
			shared, _ := r.device("ann", drive.NewDevice{Folder: theirs})
			at := func(v drive.Device, path string) (string, error) {
				l, err := r.d.LookAt(r.ctx, ann, drive.Credential{Device: v.ID}, names(path), true, "")
				var got []string
				for _, n := range l.Nodes {
					got = append(got, n.Name)
				}
				return strings.Join(got, " "), err
			}
			if got, err := at(mine, ""); err != nil || got != "in" {
				t.Errorf("its root: %q, %v", got, err)
			}
			if got, err := at(shared, ""); err != nil || got != "b" {
				t.Errorf("a shared folder as its root: %q, %v", got, err)
			}
			for _, path := range []string{"My files", "Shared with me", "out", "Docs"} {
				if _, err := at(mine, path); !errors.Is(err, drive.ErrNotFound) {
					t.Errorf("%q: %v", path, err)
				}
			}
			r.must(r.d.SetShare(r.ctx, r.who("bob"), theirs, "ann", "none"))
			if _, err := at(shared, ""); !errors.Is(err, drive.ErrNotFound) {
				t.Errorf("the share ended: %v", err)
			}
			r.must(r.d.Trash(r.ctx, ann, docs))
			if _, err := at(mine, ""); !errors.Is(err, drive.ErrNotFound) {
				t.Errorf("its folder in the trash: %v", err)
			}
		})
	}
}

// Every node of a folder is on exactly one page, of a folder that is a node
// and of one that is not.
func TestAFolderPageByPage(t *testing.T) {
	limits := small()
	limits.FolderNodes, limits.DriveNodes = 50, 100
	for engine, r := range rigs(t, limits) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			big := r.mkdir("ann", 0, "Big")
			var want []string
			for i := range 11 {
				name := "n" + strconv.Itoa(10+i)
				r.mkdir("ann", big, name)
				want = append(want, name)
				id := r.mkdir("bob", 0, name)
				r.share("bob", id, "ann", "read")
			}
			v, _ := r.device("ann", drive.NewDevice{})
			for _, path := range []string{"My files/Big", "Shared with me/bob"} {
				var got []string
				for after, page := "", 0; ; page++ {
					l, err := r.d.LookAt(r.ctx, ann, drive.Credential{Device: v.ID}, names(path), true, after)
					if err != nil || len(l.Nodes) > limits.Page || page > 10 {
						t.Fatalf("%s, page %d: %d nodes, %v", path, page, len(l.Nodes), err)
					}
					for _, n := range l.Nodes {
						got = append(got, n.Name)
					}
					if after = l.Next; after == "" {
						break
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s: %v", path, got)
				}
			}
		})
	}
}

// Two names that differ in how an accent is composed are two names: each
// shared file is read by the name it is listed by, whichever was made first.
func TestEachListedNameIsItsOwnFile(t *testing.T) {
	limits := small()
	limits.FolderNodes, limits.DriveNodes = 50, 100
	for engine, r := range rigs(t, limits) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			v, _ := r.device("ann", drive.NewDevice{})
			by := drive.Credential{Device: v.ID}
			long := strings.Repeat("\u00e9", 120) + strings.Repeat("x", 11) + ".txt" // 255 bytes
			noEnding := strings.Repeat("n", drive.MaxName)
			oddEnding := "a." + strings.Repeat("e", drive.MaxName-2)
			for i, name := range []string{"caf\u00e9", "cafe\u0301", long, long, long, noEnding, noEnding, oddEnding, oddEnding} {
				in := r.mkdir("bob", 0, "in"+strconv.Itoa(i))
				f := r.put("bob", in, name, int64(i+1))
				r.share("bob", f.ID, "ann", "read")
				own := name
				if i < 2 {
					r.put("ann", 0, own, int64(i+1))
				}
			}
			for _, folder := range []string{"Shared with me/bob", "My files"} {
				var got []int64
				for after := ""; ; {
					l, err := r.d.LookAt(r.ctx, ann, by, names(folder), true, after)
					r.must(err)
					for _, n := range l.Nodes {
						if len(n.Name) > drive.MaxName || !drive.ValidName(n.Name) {
							t.Errorf("a name of %d bytes: %q", len(n.Name), n.Name)
						}
						s, _, err := r.d.ReadAt(r.ctx, ann, by, append(names(folder), n.Name))
						if err != nil || s.File != n.File || s.Size != n.Size {
							t.Errorf("%s: listed %q as %d, read %d, %v", folder, n.Name, n.File, s.File, err)
						}
						got = append(got, n.Size)
					}
					if after = l.Next; after == "" {
						break
					}
				}
				slices.Sort(got)
				if want := map[bool]int{true: 9, false: 2}[folder != "My files"]; len(got) != want || len(slices.Compact(got)) != want {
					t.Errorf("%s: %v", folder, got)
				}
			}
		})
	}
}
