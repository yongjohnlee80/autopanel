package drive_test

import (
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// A commit works its target out again, holding the drive. Each test below
// makes one change to the drive between an upload's begin and its commit,
// and the same change after the commit: the order in which the two got the
// drive is the order they happened in.

// TestACommitAgainstAChangeOfItsName: a new file whose name was taken while
// it was uploading is kept under the next free name; nothing is replaced
// that was not asked to be. Taken after the commit, it is the later one that
// is refused.
func TestACommitAgainstAChangeOfItsName(t *testing.T) {
	type world struct {
		r        *rig
		ann      int64
		in, side int64
	}
	setup := func(r *rig) world {
		w := world{r: r, ann: r.who("ann")}
		w.in, w.side = r.mkdir("ann", 0, "in"), r.mkdir("ann", 0, "side")
		return w
	}
	ask := func(w world) drive.Upload { return drive.Upload{Folder: w.in, Name: "report.pdf", Size: 100} }
	// kept checks the file the commit made, beside what took its name.
	kept := func(t *testing.T, w world, how string, f drive.File, err error) {
		t.Helper()
		if err != nil || f.Name != "report (2).pdf" || f.Size != 100 {
			t.Fatalf("%s before the commit: %+v, %v", how, f, err)
		}
		if got := w.r.names("ann", w.in); len(got) != 2 || got[0] != "report (2).pdf" || drive.Fold(got[1]) != drive.Fold("report.pdf") {
			t.Fatalf("%s: the folder holds %v", how, got)
		}
		w.r.figures("ann")
	}
	// Each way a name is taken by something made or brought there.
	for how, take := range map[string]func(w world) error{
		"another upload committed first": func(w world) error {
			ticket, err := w.r.begin("ann", drive.Upload{Folder: w.in, Name: "Report.PDF", Size: 1})
			if err != nil {
				return err
			}
			c, err := w.r.d.Claim(w.r.ctx, ticket, w.ann, w.r.session("ann"))
			w.r.must(err)
			_, err = w.r.commit(c)
			return err
		},
		"a folder made there": func(w world) error {
			_, err := w.r.d.AddFolder(w.r.ctx, w.ann, w.in, "REPORT.pdf")
			return err
		},
		"a node renamed to it": func(w world) error {
			_, err := w.r.d.Rename(w.r.ctx, w.ann, w.r.mkdir("ann", w.in, "draft"), "report.PDF")
			return err
		},
		"a node moved there": func(w world) error {
			_, err := w.r.d.Move(w.r.ctx, w.ann, w.r.mkdir("ann", w.side, "report.pdf"), w.in)
			return err
		},
	} {
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			w := setup(r)
			up := r.sent("ann", ask(w))
			r.must(take(w))
			f, err := r.commit(up)
			kept(t, w, how, f, err)
		})
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			w := setup(r)
			if f, err := r.commit(r.sent("ann", ask(w))); err != nil || f.Name != "report.pdf" {
				t.Fatalf("the commit: %+v, %v", f, err)
			}
			if err := take(w); !errors.Is(err, drive.ErrNameTaken) {
				t.Fatalf("%s after the commit: %v", how, err)
			}
			r.figures("ann")
		})
	}
	// A node that was in the trash, restored there.
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		w := setup(r)
		was := r.mkdir("ann", w.in, "report.pdf")
		r.must(r.d.Trash(r.ctx, w.ann, was))
		up := r.sent("ann", ask(w))
		_, err := r.d.Restore(r.ctx, w.ann, was)
		r.must(err)
		f, err := r.commit(up)
		kept(t, w, "a node restored there", f, err)
	})
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		w := setup(r)
		was := r.mkdir("ann", w.in, "report.pdf")
		r.must(r.d.Trash(r.ctx, w.ann, was))
		if _, err := r.commit(r.sent("ann", ask(w))); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Restore(r.ctx, w.ann, was); !errors.Is(err, drive.ErrNameTaken) {
			t.Fatalf("a node restored onto the file's name: %v", err)
		}
	})
}

