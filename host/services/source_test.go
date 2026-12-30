package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// texts is the text of each regular file under dir, by its path from dir.
func texts(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel] = string(b)
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

// TestAFolderIsStagedWhereItIsAndWrittenOnlyWhenAdopted: a folder of the host
// is staged as a stack's definition without anything of it reaching the
// stacks' directory; its manifest is the one a staging of the same files from
// the stacks' directory answers; and Adopt then writes exactly what was
// staged, whatever the folder holds by then. Restore takes it out again.
func TestAFolderIsStagedWhereItIsAndWrittenOnlyWhenAdopted(t *testing.T) {
	ctx := context.Background()
	root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
	h := New(root, defs)
	tree(t, src, map[string]string{"compose.yaml": "services: {}\n", ".env": "TOKEN=secret\n", "conf/a.conf": "a\n", "notes.txt": "not part of it\n"})

	if _, _, err := h.StageSource(ctx, "blog", "relative/blog"); !errors.Is(err, services.ErrBadPath) {
		t.Fatalf("staging a folder by a path that is not absolute = %v", err)
	}
	if _, _, err := h.StageSource(ctx, "blog", filepath.Join(src, "nowhere")); !errors.Is(err, services.ErrBadPath) {
		t.Fatalf("staging a folder that is not there = %v", err)
	}
	compose, env, err := h.StageSource(ctx, "blog", src)
	if err != nil || string(compose) != "services: {}\n" || string(env) != "TOKEN=secret\n" {
		t.Fatalf("StageSource = %q, %q, %v", compose, env, err)
	}
	files, missing, links, err := h.StageSourcePaths(ctx, "blog", src, []string{"conf", "gone.txt"})
	if err != nil || !reflect.DeepEqual(missing, []string{"gone.txt"}) || len(links) != 0 {
		t.Fatalf("StageSourcePaths: missing %v, links %v, %v", missing, links, err)
	}
	staged := services.NewManifest(files)
	if len(staged.Files) != 3 {
		t.Fatalf("staged %+v; want compose.yaml, .env and conf/a.conf", staged.Files)
	}
	if got := texts(t, defs); len(got) != 0 {
		t.Fatalf("staging a folder wrote into the stacks' directory: %v", got)
	}
	same, _, _, err := h.SourceManifest(ctx, src, []string{"conf"})
	if err != nil || services.NewManifest(same).SHA256 != staged.SHA256 {
		t.Fatalf("the folder's own manifest %+v differs from its staged copy's %+v (%v)", same, staged.Files, err)
	}

	// The folder changes after it was staged: what is adopted is what was staged.
	tree(t, src, map[string]string{"conf/a.conf": "changed after the review\n"})
	if err := h.Adopt(ctx, "blog", false, services.Adoption{SHA256: staged.SHA256, At: 1}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"blog/compose.yaml": "services: {}\n", "blog/.env": "TOKEN=secret\n", "blog/conf/a.conf": "a\n"}
	got := texts(t, defs)
	delete(got, filepath.Join(importDir, "blog.adopt")) // the adoption's record, until it is settled or undone
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the definition written = %v; want %v", got, want)
	}
	if _, _, err := h.Stage(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	written, _, _, err := h.StagePaths(ctx, "blog", []string{"conf"})
	if err != nil || services.NewManifest(written).SHA256 != staged.SHA256 {
		t.Fatalf("the definition as written stages as %+v, not as it was reviewed, %+v (%v)", written, staged.Files, err)
	}
	if st, err := os.Stat(filepath.Join(defs, "blog")); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("the definition's folder: %v, %v; want root's alone", st, err)
	}

	// It replaced nothing, so undoing it removes it; and a second undo, or one
	// with nothing to undo, removes nothing.
	if err := h.Restore(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, defs); len(got) != 0 {
		t.Fatalf("after the adoption was undone the stacks' directory holds %v", got)
	}
	tree(t, defs, map[string]string{"byhand/compose.yaml": "services: {}\n"})
	for _, name := range []string{"blog", "byhand"} {
		if err := h.Restore(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	if got := texts(t, defs); !reflect.DeepEqual(got, map[string]string{"byhand/compose.yaml": "services: {}\n"}) {
		t.Fatalf("an undo with nothing to undo changed the stacks' directory: %v", got)
	}
}

// TestAnAdoptionKeepsWhatItReplacesUntilSettled: without replace, a definition
// of that name is never written over. With it, the old one is kept aside:
// Restore puts it back whole, and Settle forgets it.
func TestAnAdoptionKeepsWhatItReplacesUntilSettled(t *testing.T) {
	ctx := context.Background()
	root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
	h := New(root, defs)
	old := map[string]string{"blog/compose.yaml": "services: {old: {}}\n", "blog/extra.conf": "the old one's\n"}
	tree(t, defs, old)
	tree(t, src, map[string]string{"compose.yaml": "services: {new: {}}\n"})
	stage := func() {
		t.Helper()
		if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
			t.Fatal(err)
		}
	}
	definitions := func() map[string]string {
		t.Helper()
		got := texts(t, filepath.Join(defs, "blog"))
		out := map[string]string{}
		for p, text := range got {
			out["blog/"+p] = text
		}
		return out
	}

	stage()
	if err := h.Adopt(ctx, "blog", false, services.Adoption{SHA256: "aa", At: 1}); !errors.Is(err, services.ErrDuplicate) {
		t.Fatalf("an adoption over a definition, not asked to replace it = %v; want ErrDuplicate", err)
	}
	if got := definitions(); !reflect.DeepEqual(got, old) {
		t.Fatalf("a refused adoption changed the definition: %v", got)
	}

	if err := h.Adopt(ctx, "blog", true, services.Adoption{SHA256: "aa", At: 1}); err != nil {
		t.Fatal(err)
	}
	if got := definitions(); !reflect.DeepEqual(got, map[string]string{"blog/compose.yaml": "services: {new: {}}\n"}) {
		t.Fatalf("the definition after it was replaced: %v", got)
	}
	if err := h.Restore(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := definitions(); !reflect.DeepEqual(got, old) {
		t.Fatalf("the definition after the replacement was undone: %v; want the old one whole", got)
	}

	stage()
	if err := h.Adopt(ctx, "blog", true, services.Adoption{SHA256: "aa", At: 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.Settle(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if err := h.Restore(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := definitions(); !reflect.DeepEqual(got, map[string]string{"blog/compose.yaml": "services: {new: {}}\n"}) {
		t.Fatalf("after it was settled, an undo changed the definition: %v", got)
	}
	if left, _ := os.ReadDir(filepath.Join(defs, importDir)); len(left) != 0 {
		t.Fatalf("what was kept aside is still there after it was settled: %v", left)
	}
	if got, err := h.Available(ctx); err != nil || !reflect.DeepEqual(got, []string{"blog"}) {
		t.Fatalf("Available = %v, %v", got, err)
	}
}

// TestAnAdoptionStoppedAnywhereIsFoundAndGoesBackWhole: an adoption writes
// its record down before it changes anything, and takes nothing back itself.
// So wherever the core stops in one, its next start finds it by that record,
// and going back leaves the stacks' directory as it was before: the old
// definition whole, or none. Until then another adoption of the name is
// refused, and takes nothing of the first away.
func TestAnAdoptionStoppedAnywhereIsFoundAndGoesBackWhole(t *testing.T) {
	ctx := context.Background()
	old := map[string]string{"blog/compose.yaml": "services: {old: {}}\n", "blog/extra.conf": "the old one's\n"}
	for _, replace := range []bool{false, true} {
		for _, at := range []string{"recorded", "built", "aside"} {
			name := "a new definition, stopped once " + at
			if replace {
				name = "over a definition, stopped once " + at
			}
			t.Run(name, func(t *testing.T) {
				root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
				h := New(root, defs)
				before := map[string]string{}
				if replace {
					before = old
					tree(t, defs, old)
				}
				tree(t, src, map[string]string{"compose.yaml": "services: {new: {}}\n"})
				stage := func() {
					t.Helper()
					if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
						t.Fatal(err)
					}
					if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
						t.Fatal(err)
					}
				}
				definitions := func() map[string]string {
					t.Helper()
					out := map[string]string{}
					for p, text := range texts(t, filepath.Join(defs, "blog")) {
						out["blog/"+p] = text
					}
					return out
				}

				stage()
				a := services.Adoption{SHA256: "the manifest accepted", At: 1234}
				h.stopAt = at
				if err := h.Adopt(ctx, "blog", replace, a); !errors.Is(err, errStopped) {
					t.Fatalf("the adoption = %v; want it stopped once %s", err, at)
				}
				h.stopAt = ""
				if got, ok, err := h.Adopting(ctx, "blog"); err != nil || !ok || got != a {
					t.Fatalf("the adoption found = %+v, %v, %v; want the one written down", got, ok, err)
				}
				if got, err := h.Unsettled(ctx); err != nil || !reflect.DeepEqual(got, []string{"blog"}) {
					t.Fatalf("Unsettled = %v, %v", got, err)
				}

				stage()
				if err := h.Adopt(ctx, "blog", true, services.Adoption{SHA256: "another", At: 5678}); err == nil {
					t.Fatal("a second adoption began while the first is not ended")
				}
				if got, _, _ := h.Adopting(ctx, "blog"); got != a {
					t.Fatalf("the refused adoption changed the first's record: %+v", got)
				}

				for range 2 { // going back, and going back again
					if err := h.Restore(ctx, "blog"); err != nil {
						t.Fatal(err)
					}
					if got := definitions(); !reflect.DeepEqual(got, before) {
						t.Fatalf("the definition after going back: %v; want %v", got, before)
					}
					if left, _ := os.ReadDir(filepath.Join(defs, importDir)); len(left) != 0 {
						t.Fatalf("what the adoption left after going back: %v", left)
					}
					if _, ok, err := h.Adopting(ctx, "blog"); err != nil || ok {
						t.Fatalf("an adoption is found still (%v)", err)
					}
				}

				// The name is free for an adoption again.
				stage()
				if err := h.Adopt(ctx, "blog", replace, a); err != nil {
					t.Fatalf("an adoption after the first went back: %v", err)
				}
				if got := definitions(); !reflect.DeepEqual(got, map[string]string{"blog/compose.yaml": "services: {new: {}}\n"}) {
					t.Fatalf("the definition adopted: %v", got)
				}
			})
		}
	}
}

// TestAnAdoptionThatFinishedGoesForwardOrBack: an adoption that wrote its
// definition is still begun, for the core decides by its plan which way it
// goes. Forward, the new definition stays and nothing else is left. A record
// that cannot be read is an adoption all the same. What is in the import
// folder under no stack's name is not one.
func TestAnAdoptionThatFinishedGoesForwardOrBack(t *testing.T) {
	ctx := context.Background()
	root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
	h := New(root, defs)
	tree(t, defs, map[string]string{"blog/compose.yaml": "services: {old: {}}\n"})
	tree(t, src, map[string]string{"compose.yaml": "services: {new: {}}\n"})
	if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
		t.Fatal(err)
	}
	a := services.Adoption{SHA256: "the manifest accepted", At: 1234}
	if err := h.Adopt(ctx, "blog", true, a); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := h.Adopting(ctx, "blog"); err != nil || !ok || got != a {
		t.Fatalf("after an adoption that finished, the adoption found = %+v, %v, %v", got, ok, err)
	}
	tree(t, filepath.Join(defs, importDir), map[string]string{"README": "not a stack's\n", "Not-A-Name.old/x": "nor this\n"})
	if got, err := h.Unsettled(ctx); err != nil || !reflect.DeepEqual(got, []string{"blog"}) {
		t.Fatalf("Unsettled = %v, %v; want the stack alone", got, err)
	}

	for range 2 { // forward, and forward again
		if err := h.Settle(ctx, "blog"); err != nil {
			t.Fatal(err)
		}
		if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, map[string]string{"compose.yaml": "services: {new: {}}\n"}) {
			t.Fatalf("the definition after going forward: %v", got)
		}
		if got, err := h.Unsettled(ctx); err != nil || len(got) != 0 {
			t.Fatalf("Unsettled after going forward = %v, %v", got, err)
		}
	}

	// A record that is not what Adopt writes: the adoption is found, with an
	// empty record, which no plan was written with.
	tree(t, filepath.Join(defs, importDir), map[string]string{"blog.adopt": "{not json"})
	if got, ok, err := h.Adopting(ctx, "blog"); err != nil || !ok || got != (services.Adoption{}) {
		t.Fatalf("an adoption whose record cannot be read = %+v, %v, %v", got, ok, err)
	}
	if err := h.Restore(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, map[string]string{"compose.yaml": "services: {new: {}}\n"}) {
		t.Fatalf("going back from a record alone changed the definition: %v", got)
	}
}

// TestGoingForwardNeverLeavesAStackWithoutItsDefinition: forward is asked
// only of an adoption whose plan was written, and that one's definition is in
// place. Asked of one that stopped with the old definition aside and the new
// one not in, it puts the old one back rather than forget both.
func TestGoingForwardNeverLeavesAStackWithoutItsDefinition(t *testing.T) {
	ctx := context.Background()
	root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
	h := New(root, defs)
	old := map[string]string{"compose.yaml": "services: {old: {}}\n", "extra.conf": "the old one's\n"}
	tree(t, filepath.Join(defs, "blog"), old)
	tree(t, src, map[string]string{"compose.yaml": "services: {new: {}}\n"})
	if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
		t.Fatal(err)
	}
	h.stopAt = "aside"
	if err := h.Adopt(ctx, "blog", true, services.Adoption{SHA256: "aa", At: 1}); !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
	if got := texts(t, filepath.Join(defs, "blog")); len(got) != 0 {
		t.Fatalf("the fixture is wrong: the definition is in place: %v", got)
	}
	if err := h.Settle(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, old) {
		t.Fatalf("the definition after going forward from an adoption that never put its own in: %v; want the old one whole", got)
	}
	if left, _ := os.ReadDir(filepath.Join(defs, importDir)); len(left) != 0 {
		t.Fatalf("left beside the definitions: %v", left)
	}
}

