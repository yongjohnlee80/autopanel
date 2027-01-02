package services

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// TestWhatOfAStackIsCopied: its folder and the volumes Podman made, and nothing
// else of its user's home.
func TestWhatOfAStackIsCopied(t *testing.T) {
	root := t.TempDir()
	h := New(root, "")
	made := filepath.Join(root, "nosuch9", volumesDir, "nosuch9-db", "_data")
	if err := os.MkdirAll(made, 0o700); err != nil {
		t.Fatal(err)
	}
	a := services.Applied{Units: []services.UnitFile{{Path: "x/nosuch9-web.container", Kind: services.KindContainer},
		{Path: "x/nosuch9-db.volume", Kind: services.KindVolume}, {Path: "x/nosuch9-never.volume", Kind: services.KindVolume}}}
	home, folders, left, err := h.Copied(context.Background(), "nosuch9", a)
	if err != nil || home != filepath.Join(root, "nosuch9") || !slices.Equal(folders, []string{"stack", volumesDir + "/nosuch9-db/_data"}) || !slices.Equal(left, []string{"nosuch9-never"}) {
		t.Errorf("%s, %q, left out %q, %v", home, folders, left, err)
	}
}

// TestOwnerNeedsTheStacksUser and a range for it in both tables.
func TestOwnerNeedsTheStacksUser(t *testing.T) {
	if _, err := New(t.TempDir(), "").Owner("no-such-stack-here"); err == nil {
		t.Error("a stack with no user has an owner")
	}
}

// TestAStacksDataIsWhatItWrites, without what lies in another of it; "a-b" is
// not in "a".
func TestAStacksDataIsWhatItWrites(t *testing.T) {
	vol := services.UnitFile{Path: "x/shop-db.volume", Kind: services.KindVolume}
	got, err := Data(services.Applied{Data: []string{"b", "a/inner", "a", "a-b"}, Units: []services.UnitFile{vol, {Path: "x/shop-web.container", Kind: services.KindContainer}}})
	if want := []string{volumesDir + "/shop-db/_data", "stack/a", "stack/a-b", "stack/b"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%q, %v; want %q", got, err, want)
	}
	for _, d := range []string{".", "", "../x"} {
		if _, err := Data(services.Applied{Data: []string{d}}); err == nil {
			t.Errorf("%q is data apart from the definition", d)
		}
	}
}