// TestTwoUploadsToOneNewName: both are whole, and both are kept: the second
// to commit under the next free name. Neither replaces the other, and with
// every numbered name taken the next one has no place left.
func TestTwoUploadsToOneNewName(t *testing.T) {
	limits := drive.DefaultLimits()
	limits.UploadsMember, limits.UploadsAll = 20, 20
	each(t, limits, func(t *testing.T, r *rig) {
		var ups []drive.Claimed
		for i := 0; i < 10; i++ {
			ups = append(ups, r.sent("ann", drive.Upload{Name: "archive.tar.gz", Size: int64(10 + i)}))
		}
		r.holds("ann", 0, 145)
		var got []string
		for i, up := range ups[:9] {
			f, err := r.commit(up)
			if err != nil || f.Size != int64(10+i) {
				t.Fatalf("the commit of upload %d: %+v, %v", i, f, err)
			}
			got = append(got, f.Name)
		}
		want := []string{"archive.tar.gz", "archive.tar (2).gz", "archive.tar (3).gz", "archive.tar (4).gz", "archive.tar (5).gz",
			"archive.tar (6).gz", "archive.tar (7).gz", "archive.tar (8).gz", "archive.tar (9).gz"}
		if !equal(got, want) {
			t.Fatalf("nine uploads to one name were kept as %v", got)
		}
		// The tenth has no place left: it is dead, and its reservation is back.
		if _, err := r.commit(ups[9]); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a tenth upload to one name: %v", err)
		}
		if row, _ := r.content(ups[9].Content); row.State != drive.Dead || len(row.Key) != 0 {
			t.Fatalf("the upload with no place left: %+v", row)
		}
		r.holds("ann", 126, 0)
		if q := r.figures("ann"); q.Nodes != 9 {
			t.Fatalf("%d files, want 9", q.Nodes)
		}
		// Said again, each commit names the file it made, and the refused one
		// stays refused.
		if f, err := r.commit(ups[3]); err != nil || f.Name != "archive.tar (4).gz" {
			t.Fatalf("the fourth commit said again: %+v, %v", f, err)
		}
		if _, err := r.commit(ups[9]); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("the refused commit said again: %v", err)
		}
		// A name too long to carry a number has no next free name.
		long := strings.Repeat("n", 252)
		first, again := r.sent("ann", drive.Upload{Name: long, Size: 1}), r.sent("ann", drive.Upload{Name: long, Size: 1})
		if _, err := r.commit(first); err != nil {
			t.Fatal(err)
		}
		if _, err := r.commit(again); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("an upload whose numbered name would be 256 bytes: %v", err)
		}
		r.figures("ann")
	})
}

