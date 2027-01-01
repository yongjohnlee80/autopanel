package app

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// TestARegistrysCredentialIsKeptSealed: in the vault, by its stack; what is
// beside it under the stack's name is no credential.
func TestARegistrysCredentialIsKeptSealed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Engine: dao.DialectSQLite, Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	vault := &keyslot.Vault{}
	r := stackRegistries{st: st, vault: vault}
	bob := services.Credential{User: "bob", Secret: "s3cret-value"}
	if err := r.Put(ctx, "shop", "ghcr.io", bob); !errors.Is(err, services.ErrVaultLocked) {
		t.Fatalf("a put with the vault locked = %v", err)
	}
	mk, err := keyslot.NewMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	vault.Unlock(mk)
	for _, reg := range []string{"localhost:5000", "ghcr.io"} {
		if err := r.Put(ctx, "shop", reg, bob); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutSecret(ctx, vault, "stack/mail/recovery", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := r.Get(ctx, "shop", "ghcr.io"); err != nil || !ok || got != bob {
		t.Errorf("Get = %v, %v; want what was put", ok, err)
	}
	if _, ok, err := r.Get(ctx, "blog", "ghcr.io"); ok || err != nil {
		t.Errorf("another stack's = %v, %v", ok, err)
	}
	of, err := r.Of(ctx)
	if err != nil || !reflect.DeepEqual(of, map[string][]string{"shop": {"ghcr.io", "localhost:5000"}}) {
		t.Errorf("Of = %v, %v", of, err)
	}
	log, err := st.AuditLog(ctx, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, e := range log {
		named = named || e.Subject == "secret stack/shop/registry/ghcr.io"
		if strings.Contains(e.Subject+e.Detail, bob.Secret) {
			t.Error("the audit log holds the secret")
		}
	}
	if !named {
		t.Error("the audit log does not name the credential that was set")
	}
	vault = &keyslot.Vault{}
	r.vault = vault
	if _, ok, err := r.Get(ctx, "shop", "ghcr.io"); ok || !errors.Is(err, services.ErrVaultLocked) {
		t.Errorf("Get with the vault locked = %v, %v", ok, err)
	}
	if _, ok, err := r.Get(ctx, "shop", "quay.io"); ok || err != nil {
		t.Errorf("one it has not, with the vault locked = %v, %v; want none, and no error", ok, err)
	}
	if err := r.Drop(ctx, "shop", "ghcr.io"); err != nil {
		t.Fatal(err)
	}
	if of, _ := r.Of(ctx); len(of["shop"]) != 1 {
		t.Errorf("after a drop = %v", of)
	}
}
