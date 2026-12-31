package drive_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// tree says a member's drive as paths, folders ending in "/", the trash after
// "#".
func (r *rig) tree(name string) string {
	r.t.Helper()
	var out []string
	var in func(id int64, at string)
	in = func(id int64, at string) {
		l, err := r.d.List(r.ctx, r.who(name), "", id, "")
		r.must(err)
		for _, n := range l.Nodes {
			if n.Kind == drive.KindFolder {
				out = append(out, at+n.Name+"/")
				in(n.ID, at+n.Name+"/")
				continue
			}
			out = append(out, at+n.Name)
		}
	}
	in(0, "")
	l, err := r.d.List(r.ctx, r.who(name), "trash", 0, "")
	r.must(err)
	for _, n := range l.Nodes {
		out = append(out, "#"+n.Name)
	}
	return strings.Join(out, " ")
}

func wide() drive.Limits {
	l := small()
	l.FolderNodes, l.DriveNodes, l.Page = 6, 100, 50
	return l
}

func TestAFolderIsMadeByPath(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		r.mkdir("ann", 0, "Docs")
		r.put("ann", 0, "file", 1)
		give, look := r.mkdir("bob", 0, "Give"), r.mkdir("bob", 0, "Look")
		r.share("bob", give, "ann", "write")
		r.share("bob", look, "ann", "read")
		w, _ := r.device("ann", drive.NewDevice{Write: true})
		ro, _ := r.device("ann", drive.NewDevice{})
		by := drive.Credential{Device: w.ID}
		for _, c := range []struct {
			path string
			want error
		}{
			{"My files/Docs/cafe\u0301", nil},
			{"My files/New", nil},
			{"Shared with me/bob/Give/Theirs", nil},
			{"My files/docs", drive.ErrNameTaken},
			{"My files/file", drive.ErrNameTaken},
			{"My files/none/x", drive.ErrNoParent},
			{"My files/file/x", drive.ErrNoParent},
			{"Shared with me/bob/Look/x", drive.ErrNotYours},
			{"Shared with me/bob/x", drive.ErrNotYours},
			{"Shared with me/x", drive.ErrNotYours},
			{"x", drive.ErrNotYours},
			{"My files", drive.ErrNotYours},
			{"", drive.ErrNotYours},
		} {
			if err := r.d.MakeAt(r.ctx, ann, by, names(c.path), drive.Conditions{}); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
				t.Errorf("%q: %v, want %v", c.path, err, c.want)
			}
		}
		if err := r.d.MakeAt(r.ctx, ann, drive.Credential{Device: ro.ID}, names("My files/ro"), drive.Conditions{}); !errors.Is(err, drive.ErrNotYours) {
			t.Errorf("a device that reads: %v", err)
		}
		if got := r.tree("ann"); got != "Docs/ Docs/caf\u00e9/ file New/" {
			t.Errorf("ann's: %s", got)
		}
		if got := r.tree("bob"); got != "Give/ Give/Theirs/ Look/" {
			t.Errorf("bob's: %s", got)
		}
		r.figures("ann")
		r.figures("bob")
		// the bounds are the page's
		deep := "My files/Docs/caf\u00e9"
		for i := 0; i < 2; i++ {
			deep += "/d"
			r.must(r.d.MakeAt(r.ctx, ann, by, names(deep), drive.Conditions{}))
		}
		if err := r.d.MakeAt(r.ctx, ann, by, names(deep+"/d"), drive.Conditions{}); !errors.Is(err, drive.ErrTooDeep) {
			t.Errorf("a fifth level: %v", err)
		}
		for i := range 4 {
			err := r.d.MakeAt(r.ctx, ann, by, names("My files/n"+string(rune('a'+i))), drive.Conditions{})
			if want := map[bool]error{true: nil, false: drive.ErrFolderFull}[i < 3]; !errors.Is(err, want) {
				t.Errorf("folder %d of the root: %v", 4+i, err)
			}
		}
	})
}

