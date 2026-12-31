package drive_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

type putRig struct {
	*rig
	by drive.Credential
}

// puts is a rig whose member ann has a device that writes.
func puts(r *rig) putRig {
	v, _ := r.device("ann", drive.NewDevice{Write: true})
	return putRig{r, drive.Credential{Device: v.ID}}
}

func (p putRig) begin(path string, size int64, c drive.Conditions) (drive.Claimed, error) {
	return p.d.BeginAt(p.ctx, p.who("ann"), p.by, names(path), size, c)
}

func (p putRig) end(up drive.Claimed, path string, size int64, c drive.Conditions) (drive.File, bool, error) {
	return p.d.CommitAt(p.ctx, up.Content, up.Attempt, key(7), 1, drive.PutEnd{Path: names(path), If: c, Size: size})
}

// save is an upload to a path, whole.
func (p putRig) save(path string, size int64) (drive.File, bool) {
	p.t.Helper()
	up, err := p.begin(path, size, drive.Conditions{})
	p.must(err)
	f, made, err := p.end(up, path, size, drive.Conditions{})
	p.must(err)
	return f, made
}

func TestAFileIsSentToAPath(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		p := puts(r)
		r.mkdir("ann", 0, "Docs")
		give, look := r.mkdir("bob", 0, "Give"), r.mkdir("bob", 0, "Look")
		alone := r.put("bob", look, "alone", 5)
		r.share("bob", give, "ann", "write")
		r.share("bob", look, "ann", "read")
		r.share("bob", alone.ID, "ann", "write")
		f, made := p.save("My files/Docs/cafe\u0301", 10)
		if !made || f.Name != "caf\u00e9" || f.Size != 10 {
			t.Errorf("a new file: %+v, %v", f, made)
		}
		again, made := p.save("My files/docs/CAF\u00c9", 20)
		if made || again.ID != f.ID || again.Name != "caf\u00e9" {
			t.Errorf("over it: %+v, %v", again, made)
		}
		r.holds("ann", 30, 0) // what it held is kept, and counted
		p.save("Shared with me/bob/Give/theirs", 7)
		if g, made := p.save("Shared with me/bob/alone", 6); made || g.ID != alone.ID {
			t.Errorf("a file that was shared by itself: %+v, %v", g, made)
		}
		r.holds("bob", 18, 0)
		for path, want := range map[string]error{"": drive.ErrNameTaken, "My files": drive.ErrNameTaken, "My files/Docs": drive.ErrNameTaken, "x": drive.ErrNotYours,
			"My files/none/x": drive.ErrNoParent, "Shared with me/bob/Look/x": drive.ErrNotYours, "Shared with me/bob/x": drive.ErrNotYours, "My files/a\x07": drive.ErrBadName} {
			if _, err := p.begin(path, 1, drive.Conditions{}); !errors.Is(err, want) {
				t.Errorf("%q: %v, want %v", path, err, want)
			}
		}
		ro, _ := r.device("ann", drive.NewDevice{})
		if _, err := r.d.BeginAt(r.ctx, r.who("ann"), drive.Credential{Device: ro.ID}, names("My files/x"), 1, drive.Conditions{}); !errors.Is(err, drive.ErrNotYours) {
			t.Errorf("a device that reads: %v", err)
		}
		if _, err := r.d.BeginAt(r.ctx, r.who("ann"), drive.Credential{Device: ro.ID}, names("My files/Docs/caf\u00e9"), 1, drive.Conditions{}); !errors.Is(err, drive.ErrNotYours) {
			t.Errorf("a device that reads, over a file that is there: %v", err)
		}
		r.holds("ann", 30, 0)
	})
}

