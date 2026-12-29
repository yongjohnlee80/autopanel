package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	if err := h.Adopt(ctx, "blog", false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"blog/compose.yaml": "services: {}\n", "blog/.env": "TOKEN=secret\n", "blog/conf/a.conf": "a\n"}
	got := texts(t, defs)
	delete(got, filepath.Join(importDir, "blog.none")) // a folder, never a file; kept for clarity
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
	if err := h.Adopt(ctx, "blog", false); !errors.Is(err, services.ErrDuplicate) {
		t.Fatalf("an adoption over a definition, not asked to replace it = %v; want ErrDuplicate", err)
	}
	if got := definitions(); !reflect.DeepEqual(got, old) {
		t.Fatalf("a refused adoption changed the definition: %v", got)
	}

	if err := h.Adopt(ctx, "blog", true); err != nil {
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
	if err := h.Adopt(ctx, "blog", true); err != nil {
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