// TestGoingBackTakesNothingItCannotSeeForAbsent: going back looks for what
// the adoption kept aside before it removes anything. A look that fails is
// not "nothing was kept": nothing is removed, and the adoption stays begun.
func TestGoingBackTakesNothingItCannotSeeForAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder whatever its mode")
	}
	ctx := context.Background()
	root, defs, src := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks"), filepath.Join(t.TempDir(), "blog")
	h := New(root, defs)
	tree(t, src, map[string]string{"compose.yaml": "services: {new: {}}\n"})
	if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Adopt(ctx, "blog", false, services.Adoption{SHA256: "aa", At: 1}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(defs, importDir)
	if err := os.Chmod(work, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
	if err := h.Restore(ctx, "blog"); err == nil {
		t.Fatal("going back with the import folder unreadable answered no error")
	}
	if got := texts(t, filepath.Join(defs, "blog")); len(got) != 1 {
		t.Fatalf("going back removed the definition without having seen what was kept: %v", got)
	}
	if err := os.Chmod(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.Restore(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, filepath.Join(defs, "blog")); len(got) != 0 {
		t.Fatalf("after going back, the import folder readable again: %v; want the new definition gone", got)
	}
}

// TestWhatAnOlderImportLeftIsNeverLost: before an import waited for its
// review, it moved a stack's definition aside as <name>.<time>.old beside the
// definition it was building, <name>.<time>, moved the new one in, and removed
// the old. A core stopped in that, and then upgraded, is found by this code:
// none of those files is an adoption's own.
//
//   - Stopped between its two moves, the stack has no definition, and the one
//     moved aside is its only copy: it goes back.
//   - Stopped before the old one was removed, the new definition is in place:
//     the old one is left where it is, and said (LeftAside), never removed.
//   - What it was still building was never a definition: it is removed.
//   - Two moved aside and no definition: nothing says which is the stack's.
//     Nothing is touched, and the answer names both.
func TestWhatAnOlderImportLeftIsNeverLost(t *testing.T) {
	ctx := context.Background()
	old := map[string]string{"compose.yaml": "services: {old: {}}\n", "extra.conf": "the old one's\n"}
	built := map[string]string{"compose.yaml": "services: {new: {}}\n"}
	fresh := func(t *testing.T) (*Host, string, string) {
		root, defs := filepath.Join(t.TempDir(), "services"), filepath.Join(t.TempDir(), "stacks")
		work := filepath.Join(defs, importDir)
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		return New(root, defs), defs, work
	}
	names := func(t *testing.T, dir string) []string {
		t.Helper()
		es, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range es {
			out = append(out, e.Name())
		}
		return out
	}

	t.Run("stopped between its two moves", func(t *testing.T) {
		h, defs, work := fresh(t)
		tree(t, filepath.Join(work, "blog.kx1"), built)
		tree(t, filepath.Join(work, "blog.kx1.old"), old)
		open, err := h.Unsettled(ctx)
		if err != nil || !reflect.DeepEqual(open, []string{"blog"}) {
			t.Fatalf("what is to be ended: %v, %v; want blog, which has no definition", open, err)
		}
		if err := h.Restore(ctx, "blog"); err != nil {
			t.Fatal(err)
		}
		if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, old) {
			t.Fatalf("the stack's definition = %v; want the one that was moved aside, whole", got)
		}
		if left := names(t, work); len(left) != 0 {
			t.Fatalf("left beside the definitions: %v", left)
		}
		if aside, _ := h.LeftAside(ctx); len(aside) != 0 {
			t.Fatalf("still said to be aside: %v", aside)
		}
	})
	t.Run("stopped before the old one was removed", func(t *testing.T) {
		h, defs, work := fresh(t)
		tree(t, filepath.Join(defs, "blog"), built)
		tree(t, filepath.Join(work, "blog.kx1.old"), old)
		if open, err := h.Unsettled(ctx); err != nil || len(open) != 0 {
			t.Fatalf("what is to be ended: %v, %v; want nothing: the stack has its definition", open, err)
		}
		for what, end := range map[string]func(context.Context, string) error{"going back": h.Restore, "going forward": h.Settle} {
			if err := end(ctx, "blog"); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if got := texts(t, filepath.Join(work, "blog.kx1.old")); !reflect.DeepEqual(got, old) {
				t.Fatalf("%s: the definition an older import moved aside = %v; want it left whole", what, got)
			}
			if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, built) {
				t.Fatalf("%s: the definition in place = %v; want it as it was", what, got)
			}
		}
		aside, err := h.LeftAside(ctx)
		if err != nil || !reflect.DeepEqual(aside, []string{filepath.Join(work, "blog.kx1.old")}) {
			t.Fatalf("what is said to be aside: %v, %v", aside, err)
		}
		// It is in nobody's way: the stack can be imported again.
		if open, err := h.unsettled("blog"); err != nil || open {
			t.Fatalf("the stack is held up by it: %v, %v", open, err)
		}
	})
	t.Run("stopped while it was building", func(t *testing.T) {
		h, defs, work := fresh(t)
		tree(t, filepath.Join(defs, "blog"), old)
		tree(t, filepath.Join(work, "blog.kx1"), built)
		if err := h.Restore(ctx, "blog"); err != nil {
			t.Fatal(err)
		}
		if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, old) {
			t.Fatalf("the definition in place = %v; want it untouched", got)
		}
		if left := names(t, work); len(left) != 0 {
			t.Fatalf("left beside the definitions: %v", left)
		}
	})
	t.Run("two moved aside and no definition", func(t *testing.T) {
		h, defs, work := fresh(t)
		tree(t, filepath.Join(work, "blog.kx1.old"), old)
		tree(t, filepath.Join(work, "blog.kx2.old"), built)
		err := h.Restore(ctx, "blog")
		if err == nil || !strings.Contains(err.Error(), "blog.kx1.old") || !strings.Contains(err.Error(), "blog.kx2.old") {
			t.Fatalf("going back with two to choose from: %v; want an answer that names both", err)
		}
		if left := names(t, work); !reflect.DeepEqual(left, []string{"blog.kx1.old", "blog.kx2.old"}) {
			t.Fatalf("beside the definitions: %v; want both left", left)
		}
		if _, err := os.Lstat(filepath.Join(defs, "blog")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a definition was put in place: %v", err)
		}
	})
	t.Run("an adoption of now beside what an older import left", func(t *testing.T) {
		h, defs, work := fresh(t)
		tree(t, filepath.Join(defs, "blog"), built)
		tree(t, filepath.Join(work, "blog.kx1.old"), old)
		src := filepath.Join(t.TempDir(), "blog")
		tree(t, src, map[string]string{"compose.yaml": "services: {newer: {}}\n"})
		if _, _, err := h.StageSource(ctx, "blog", src); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := h.StageSourcePaths(ctx, "blog", src, nil); err != nil {
			t.Fatal(err)
		}
		if err := h.Adopt(ctx, "blog", true, services.Adoption{SHA256: "aa", At: 1}); err != nil {
			t.Fatalf("an import beside what an older one left: %v", err)
		}
		if err := h.Restore(ctx, "blog"); err != nil {
			t.Fatal(err)
		}
		if got := texts(t, filepath.Join(defs, "blog")); !reflect.DeepEqual(got, built) {
			t.Fatalf("after going back the definition = %v; want the one this adoption replaced", got)
		}
		if got := texts(t, filepath.Join(work, "blog.kx1.old")); !reflect.DeepEqual(got, old) {
			t.Fatalf("what the older import moved aside = %v; want it left whole", got)
		}
	})
}
