package services

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// vaultRows is Registries in memory.
type vaultRows struct {
	kept   map[string]map[string]Credential
	locked bool
}

func (v *vaultRows) Put(_ context.Context, stack, registry string, c Credential) error {
	if v.locked {
		return ErrVaultLocked
	}
	if v.kept == nil {
		v.kept = map[string]map[string]Credential{}
	}
	if v.kept[stack] == nil {
		v.kept[stack] = map[string]Credential{}
	}
	v.kept[stack][registry] = c
	return nil
}

func (v *vaultRows) Get(_ context.Context, stack, registry string) (Credential, bool, error) {
	c, ok := v.kept[stack][registry]
	if ok && v.locked {
		return Credential{}, false, ErrVaultLocked
	}
	return c, ok, nil
}

func (v *vaultRows) Drop(_ context.Context, stack, registry string) error {
	delete(v.kept[stack], registry)
	return nil
}

func (v *vaultRows) Of(context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	for stack, of := range v.kept {
		for r := range of {
			out[stack] = append(out[stack], r)
		}
		sort.Strings(out[stack])
	}
	return out, nil
}

func TestAPrivateImageIsPulledAsItsStacksUser(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	v := &vaultRows{}
	f.m.SetRegistries(v)
	bob := Credential{User: "bob", Secret: "s3cret"}
	f.h.private = map[string]*Credential{"example.com": &bob}

	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: f.accept("shop")}); err == nil || !strings.Contains(err.Error(), "authentication required") {
		t.Fatalf("an add with no credential = %v", err)
	}
	set := func(name, registry, user, secret string) error {
		_, err := f.m.registrySet(ctx, RegistryAsk{Name: name, Registry: registry, User: user, Secret: secret})
		return err
	}
	if err := set("shop", " Example.com ", bob.User, bob.Secret); err != nil {
		t.Fatal(err)
	}
	r, err := f.m.check(ctx, CheckAsk{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	said := 0
	for _, fd := range r.Findings {
		if fd.ID == "registry-credential" && fd.Detail == "example.com" && fd.Severity == Warning {
			said++
		}
		if strings.Contains(fd.Detail, bob.Secret) {
			t.Errorf("the review shows the secret: %+v", fd)
		}
	}
	if said != 2 {
		t.Errorf("the review names the credential %d times, for two services of it: %+v", said, r.Findings)
	}
	if _, err := f.apply("shop"); err != nil {
		t.Fatalf("an apply with the credential = %v", err)
	}
	f.h.registry["example.com/web:1"] = digestB
	if d := f.ended(f.deploy("").ID); d.Outcome != DeployStayed {
		t.Errorf("a deploy with it ended %+v", d)
	}

	// What is answered is its registry and its user, and no secret.
	list, err := f.m.registryList(ctx, RegistryAsk{Name: "shop"})
	if err != nil || !reflect.DeepEqual(list, []RegistryView{{Registry: "example.com", User: "bob"}}) {
		t.Errorf("the list = %+v, %v", list, err)
	}
	views, _ := f.m.list(ctx, struct{}{})
	if !reflect.DeepEqual(views[0].Registries, []string{"example.com"}) {
		t.Errorf("the stack's registries = %v", views[0].Registries)
	}

	// With the vault locked a deploy says why, and changes nothing.
	v.locked = true
	f.h.registry["example.com/web:1"] = digestA
	if d := f.ended(f.deploy("").ID); d.Outcome != DeployUnchanged || !strings.Contains(d.Why, "the vault is locked") {
		t.Errorf("a deploy with the vault locked ended %+v", d)
	}
	if list, err := f.m.registryList(ctx, RegistryAsk{Name: "shop"}); err != nil || !reflect.DeepEqual(list, []RegistryView{{Registry: "example.com"}}) {
		t.Errorf("the list with the vault locked = %+v, %v", list, err)
	}
	if err := set("shop", "ghcr.io", "bob", "x"); !errors.Is(err, ErrVaultLocked) {
		t.Errorf("a set with the vault locked = %v", err)
	}
	v.locked = false

	// Another stack has none of it, and it goes with this one.
	if c, err := f.m.credential(ctx, "blog", "example.com/web:1"); c != nil || err != nil {
		t.Errorf("another stack's credential = %+v, %v", c, err)
	}
	if err := set("shop", "ghcr.io", "bob", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.remove(ctx, Remove{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	if len(v.kept["shop"]) != 0 {
		t.Errorf("credentials outlived their stack: %d", len(v.kept["shop"]))
	}
}

func TestWhatACredentialMayBe(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	v := &vaultRows{}
	f.m.SetRegistries(v)
	for what, a := range map[string]RegistryAsk{
		"no registry":            {User: "bob", Secret: "x"},
		"a registry with a path": {Registry: "ghcr.io/acme", User: "bob", Secret: "x"},
		"an address":             {Registry: "https://ghcr.io", User: "bob", Secret: "x"},
		"no user":                {Registry: "ghcr.io", Secret: "x"},
		"a user with a colon":    {Registry: "ghcr.io", User: "bob:x", Secret: "x"},
		"no secret":              {Registry: "ghcr.io", User: "bob"},
		"a secret with a NUL":    {Registry: "ghcr.io", User: "bob", Secret: "x\x00y"},
		"a secret too long":      {Registry: "ghcr.io", User: "bob", Secret: strings.Repeat("x", 8193)},
	} {
		a.Name = "shop"
		if _, err := f.m.registrySet(ctx, a); !errors.Is(err, ErrBadCredential) {
			t.Errorf("%s = %v; want ErrBadCredential", what, err)
		}
	}
	good := RegistryAsk{Name: "nothing", Registry: "localhost:5000", User: "bob", Secret: "x"}
	if _, err := f.m.registrySet(ctx, good); !errors.Is(err, ErrNotFound) {
		t.Errorf("for a stack with no row and no definition = %v", err)
	}
	good.Name = "shop" // a definition and no row yet: its first apply pulls
	if _, err := f.m.registrySet(ctx, good); err != nil {
		t.Errorf("before the stack is added = %v", err)
	}
	if _, err := f.m.registryRemove(ctx, RegistryAsk{Name: "shop", Registry: "ghcr.io"}); !errors.Is(err, ErrNoCredential) {
		t.Errorf("removing one it has not = %v", err)
	}
	if _, err := f.m.registryRemove(ctx, RegistryAsk{Name: "shop", Registry: "localhost:5000"}); err != nil || len(v.kept["shop"]) != 0 {
		t.Errorf("removing it = %v, %d left", err, len(v.kept["shop"]))
	}
	for image, want := range map[string]string{"docker.io/library/alpine:3": "docker.io", "localhost:5000/a/b@sha256:ab": "localhost:5000", "ghcr.io/x": "ghcr.io"} {
		if got := registryOf(image); got != want {
			t.Errorf("the registry of %s = %q", image, got)
		}
	}
}