// TestACommitAgainstAChangeOfTheFileItReplaces: renamed or moved, the file
// is still the one replaced, where it is now. In the trash or purged, the
// upload is kept as a new file, in the folder and under the name it had.
func TestACommitAgainstAChangeOfTheFileItReplaces(t *testing.T) {
	type world struct {
		r         *rig
		ann       int64
		in, other int64
		file      drive.File
	}
	setup := func(r *rig) world {
		w := world{r: r, ann: r.who("ann")}
		w.in, w.other = r.mkdir("ann", 0, "in"), r.mkdir("ann", 0, "other")
		w.file = r.put("ann", w.in, "doc.txt", 100)
		return w
	}
	begins := map[string]func(w world) drive.Upload{
		"by its name": func(w world) drive.Upload {
			return drive.Upload{Folder: w.in, Name: "doc.txt", Size: 60, Replace: true}
		},
		"by its number": func(w world) drive.Upload { return drive.Upload{File: w.file.ID, Size: 60} },
	}
	for begun, ask := range begins {
		t.Run(begun, func(t *testing.T) {
			// Renamed, moved, or both: that file is replaced where it is now.
			for how, change := range map[string]func(w world){
				"renamed": func(w world) { _, err := w.r.d.Rename(w.r.ctx, w.ann, w.file.ID, "final.txt"); w.r.must(err) },
				"moved":   func(w world) { _, err := w.r.d.Move(w.r.ctx, w.ann, w.file.ID, w.other); w.r.must(err) },
				"its folder moved": func(w world) {
					_, err := w.r.d.Move(w.r.ctx, w.ann, w.in, w.other)
					w.r.must(err)
				},
			} {
				each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
					w := setup(r)
					up := r.sent("ann", ask(w))
					change(w)
					f, err := r.commit(up)
					n, _ := r.node(w.file.ID)
					if err != nil || f.ID != w.file.ID || f.Name != n.Name || n.Size != 60 || n.Content != up.Content {
						t.Fatalf("%s before the commit: %+v, %v; the file: %+v", how, f, err, n)
					}
					r.holds("ann", 160, 0)
					if q := r.figures("ann"); q.Nodes != 3 {
						t.Fatalf("%s: %d nodes, want the same 3", how, q.Nodes)
					}
				})
				each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
					w := setup(r)
					if _, err := r.commit(r.sent("ann", ask(w))); err != nil {
						t.Fatal(err)
					}
					change(w) // after the commit: the file is the new content's, and moves with it
					if n, _ := r.node(w.file.ID); n.Size != 60 {
						t.Fatalf("%s after the commit: %+v", how, n)
					}
					r.holds("ann", 160, 0)
				})
			}
			// In the trash, or purged: a new file, in the folder and under the
			// name the file had at the begin.
			for how, change := range map[string]func(w world){
				"put in the trash": func(w world) { w.r.must(w.r.d.Trash(w.r.ctx, w.ann, w.file.ID)) },
				"purged": func(w world) {
					w.r.must(w.r.d.Trash(w.r.ctx, w.ann, w.file.ID))
					w.r.must(w.r.d.Purge(w.r.ctx, w.ann, w.file.ID, false))
				},
			} {
				each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
					w := setup(r)
					up := r.sent("ann", ask(w))
					change(w)
					f, err := r.commit(up)
					if err != nil || f.ID == w.file.ID || f.Name != "doc.txt" || f.Size != 60 {
						t.Fatalf("%s before the commit: %+v, %v", how, f, err)
					}
					if got := r.names("ann", w.in); !equal(got, []string{"doc.txt"}) {
						t.Fatalf("%s: the folder holds %v", how, got)
					}
					old, there := r.node(w.file.ID)
					if how == "purged" && there || how != "purged" && (old.Size != 100 || old.Trashed == 0) {
						t.Fatalf("%s: the file that was to be replaced: %+v, %v", how, old, there)
					}
					used := int64(160)
					if how == "purged" {
						used = 60
					}
					r.holds("ann", used, 0)
				})
				each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
					w := setup(r)
					up := r.sent("ann", ask(w))
					if _, err := r.commit(up); err != nil {
						t.Fatal(err)
					}
					change(w) // after the commit: the file goes with its new content
					if r.state(up.Content) == drive.Whole && how == "purged" {
						t.Fatalf("%s after the commit left its content whole", how)
					}
					if got := r.names("ann", w.in); len(got) != 0 {
						t.Fatalf("%s after the commit: the folder holds %v", how, got)
					}
					r.figures("ann")
				})
			}
		})
	}
	// Begun by its name, and the file's place taken meanwhile by another
	// node while the file sat in the trash: the next free name.
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		w := setup(r)
		up := r.sent("ann", drive.Upload{Folder: w.in, Name: "doc.txt", Size: 60, Replace: true})
		r.must(r.d.Trash(r.ctx, w.ann, w.file.ID))
		r.mkdir("ann", w.in, "DOC.TXT")
		if f, err := r.commit(up); err != nil || f.Name != "doc (2).txt" {
			t.Fatalf("the commit: %+v, %v", f, err)
		}
	})
}