func TestAPathIsPutInTheTrash(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		docs := r.mkdir("ann", 0, "Docs")
		r.put("ann", docs, "a", 1)
		r.put("ann", 0, "b", 1)
		give := r.mkdir("bob", 0, "Give")
		r.put("bob", give, "g", 1)
		r.share("bob", give, "ann", "write")
		w, _ := r.device("ann", drive.NewDevice{Write: true})
		ro, _ := r.device("ann", drive.NewDevice{})
		bound, _ := r.device("ann", drive.NewDevice{Folder: docs, Write: true})
		by := drive.Credential{Device: w.ID}
		for path, want := range map[string]error{"": drive.ErrNotYours, "My files": drive.ErrNotYours, "Shared with me/bob": drive.ErrNotYours, "Shared with me/bob/Give": drive.ErrNotYours,
			"Shared with me/bob/Give/g": drive.ErrNotYours, "My files/none": drive.ErrNotFound} {
			if err := r.d.TrashAt(r.ctx, ann, by, names(path), false, drive.Conditions{}); !errors.Is(err, want) {
				t.Errorf("%q: %v, want %v", path, err, want)
			}
		}
		if err := r.d.TrashAt(r.ctx, ann, drive.Credential{Device: ro.ID}, names("My files/b"), false, drive.Conditions{}); !errors.Is(err, drive.ErrNotYours) {
			t.Errorf("a device that reads: %v", err)
		}
		if err := r.d.TrashAt(r.ctx, ann, drive.Credential{Device: bound.ID}, nil, false, drive.Conditions{}); !errors.Is(err, drive.ErrNotYours) {
			t.Errorf("a device's own root: %v", err)
		}
		r.must(r.d.TrashAt(r.ctx, ann, drive.Credential{Device: bound.ID}, names("a"), false, drive.Conditions{}))
		r.must(r.d.TrashAt(r.ctx, ann, by, names("My files/Docs"), false, drive.Conditions{}))
		if got := r.tree("ann"); got != "b #Docs #a" && got != "b #a #Docs" {
			t.Errorf("ann's: %s", got)
		}
		if err := r.d.TrashAt(r.ctx, ann, drive.Credential{Device: bound.ID}, names("a"), false, drive.Conditions{}); !errors.Is(err, drive.ErrNotFound) {
			t.Errorf("a device whose folder is in the trash: %v", err)
		}
	})
}

func TestAPathIsGivenAnother(t *testing.T) {
	const before = "A/ A/In/ A/In/deep A/x B/ y"
	for name, c := range map[string]struct {
		from, to  string
		overwrite bool
		want      error
		made      bool
		tree      string
	}{
		"a new name":                 {"My files/y", "My files/z", false, nil, true, "A/ A/In/ A/In/deep A/x B/ z"},
		"another case":               {"My files/y", "My files/Y", false, nil, true, "A/ A/In/ A/In/deep A/x B/ Y"},
		"its own name":               {"My files/y", "My files/y", false, nil, false, before},
		"another folder":             {"My files/y", "My files/B/y", false, nil, true, "A/ A/In/ A/In/deep A/x B/ B/y"},
		"both, a folder":             {"My files/A/In", "My files/B/Out", false, nil, true, "A/ A/x B/ B/Out/ B/Out/deep y"},
		"over a file":                {"My files/y", "My files/A/x", true, nil, false, "A/ A/In/ A/In/deep A/x B/ #x"},
		"over a file, not asked to":  {"My files/y", "My files/A/x", false, drive.ErrCondition, false, before},
		"over a folder":              {"My files/y", "My files/A", true, drive.ErrNameTaken, false, before},
		"into itself":                {"My files/A", "My files/A/In/A", true, drive.ErrCycle, false, before},
		"where no folder is":         {"My files/y", "My files/none/y", true, drive.ErrNoParent, false, before},
		"what is not there":          {"My files/none", "My files/z", true, drive.ErrNotFound, false, before},
		"into another's drive":       {"My files/y", "Shared with me/bob/Give/y", true, drive.ErrOtherDrive, false, before},
		"out of another's drive":     {"Shared with me/bob/Give/g", "My files/g", true, drive.ErrOtherDrive, false, before},
		"to the root of a device":    {"My files/y", "y", true, drive.ErrNotYours, false, before},
		"a folder that is no node":   {"My files", "Mine", true, drive.ErrNotYours, false, before},
		"the one that was shared":    {"Shared with me/bob/Give", "Shared with me/bob/Took", true, drive.ErrNotYours, false, before},
		"within what was shared":     {"Shared with me/bob/Give/g", "Shared with me/bob/Give/Sub/h", false, nil, true, before},
		"over another's, in a share": {"Shared with me/bob/Give/g", "Shared with me/bob/Give/Sub/s", true, drive.ErrNotYours, false, before},
	} {
		t.Run(name, func(t *testing.T) {
			each(t, wide(), func(t *testing.T, r *rig) {
				ann := r.who("ann")
				a := r.mkdir("ann", 0, "A")
				r.mkdir("ann", 0, "B")
				r.put("ann", r.mkdir("ann", a, "In"), "deep", 1)
				r.put("ann", a, "x", 1)
				r.put("ann", 0, "y", 1)
				give := r.mkdir("bob", 0, "Give")
				r.put("bob", give, "g", 1)
				r.put("bob", r.mkdir("bob", give, "Sub"), "s", 1)
				r.share("bob", give, "ann", "write")
				v, _ := r.device("ann", drive.NewDevice{Write: true})
				theirs := r.tree("bob")
				made, err := r.d.MoveTo(r.ctx, ann, drive.Credential{Device: v.ID}, names(c.from), names(c.to), c.overwrite, drive.Conditions{})
				if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || made != c.made {
					t.Errorf("made %v, %v; want %v, %v", made, err, c.made, c.want)
				}
				if got := r.tree("ann"); got != c.tree {
					t.Errorf("ann's: %s\nwant:  %s", got, c.tree)
				}
				if got := r.tree("bob"); (got != theirs) != (name == "within what was shared") {
					t.Errorf("bob's: %s", got)
				}
				r.figures("ann")
				r.figures("bob")
			})
		})
	}
}

