package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A REGISTRY'S CREDENTIAL — a private image is pulled as a user of its
// registry. The credential is a stack's: kept sealed, given to that stack's
// pulls of that registry and to nothing else, never answered by a verb, and
// gone with the stack.
//
// Decision: docs/decisions/services.md#a-private-registrys-credential-is-the-stacks

// Credential is who a registry knows a stack's pulls as.
type Credential struct {
	User   string `json:"user"`
	Secret string `json:"secret"`
}

// Creds answers the credential for an image's registry, nil for none.
type Creds func(ctx context.Context, image string) (*Credential, error)

// Registries keep the stacks' credentials, sealed.
type Registries interface {
	// Put and Get are ErrVaultLocked while the vault is. Get's ok is false for a
	// registry the stack has none for, and needs no vault to say so.
	Put(ctx context.Context, stack, registry string, c Credential) error
	Get(ctx context.Context, stack, registry string) (c Credential, ok bool, err error)
	Drop(ctx context.Context, stack, registry string) error
	// Of are the registries each stack has one for, in order. No secret is read.
	Of(ctx context.Context) (map[string][]string, error)
}

// SetRegistries gives the module the credentials. Set once, before the verbs
// are served; without them no stack has one.
func (m *Module) SetRegistries(r Registries) { m.registries = r }

// RegistryAsk is services.registry.set's param, and with no secret, list's and
// remove's.
type RegistryAsk struct {
	Name     string `json:"name"`
	Registry string `json:"registry,omitempty"`
	User     string `json:"user,omitempty"`
	Secret   string `json:"secret,omitempty"`
}

// RegistryView is one credential, without its secret.
type RegistryView struct {
	Registry string `json:"registry"`
	User     string `json:"user,omitempty"` // "" while the vault is locked
}

var (
	ErrBadCredential = errors.New("services: that is no registry's credential")
	ErrNoCredential  = errors.New("services: the stack has no credential for that registry")
	ErrVaultLocked   = errors.New("services: the vault is locked")
)

var registryRE = regexp.MustCompile(`^(\[[0-9a-f:]+\]|[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?)(:[0-9]{1,5})?$`)

// ValidRegistry reports whether s names a registry as an image does: its host,
// and its port when it has one of its own.
func ValidRegistry(s string) bool { return len(s) <= 253 && registryRE.MatchString(s) }

// registryOf is the registry of a fully qualified image.
func registryOf(image string) string {
	host, _, _ := strings.Cut(image, "/")
	return host
}

// printable holds a user's name to one line of text. A secret may have more:
// some registries take a key file whole.
func printable(s string, most int) bool {
	if s == "" || len(s) > most {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (m *Module) registrySet(ctx context.Context, p RegistryAsk) (struct{}, error) {
	p.Registry = strings.ToLower(strings.TrimSpace(p.Registry))
	if !ValidRegistry(p.Registry) || !printable(p.User, 255) || strings.Contains(p.User, ":") ||
		p.Secret == "" || len(p.Secret) > 8192 || strings.Contains(p.Secret, "\x00") {
		return struct{}{}, ErrBadCredential
	}
	defer m.lock(p.Name)()
	// A private image is pulled by the stack's first apply: the credential can
	// be set as soon as the definition is there.
	if _, err := m.known(ctx, p.Name); errors.Is(err, ErrNotFound) {
		if err := m.defined(ctx, p.Name); err != nil {
			return struct{}{}, err
		}
	} else if err != nil {
		return struct{}{}, err
	}
	if m.registries == nil {
		return struct{}{}, ErrVaultLocked
	}
	return struct{}{}, m.registries.Put(ctx, p.Name, p.Registry, Credential{User: p.User, Secret: p.Secret})
}

// defined is ErrNotFound for a name with no definition in the stacks'
// directory.
func (m *Module) defined(ctx context.Context, name string) error {
	names, err := m.host.Available(ctx)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == name {
			return nil
		}
	}
	return ErrNotFound
}

func (m *Module) registryList(ctx context.Context, p RegistryAsk) ([]RegistryView, error) {
	if !ValidName(p.Name) {
		return nil, ErrBadName
	}
	out := []RegistryView{}
	if m.registries == nil {
		return out, nil
	}
	of, err := m.registries.Of(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range of[p.Name] {
		v := RegistryView{Registry: r}
		switch c, ok, err := m.registries.Get(ctx, p.Name, r); {
		case errors.Is(err, ErrVaultLocked):
		case err != nil:
			return nil, err
		case ok:
			v.User = c.User
		}
		out = append(out, v)
	}
	return out, nil
}

func (m *Module) registryRemove(ctx context.Context, p RegistryAsk) (struct{}, error) {
	if !ValidName(p.Name) {
		return struct{}{}, ErrBadName
	}
	defer m.lock(p.Name)()
	if m.registries == nil {
		return struct{}{}, ErrNoCredential
	}
	of, err := m.registries.Of(ctx)
	if err != nil {
		return struct{}{}, err
	}
	for _, r := range of[p.Name] {
		if r == p.Registry {
			return struct{}{}, m.registries.Drop(ctx, p.Name, r)
		}
	}
	return struct{}{}, ErrNoCredential
}

// dropCredentials forgets every credential of a stack that is being removed.
func (m *Module) dropCredentials(ctx context.Context, name string) error {
	if m.registries == nil {
		return nil
	}
	of, err := m.registries.Of(ctx)
	if err != nil {
		return err
	}
	for _, r := range of[name] {
		if err := m.registries.Drop(ctx, name, r); err != nil {
			return err
		}
	}
	return nil
}

// credential is the one the stack has for an image's registry, nil for none.
func (m *Module) credential(ctx context.Context, name, image string) (*Credential, error) {
	if m.registries == nil {
		return nil, nil
	}
	c, ok, err := m.registries.Get(ctx, name, registryOf(image))
	if err != nil {
		return nil, fmt.Errorf("the credential for %s: %w", registryOf(image), err)
	}
	if !ok {
		return nil, nil
	}
	return &c, nil
}

// pullImage pulls an image of the stack, as the user its registry knows it by.
func (m *Module) pullImage(ctx context.Context, name, image string) (string, error) {
	c, err := m.credential(ctx, name, image)
	if err != nil {
		return "", err
	}
	return m.host.Pull(ctx, name, image, c)
}

// credentialFindings names each registry of name's images that a credential is
// kept for: by its name, as a sealed value is.
func (m *Module) credentialFindings(ctx context.Context, name string, st Stack) []Finding {
	if m.registries == nil {
		return nil
	}
	of, err := m.registries.Of(ctx)
	if err != nil {
		return nil // the pull says it
	}
	has := map[string]bool{}
	for _, r := range of[name] {
		has[r] = true
	}
	var out []Finding
	for _, s := range st.Services {
		if r := registryOf(s.Image); has[r] {
			out = append(out, Finding{ID: "registry-credential", Severity: Warning, Service: s.Name, Detail: short(r)})
		}
	}
	return out
}