// TestACommitAgainstAChangeOfItsFolder: moved, the file is made in it where
// it is now. In the trash or purged, there is no place left: the content is
// dead and its reservation is given back.
func TestACommitAgainstAChangeOfItsFolder(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		in, other := r.mkdir("ann", 0, "in"), r.mkdir("ann", 0, "other")
		up := r.sent("ann", drive.Upload{Folder: in, Name: "x", Size: 10})
		if _, err := r.d.Move(r.ctx, ann, in, other); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Rename(r.ctx, ann, in, "renamed"); err != nil {
			t.Fatal(err)
		}
		f, err := r.commit(up)
		if err != nil || f.Name != "x" {
			t.Fatalf("the commit after its folder moved: %+v, %v", f, err)
		}
		if n, _ := r.node(f.ID); n.Parent != in {
			t.Fatalf("the file is in %d, want the folder %d where it is now", n.Parent, in)
		}
		r.holds("ann", 10, 0)
	})
	for how, change := range map[string]func(r *rig, ann, in, outer int64){
		"its folder in the trash":        func(r *rig, ann, in, outer int64) { r.must(r.d.Trash(r.ctx, ann, in)) },
		"a folder above it in the trash": func(r *rig, ann, in, outer int64) { r.must(r.d.Trash(r.ctx, ann, outer)) },
		"its folder purged": func(r *rig, ann, in, outer int64) {
			r.must(r.d.Trash(r.ctx, ann, in))
			r.must(r.d.Purge(r.ctx, ann, in, false))
		},
		"the folder above it purged": func(r *rig, ann, in, outer int64) {
			r.must(r.d.Trash(r.ctx, ann, outer))
			r.must(r.d.Purge(r.ctx, ann, outer, false))
		},
		"its whole drive removed": func(r *rig, ann, in, outer int64) { r.must(r.d.RemoveDrive(r.ctx, r.admin("adm"), "ann")) },
	} {
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			ann := r.who("ann")
			outer := r.mkdir("ann", 0, "outer")
			in := r.mkdir("ann", outer, "in")
			up := r.sent("ann", drive.Upload{Folder: in, Name: "x", Size: 10})
			r.holds("ann", 0, 10) // the control: the reservation was there
			change(r, ann, in, outer)
			if _, err := r.commit(up); !errors.Is(err, drive.ErrStopped) {
				t.Fatalf("%s before the commit: %v", how, err)
			}
			if row, _ := r.content(up.Content); row.State != drive.Dead || len(row.Key) != 0 || row.Node != 0 {
				t.Fatalf("%s: the content: %+v", how, row)
			}
			r.holds("ann", 0, 0)
			if _, err := r.commit(up); !errors.Is(err, drive.ErrStopped) {
				t.Fatalf("%s: the refused commit said again: %v", how, err)
			}
		})
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			ann := r.who("ann")
			outer := r.mkdir("ann", 0, "outer")
			in := r.mkdir("ann", outer, "in")
			up := r.sent("ann", drive.Upload{Folder: in, Name: "x", Size: 10})
			f, err := r.commit(up)
			if err != nil {
				t.Fatal(err)
			}
			change(r, ann, in, outer) // after the commit: the file is there, and goes with its folder
			n, there := r.node(f.ID)
			switch {
			case strings.Contains(how, "purged") || strings.Contains(how, "removed"):
				if there || r.state(up.Content) != drive.Dead {
					t.Fatalf("%s after the commit: the file %v, its content %q", how, there, r.state(up.Content))
				}
				r.holds("ann", 0, 0)
			default:
				if !there || n.Size != 10 || r.state(up.Content) != drive.Whole {
					t.Fatalf("%s after the commit: %+v, %v", how, n, there)
				}
				r.holds("ann", 10, 0)
			}
		})
	}
}