// A condition is compared with what its own path leads to, in the transaction
// of the change.
func TestAConditionIsOfItsOwnPath(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		r.mkdir("ann", 0, "A")
		x, y := r.put("ann", 0, "x", 1), r.put("ann", 0, "y", 1)
		mark := func(id int64) int64 { n, _ := r.node(id); return n.Content }
		v, _ := r.device("ann", drive.NewDevice{Write: true})
		by := drive.Credential{Device: v.ID}
		mx, my := mark(x.ID), mark(y.ID)
		px, py := names("My files/x"), names("My files/y")
		for what, c := range map[string]struct {
			c    drive.Conditions
			hold bool
		}{
			"none":                       {drive.Conditions{}, true},
			"its mark":                   {drive.Conditions{Must: []drive.Marks{{Path: px, Match: []int64{99, mx}}}}, true},
			"another's mark":             {drive.Conditions{Must: []drive.Marks{{Path: px, Match: []int64{my}}}}, false},
			"both of two":                {drive.Conditions{Must: []drive.Marks{{Path: px, Match: []int64{mx}}, {Path: py, Match: []int64{mx}}}}, false},
			"one of two":                 {drive.Conditions{Either: []drive.Marks{{Path: px, Match: []int64{my}}, {Path: py, Match: []int64{my}}}}, true},
			"neither of two":             {drive.Conditions{Either: []drive.Marks{{Path: px, Match: []int64{my}}, {Path: py, Match: []int64{mx}}}}, false},
			"that it is there":           {drive.Conditions{Must: []drive.Marks{{Path: px, Any: true}}}, true},
			"that a folder is there":     {drive.Conditions{Must: []drive.Marks{{Path: names("My files/A"), Any: true}}}, true},
			"a folder's mark":            {drive.Conditions{Must: []drive.Marks{{Path: names("My files/A"), Match: []int64{mx}}}}, false},
			"that it is not there":       {drive.Conditions{Must: []drive.Marks{{Path: px, NoneAny: true}}}, false},
			"that another isn't there":   {drive.Conditions{Must: []drive.Marks{{Path: names("My files/no"), NoneAny: true}}}, true},
			"a mark where nothing is":    {drive.Conditions{Must: []drive.Marks{{Path: names("My files/no"), Match: []int64{mx}}}}, false},
			"that it is not this one":    {drive.Conditions{Must: []drive.Marks{{Path: px, None: []int64{mx}}}}, false},
			"that it did not change":     {drive.Conditions{Must: []drive.Marks{{Path: px, Until: start}}}, true},
			"that it is older":           {drive.Conditions{Must: []drive.Marks{{Path: px, Until: start - 1}}}, false},
			"the age of what is gone":    {drive.Conditions{Must: []drive.Marks{{Path: names("My files/no"), Until: start}}}, false},
			"the age of what has none":   {drive.Conditions{Must: []drive.Marks{{Path: names("My files"), Until: 1}}}, true},
			"that it is not another one": {drive.Conditions{Must: []drive.Marks{{Path: px, None: []int64{my}}}}, true},
		} {
			// a change that changes nothing: x keeps its path
			if _, err := r.d.MoveTo(r.ctx, ann, by, px, px, true, c.c); (err == nil) != c.hold || err != nil && !errors.Is(err, drive.ErrCondition) {
				t.Errorf("%s: %v", what, err)
			}
			if !c.hold {
				if err := r.d.TrashAt(r.ctx, ann, by, px, false, c.c); !errors.Is(err, drive.ErrCondition) {
					t.Errorf("%s, to the trash: %v", what, err)
				}
			}
		}
		if err := r.d.TrashAt(r.ctx, ann, by, names("My files/A"), true, drive.Conditions{}); !errors.Is(err, drive.ErrCondition) {
			t.Errorf("a folder without what is in it: %v", err)
		}
		if got := r.tree("ann"); got != "A/ x y" {
			t.Errorf("a condition that did not hold changed something: %s", got)
		}
	})
}