// What changes between the begin and the commit: the file goes to the path it
// was sent to, or nowhere, and what it reserved is given back.
func TestAPathThatChangedMeanwhile(t *testing.T) {
	mark := func(p putRig) drive.Conditions {
		n, _ := p.node(p.ids["y"])
		return drive.Conditions{Must: []drive.Marks{{Path: names("My files/D/y"), Match: []int64{n.Content}}}}
	}
	none := drive.Conditions{Must: []drive.Marks{{Path: names("My files/D/x"), NoneAny: true}}}
	for name, c := range map[string]struct {
		path string
		cond func(putRig) drive.Conditions
		do   func(p putRig, ann, d int64)
		want error
		tree string
	}{
		"nothing": {"D/x", nil, func(putRig, int64, int64) {}, nil, "D/ D/x D/y"},
		"the folder moved": {"D/x", nil, func(p putRig, ann, d int64) { p.must2(p.d.Move(p.ctx, ann, d, p.mkdir("ann", 0, "E"))) },
			drive.ErrNoParent, "E/ E/D/ E/D/y"},
		"another folder has its path": {"D/x", nil, func(p putRig, ann, d int64) { p.must(p.d.Trash(p.ctx, ann, d)); p.mkdir("ann", 0, "D") },
			drive.ErrNoParent, "D/ #D"},
		"a folder has the name":                  {"D/x", nil, func(p putRig, ann, d int64) { p.mkdir("ann", d, "x") }, drive.ErrNameTaken, "D/ D/x/ D/y"},
		"a file has the name":                    {"D/x", nil, func(p putRig, ann, d int64) { p.put("ann", d, "x", 1) }, nil, "D/ D/x D/y"},
		"a file came, and none was to":           {"D/x", func(putRig) drive.Conditions { return none }, func(p putRig, ann, d int64) { p.put("ann", d, "x", 1) }, drive.ErrCondition, "D/ D/x D/y"},
		"the file went to the trash":             {"D/y", nil, func(p putRig, ann, d int64) { p.must(p.d.Trash(p.ctx, ann, p.ids["y"])) }, nil, "D/ D/y #y"},
		"the file moved away":                    {"D/y", nil, func(p putRig, ann, d int64) { p.must2(p.d.Move(p.ctx, ann, p.ids["y"], 0)) }, nil, "D/ D/y y"},
		"another saved it":                       {"D/y", nil, func(p putRig, ann, d int64) { p.save("My files/D/y", 3) }, nil, "D/ D/y"},
		"another saved it, asked to be the same": {"D/y", mark, func(p putRig, ann, d int64) { p.save("My files/D/y", 3) }, drive.ErrCondition, "D/ D/y"},
		"the device was revoked":                 {"D/x", nil, func(p putRig, ann, d int64) { p.must(p.d.RevokeDevice(p.ctx, ann, p.by.Device)) }, drive.ErrStopped, "D/ D/y"},
		"the member was disabled":                {"D/x", nil, func(p putRig, ann, d int64) { p.disable("ann", true) }, drive.ErrStopped, ""},
	} {
		t.Run(name, func(t *testing.T) {
			each(t, wide(), func(t *testing.T, r *rig) {
				p := puts(r)
				ann := r.who("ann")
				d := r.mkdir("ann", 0, "D")
				r.ids["y"] = r.put("ann", d, "y", 1).ID
				var cond drive.Conditions
				if c.cond != nil {
					cond = c.cond(p)
				}
				up, err := p.begin("My files/"+c.path, 100, cond)
				r.must(err)
				if q := r.figures("ann"); q.Reserved != 100 {
					t.Errorf("reserved %d", q.Reserved)
				}
				c.do(p, ann, d)
				f, _, err := p.end(up, "My files/"+c.path, 100, cond)
				if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
					t.Fatalf("the commit: %+v, %v; want %v", f, err, c.want)
				}
				if state := map[bool]string{true: drive.Whole, false: drive.Dead}[c.want == nil]; r.state(up.Content) != state {
					t.Errorf("the content is %q", r.state(up.Content))
				}
				if c.tree != "" {
					if got := r.tree("ann"); got != c.tree {
						t.Errorf("%s\nwant %s", got, c.tree)
					}
				}
				if q := r.figures("ann"); q.Reserved != 0 {
					t.Errorf("%d are still reserved", q.Reserved)
				}
				// said again: the same answer, or none
				g, _, again := p.end(up, "My files/"+c.path, 100, cond)
				if c.want == nil && (again != nil || g != f) || c.want != nil && !errors.Is(again, drive.ErrStopped) {
					t.Errorf("said again: %+v, %v", g, again)
				}
			})
		})
	}
}

// The commit is of the path and the folder that were begun, whatever its
// sender says.
func TestACommitNamesNoOtherPath(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		p := puts(r)
		r.mkdir("ann", 0, "D")
		for _, other := range []string{"My files/y", "My files/D/x"} {
			up, err := p.begin("My files/x", 5, drive.Conditions{})
			r.must(err)
			if _, _, err := p.end(up, other, 5, drive.Conditions{}); !errors.Is(err, drive.ErrNoParent) {
				t.Errorf("%q: %v", other, err)
			}
		}
		// and an upload of the page's is none of it
		page := r.sent("ann", drive.Upload{Name: "p", Size: 5})
		if _, _, err := p.end(page, "My files/p", 5, drive.Conditions{}); !errors.Is(err, drive.ErrStopped) {
			t.Errorf("the page's upload: %v", err)
		}
		if got := r.tree("ann"); got != "D/" {
			t.Error(got)
		}
		r.holds("ann", 0, 0)
	})
}