// TestACommitAgainstAChangeOfRights: the commit reads the right again,
// holding the drive. A share removed, a folder moved out of the share, a
// member disabled or a session ended before the commit refuses it, and the
// content is dead; the same after the commit finds the file made, which is
// the folder owner's.
func TestACommitAgainstAChangeOfRights(t *testing.T) {
	type world struct {
		r                 *rig
		ann               int64
		team, sub, hidden int64
		doc               drive.File // the file a replacement is for
	}
	changes := map[string]func(w world){
		"the share removed":                 func(w world) { w.r.share("ann", w.team, "wim", drive.AccessNone) },
		"the share made read only":          func(w world) { w.r.share("ann", w.team, "wim", drive.AccessRead) },
		"the folder moved out of the share": func(w world) { _, err := w.r.d.Move(w.r.ctx, w.ann, w.sub, w.hidden); w.r.must(err) },
		"the member disabled":               func(w world) { w.r.disable("wim", true) },
		"the session ended":                 func(w world) { w.r.signOut("wim") },
		"the session left idle":             func(w world) { w.r.pass(31 * time.Minute) },
	}
	for how, change := range changes {
		setup := func(r *rig) (world, drive.Claimed) {
			w := world{r: r, ann: r.who("ann")}
			w.team, w.hidden = r.mkdir("ann", 0, "team"), r.mkdir("ann", 0, "hidden")
			w.sub = r.mkdir("ann", w.team, "sub")
			r.share("ann", w.team, "wim", drive.AccessWrite)
			return w, r.sent("wim", drive.Upload{Folder: w.sub, Name: "x", Size: 10})
		}
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			w, up := setup(r)
			r.holds("ann", 0, 10) // the control: the writer's upload reserved in the owner's drive
			change(w)
			if r.state(up.Content) != drive.Sending { // the control: nothing but the commit ends it
				t.Fatalf("%s: the content is %q before its commit", how, r.state(up.Content))
			}
			if _, err := r.commit(up); !errors.Is(err, drive.ErrStopped) {
				t.Fatalf("%s before the commit: %v", how, err)
			}
			if r.state(up.Content) != drive.Dead {
				t.Fatalf("%s: the content is %q", how, r.state(up.Content))
			}
			r.holds("ann", 0, 0)
			if got := r.names("ann", w.sub); len(got) != 0 {
				t.Fatalf("%s: a file was made: %v", how, got)
			}
		})
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			w, up := setup(r)
			f, err := r.commit(up)
			if err != nil {
				t.Fatal(err)
			}
			change(w)
			n, there := r.node(f.ID)
			if !there || n.Owner != w.ann || n.AddedBy != r.who("wim") || n.Size != 10 {
				t.Fatalf("%s after the commit: the file %+v, %v", how, n, there)
			}
			r.holds("ann", 10, 0)
		})
	}
	// The same for an upload that replaces a file, and for that file moved out
	// of the share by itself: refused, the file keeps the content it had.
	replacing := maps.Clone(changes)
	replacing["the file moved out of the share"] = func(w world) {
		_, err := w.r.d.Move(w.r.ctx, w.ann, w.doc.ID, w.hidden)
		w.r.must(err)
	}
	begins := map[string]func(w world) drive.Upload{
		"by its name": func(w world) drive.Upload {
			return drive.Upload{Folder: w.sub, Name: "doc.txt", Size: 10, Replace: true}
		},
		"by its number": func(w world) drive.Upload { return drive.Upload{File: w.doc.ID, Size: 10} },
	}
	for begun, ask := range begins {
		for how, change := range replacing {
			how := begun + ", " + how
			setup := func(r *rig) (world, drive.Claimed) {
				w := world{r: r, ann: r.who("ann")}
				w.team, w.hidden = r.mkdir("ann", 0, "team"), r.mkdir("ann", 0, "hidden")
				w.sub = r.mkdir("ann", w.team, "sub")
				w.doc = r.put("ann", w.sub, "doc.txt", 100)
				r.share("ann", w.team, "wim", drive.AccessWrite)
				return w, r.sent("wim", ask(w))
			}
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				w, up := setup(r)
				r.holds("ann", 100, 10)
				was, _ := r.node(w.doc.ID)
				change(w)
				if r.state(up.Content) != drive.Sending { // the control: nothing but the commit ends it
					t.Fatalf("%s: the content is %q before its commit", how, r.state(up.Content))
				}
				if _, err := r.commit(up); !errors.Is(err, drive.ErrStopped) {
					t.Fatalf("%s before the commit: %v", how, err)
				}
				if r.state(up.Content) != drive.Dead {
					t.Fatalf("%s: the content is %q", how, r.state(up.Content))
				}
				n, there := r.node(w.doc.ID)
				if !there || n.Content != was.Content || n.Size != 100 || r.state(was.Content) != drive.Whole {
					t.Fatalf("%s: the file is %+v, %v; it was %+v", how, n, there, was)
				}
				r.holds("ann", 100, 0)
			})
			each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
				w, up := setup(r)
				if _, err := r.commit(up); err != nil {
					t.Fatal(err)
				}
				change(w)
				n, there := r.node(w.doc.ID)
				if !there || n.Owner != w.ann || n.Content != up.Content || n.Size != 10 {
					t.Fatalf("%s after the commit: the file %+v, %v", how, n, there)
				}
				r.holds("ann", 110, 0) // the content it had is kept, and counted
			})
		}
	}
	// A member disabled and enabled again before the commit, with the session
	// still theirs: the commit is taken. What refuses is what is true when the
	// commit holds the drive.
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		up := r.sent("ann", drive.Upload{Name: "x", Size: 10})
		r.disable("ann", true)
		r.disable("ann", false)
		if _, err := r.commit(up); err != nil {
			t.Fatalf("a commit by a member enabled again: %v", err)
		}
	})
}

