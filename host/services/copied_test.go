package services

import (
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
	made := filepath.Join(root, "shop", volumesDir, "shop-db", "_data")
	if err := os.MkdirAll(made, 0o700); err != nil {
		t.Fatal(err)
	}
	a := services.Applied{Units: []services.UnitFile{{Path: "x/shop-web.container", Kind: services.KindContainer},
		{Path: "x/shop-db.volume", Kind: services.KindVolume}, {Path: "x/shop-never.volume", Kind: services.KindVolume}}}
	home, folders, err := h.Copied("shop", a)
	if err != nil || home != filepath.Join(root, "shop") || !slices.Equal(folders, []string{"stack", volumesDir + "/shop-db/_data"}) {
		t.Errorf("%s, %q, %v", home, folders, err)
	}
}

// TestOwnerNeedsTheStacksUser and a range for it in both tables.
func TestOwnerNeedsTheStacksUser(t *testing.T) {
	if _, err := New(t.TempDir(), "").Owner("no-such-stack-here"); err == nil {
		t.Error("a stack with no user has an owner")
	}
}
