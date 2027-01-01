package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// stackRegistries keep the stacks' credentials for private registries in the
// vault, each as stack/<stack>/registry/<registry>. No definition can name one:
// a stack's sealed references are the keys its owner made, and one level deep.
type stackRegistries struct {
	st    *store.Store
	vault *keyslot.Vault
}

func registrySecret(stack, registry string) string {
	return "stack/" + stack + "/registry/" + registry
}

func (r stackRegistries) Put(ctx context.Context, stack, registry string, c services.Credential) error {
	if !r.vault.Unlocked() {
		return services.ErrVaultLocked
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	defer clear(b)
	return r.st.PutSecret(ctx, r.vault, registrySecret(stack, registry), b)
}

func (r stackRegistries) Get(ctx context.Context, stack, registry string) (services.Credential, bool, error) {
	var c services.Credential
	names, err := r.st.SecretNames(ctx)
	if err != nil {
		return c, false, err
	}
	want, has := registrySecret(stack, registry), false
	for _, n := range names {
		has = has || n == want
	}
	if !has {
		return c, false, nil
	}
	if !r.vault.Unlocked() {
		return c, false, services.ErrVaultLocked
	}
	b, err := r.st.Secret(ctx, r.vault, want)
	switch {
	case errors.Is(err, store.ErrNoSecret):
		return c, false, nil
	case errors.Is(err, keyslot.ErrLocked):
		return c, false, services.ErrVaultLocked
	case err != nil:
		return c, false, err
	}
	defer clear(b)
	return c, true, json.Unmarshal(b, &c)
}

func (r stackRegistries) Drop(ctx context.Context, stack, registry string) error {
	return r.st.DeleteSecret(ctx, registrySecret(stack, registry))
}

func (r stackRegistries) Of(ctx context.Context) (map[string][]string, error) {
	names, err := r.st.SecretNames(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, n := range names {
		rest, ok := strings.CutPrefix(n, "stack/")
		if !ok {
			continue
		}
		if stack, registry, ok := strings.Cut(rest, "/registry/"); ok && !strings.Contains(stack, "/") {
			out[stack] = append(out[stack], registry)
		}
	}
	return out, nil
}