// TestACommitSaidAgainGivesItsFirstAnswer: the answer is what the commit
// made, for good. Its sender may have lost the right since, and the file may
// have been renamed for that very reason: the new name is not theirs to know.
func TestACommitSaidAgainGivesItsFirstAnswer(t *testing.T) {
	for _, state := range []string{drive.Whole, drive.Kept} {
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			ann := r.who("ann")
			team := r.mkdir("ann", 0, "team")
			r.share("ann", team, "wim", drive.AccessWrite)
			up := r.sent("wim", drive.Upload{Folder: team, Name: "final.txt", Size: 10})
			// taken meanwhile, so the name it gets is not the one it asked for
			r.mkdir("ann", team, "FINAL.TXT")
			first, err := r.commit(up)
			if err != nil || first.Name != "final (2).txt" || first.Size != 10 {
				t.Fatalf("the commit: %+v, %v", first, err)
			}
			r.share("ann", team, "wim", drive.AccessNone)
			if state == drive.Kept {
				if _, err := r.commit(r.sent("ann", drive.Upload{File: first.ID, Size: 11})); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.d.Rename(r.ctx, ann, first.ID, "private.txt"); err != nil {
				t.Fatal(err)
			}
			if r.state(up.Content) != state { // the control: the state the case is about
				t.Fatalf("the content is %q, want %q", r.state(up.Content), state)
			}
			if again, err := r.commit(up); err != nil || again != first {
				t.Fatalf("%s: said again the commit answers %+v, %v; it answered %+v", state, again, err, first)
			}
		})
	}
}

// TestACommitReadsAfterItHoldsTheDrive: disabling a member and ending a
// session take no drive's lock. A commit that is waiting for the drive when
// one of them is committed must see it: what it decides from, it reads after
// the wait. On PostgreSQL the commit is made to wait behind another holder
// of the drive, and the change is committed meanwhile. SQLite has one writer
// at a time from a transaction's begin, so there the two can only follow
// each other.
func TestACommitReadsAfterItHoldsTheDrive(t *testing.T) {
	for how, change := range map[string]func(r *rig){
		"the member disabled": func(r *rig) { r.disable("ann", true) },
		"the session ended":   func(r *rig) { r.signOut("ann") },
	} {
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			ann := r.who("ann")
			up := r.sent("ann", drive.Upload{Name: "x", Size: 10})
			if r.engine != dao.DialectPostgres {
				change(r)
				if _, err := r.commit(up); !errors.Is(err, drive.ErrStopped) {
					t.Fatalf("%s before the commit: %v", how, err)
				}
				return
			}
			holding, release, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var once sync.Once
			free := func() { once.Do(func() { close(release) }) }
			defer free() // a failed check must not leave the drive held
			go func() {
				held <- r.drives().Change(r.ctx, ann, 1, func(drive.Tx) error {
					close(holding)
					<-release
					return nil
				})
			}()
			<-holding
			done := make(chan error, 1)
			go func() {
				_, err := r.commit(up)
				done <- err
			}()
			r.waiting(1) // the commit is waiting for the drive
			select {
			case err := <-done:
				t.Fatalf("the commit did not wait for the drive: %v", err)
			default:
			}
			change(r) // committed while the commit waits
			free()
			r.must(<-held)
			if err := <-done; !errors.Is(err, drive.ErrStopped) {
				t.Fatalf("%s while the commit waited for the drive: %v", how, err)
			}
			if r.state(up.Content) != drive.Dead {
				t.Fatalf("%s: the content is %q", how, r.state(up.Content))
			}
		})
	}
}