// An upload that did not say its size reserves as it goes, up to all there is.
func TestAnUploadOfNoSize(t *testing.T) {
	l := wide()
	l.File, l.Quota, l.Ahead = 250, 300, 100
	each(t, l, func(t *testing.T, r *rig) {
		p := puts(r)
		up, err := p.begin("My files/x", drive.Unsized, drive.Conditions{})
		r.must(err)
		grow := func(size, want int64, no error) {
			t.Helper()
			got, err := r.d.GrowAt(r.ctx, up.Content, up.Attempt, size)
			if got != want || !errors.Is(err, no) || (err == nil) != (no == nil) {
				t.Errorf("grown to %d for %d: %v; want %d, %v", got, size, err, want, no)
			}
			r.figures("ann")
		}
		if up.Size != 100 {
			t.Errorf("reserved %d at first", up.Size)
		}
		grow(100, 100, nil)
		grow(120, 220, nil)
		grow(120, 220, nil)
		grow(221, 250, nil) // the largest file
		grow(251, 0, drive.ErrTooLarge)
		if _, err := r.d.GrowAt(r.ctx, up.Content, bytes.Repeat([]byte{1}, 16), 10); !errors.Is(err, drive.ErrStopped) {
			t.Errorf("another sender: %v", err)
		}
		f, made, err := p.end(up, "My files/x", 130, drive.Conditions{})
		if err != nil || !made || f.Size != 130 {
			t.Fatalf("%+v, %v, %v", f, made, err)
		}
		r.holds("ann", 130, 0)
		grow(10, 0, drive.ErrStopped)
		if n, _ := r.node(f.ID); n.Size != 130 {
			t.Errorf("the file is of %d", n.Size)
		}

		// 170 are free
		up, err = p.begin("My files/y", drive.Unsized, drive.Conditions{})
		r.must(err)
		grow(101, 170, nil)
		grow(171, 0, drive.ErrQuotaFull)
		if _, _, err := p.end(up, "My files/y", 171, drive.Conditions{}); !errors.Is(err, drive.ErrQuotaFull) {
			t.Errorf("a commit past the quota: %v", err)
		}
		r.holds("ann", 130, 0)
		// what came past the reserved is taken when there is room
		up, err = p.begin("My files/y", drive.Unsized, drive.Conditions{})
		r.must(err)
		r.must2(0, func() error { _, _, err := p.end(up, "My files/y", 170, drive.Conditions{}); return err }())
		r.holds("ann", 300, 0)
		up, err = p.begin("My files/z", drive.Unsized, drive.Conditions{})
		r.must(err)
		if up.Size != 0 {
			t.Errorf("reserved %d of nothing", up.Size)
		}
		grow(1, 0, drive.ErrQuotaFull)
		if _, _, err := p.end(up, "My files/z", 0, drive.Conditions{}); err != nil {
			t.Errorf("an empty file: %v", err)
		}
		if _, err := p.begin("My files/w", 1, drive.Conditions{}); !errors.Is(err, drive.ErrQuotaFull) {
			t.Errorf("a byte more: %v", err)
		}
		if _, err := p.begin("My files/w", 251, drive.Conditions{}); !errors.Is(err, drive.ErrTooLarge) {
			t.Errorf("too large: %v", err)
		}
	})
}

// The empty file some clients put first is not kept once the real one follows
// it, from the same device and within a minute. Any other is.
func TestAnEmptyFileFirst(t *testing.T) {
	each(t, wide(), func(t *testing.T, r *rig) {
		p := puts(r)
		other := puts(r)
		held := func(id int64) int {
			t.Helper()
			l, err := r.d.Previous(r.ctx, r.who("ann"), id, "")
			r.must(err)
			return len(l.Versions)
		}
		save := func(p putRig, name string, size int64) int64 { f, _ := p.save("My files/"+name, size); return f.ID }
		a := save(p, "a", 0)
		save(p, "a", 9)
		if held(a) != 0 {
			t.Error("the empty one was kept")
		}
		save(p, "a", 8)
		if held(a) != 1 {
			t.Error("a real one was not kept")
		}
		b := save(p, "b", 0)
		save(other, "b", 9)
		if held(b) != 1 {
			t.Error("another device's empty file was not kept")
		}
		c := save(p, "c", 0)
		r.pass(61 * time.Second)
		save(p, "c", 9)
		if held(c) != 1 {
			t.Error("an older empty file was not kept")
		}
		r.holds("ann", 35, 0)
	})
}

// A member's uploads at once are the page's and the devices' together.
func TestUploadsByPathAreCounted(t *testing.T) {
	l := wide()
	l.UploadsMember = 2
	each(t, l, func(t *testing.T, r *rig) {
		p := puts(r)
		r.sent("ann", drive.Upload{Name: "p", Size: 5})
		up, err := p.begin("My files/x", 5, drive.Conditions{})
		r.must(err)
		if _, err := p.begin("My files/y", 5, drive.Conditions{}); !errors.Is(err, drive.ErrBusy) {
			t.Errorf("a third: %v", err)
		}
		r.must(r.d.Abort(r.ctx, up.Content, up.Attempt))
		r.must2(p.begin("My files/y", 5, drive.Conditions{}))
		r.holds("ann", 0, 10)
	})
}