// waiting waits until n of the store's sessions wait for a lock (PostgreSQL).
func (r *rig) waiting(n int) {
	r.t.Helper()
	for i := 0; i < 500; i++ {
		rows, err := r.raw.QueryContext(r.ctx, "SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()")
		if err != nil {
			r.t.Fatal(err)
		}
		var got int
		if rows.Next() {
			_ = rows.Scan(&got)
		}
		_ = rows.Close()
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("%d sessions never waited for a lock", n)
}

// TestTheQuotaUnderUploadsAtOnce: begins and commits at once, in one drive
// and across drives, never take a drive above what it is allowed: used plus
// reserved stays within it at every moment, each refusal is the quota's, and
// in the end the figures are the sums of the contents by state.
func TestTheQuotaUnderUploadsAtOnce(t *testing.T) {
	limits := drive.DefaultLimits()
	limits.Quota, limits.File = 1000, 1000
	limits.UploadsMember, limits.UploadsAll = 1000, 1000
	each(t, limits, func(t *testing.T, r *rig) {
		const members, per, size = 4, 12, 90
		shared := r.mkdir("m0", 0, "shared")
		for m := 1; m < members; m++ {
			r.share("m0", shared, name(m), drive.AccessWrite)
		}
		for m := 0; m < members; m++ {
			r.session(name(m)) // made before the goroutines: the rig's maps are not theirs to write
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		taken, full := map[string]int{}, 0
		watch := make(chan struct{})
		// One goroutine reads the figures all the while: never above allowed.
		var seen sync.WaitGroup
		seen.Add(1)
		go func() {
			defer seen.Done()
			for {
				select {
				case <-watch:
					return
				default:
				}
				for m := 0; m < members; m++ {
					kept, _, err := r.d.Figures(r.ctx, r.ids[name(m)])
					if err != nil || kept.Used+kept.Reserved > kept.Allowed && kept.Allowed != 0 {
						t.Errorf("%s's drive while uploads ran: %+v, %v", name(m), kept, err)
						return
					}
				}
			}
		}()
		for m := 0; m < members; m++ {
			for i := 0; i < per; i++ {
				wg.Add(1)
				go func(m, i int) {
					defer wg.Done()
					who, id, session := name(m), r.ids[name(m)], r.session0(name(m))
					// Half of each member's uploads go to their own drive, half
					// to the shared folder of the first member's.
					ask := drive.Upload{Name: who + "-" + string(rune('a'+i)), Size: size}
					drv := who
					if i%2 == 1 {
						ask.Folder, drv = shared, "m0"
					}
					ticket, err := r.d.Begin(r.ctx, id, session, ask)
					if errors.Is(err, drive.ErrQuotaFull) {
						mu.Lock()
						full++
						mu.Unlock()
						return
					}
					if err != nil {
						t.Errorf("a begin among many: %v", err)
						return
					}
					c, err := r.d.Claim(r.ctx, ticket, id, session)
					if err != nil {
						t.Errorf("a claim among many: %v", err)
						return
					}
					if i%3 == 0 { // some give up: their reservation comes back
						if err := r.d.Abort(r.ctx, c.Content, c.Attempt); err != nil {
							t.Errorf("an abort among many: %v", err)
						}
						return
					}
					if _, err := r.d.Commit(r.ctx, c.Content, c.Attempt, key(1), 1); err != nil {
						t.Errorf("a commit among many: %v", err)
						return
					}
					mu.Lock()
					taken[drv] += size
					mu.Unlock()
				}(m, i)
			}
		}
		wg.Wait()
		close(watch)
		seen.Wait()
		total := 0
		for m := 0; m < members; m++ {
			q := r.figures(name(m)) // the row is the sum of the contents, and within what is allowed
			if q.Used != int64(taken[name(m)]) || q.Reserved != 0 {
				t.Errorf("%s's drive: %+v; its commits took %d", name(m), q, taken[name(m)])
			}
			total += taken[name(m)]
		}
		// The first member's drive was asked for its own 12 uploads and 6 of
		// each other member's, 2700 bytes: more than it may hold, so some
		// were refused.
		if full == 0 || taken["m0"] > 1000 {
			t.Fatalf("%d begins were refused for the quota; the shared drive took %d", full, taken["m0"])
		}
		t.Logf("%s: %d bytes committed, %d begins refused for the quota", r.engine, total, full)
	})
}

func name(m int) string { return "m" + string(rune('0'+m)) }

// session0 is what the store keeps of a member's session, without touching
// the rig or the store: for a goroutine.
func (r *rig) session0(name string) []byte {
	return hashOf(r.cookie(name))
}
