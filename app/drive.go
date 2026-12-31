package app

import (
	"context"
	"errors"
	"strings"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// drivePeople is who calls the drive: a user signed in from a browser or on
// the console, read from the auth module at every call. A token is nobody
// here: it reaches no drive (docs/decisions/drive.md#who-may-do-what).
type drivePeople struct{ am driveCallers }

// driveCallers is what the drive needs of the auth module: the enabled user
// a call is for.
type driveCallers interface {
	Caller(ctx context.Context) (auth.User, error)
	Confirm(ctx context.Context, u auth.User, passphrase string) error
}

// Confirm asks the auth module for the caller's passphrase again, and says in
// the drive's words what it answered.
func (p drivePeople) Confirm(ctx context.Context, passphrase string) error {
	u, err := p.am.Caller(ctx)
	if err != nil {
		return err
	}
	err = p.am.Confirm(ctx, u, passphrase)
	switch {
	case errors.Is(err, auth.ErrBadLogin):
		return coredrive.ErrPassphrase
	case errors.Is(err, auth.ErrThrottled):
		return coredrive.ErrWait
	}
	return err
}

func (p drivePeople) Caller(ctx context.Context) (coredrive.Caller, error) {
	if strings.HasPrefix(module.Principal(ctx), "token:") {
		return coredrive.Caller{}, coredrive.ErrNotMember
	}
	u, err := p.am.Caller(ctx)
	if err != nil {
		return coredrive.Caller{}, err
	}
	c := coredrive.Caller{ID: u.ID}
	if s, ok := auth.SessionOf(ctx); ok {
		h := auth.SessionHash(s.Cookie)
		c.Session = h[:]
	}
	return c, nil
}

// driveOnSetting is the panel setting that turns the drive on: "1" is on,
// and a host that never set it has no drive.
const driveOnSetting = "drive.on"

// driveSwitch keeps whether the drive is on as a panel setting.
type driveSwitch struct{ st apiSettings }

func (s driveSwitch) On(ctx context.Context) (bool, error) {
	v, _, err := s.st.Setting(ctx, driveOnSetting)
	return v == "1", err
}

func (s driveSwitch) Set(ctx context.Context, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.st.PutSetting(ctx, driveOnSetting, v)
}

// driveVault is the drive's Vault: the store's secret table, sealed under
// the master key, as mail's is.
type driveVault struct {
	st    *store.Store
	vault *keyslot.Vault
}

func (v driveVault) Put(ctx context.Context, name string, value []byte) error {
	if !v.vault.Unlocked() {
		return coredrive.ErrLocked
	}
	return v.st.PutSecret(ctx, v.vault, name, value)
}

func (v driveVault) Get(ctx context.Context, name string) ([]byte, error) {
	if !v.vault.Unlocked() {
		return nil, coredrive.ErrLocked
	}
	b, err := v.st.Secret(ctx, v.vault, name)
	if errors.Is(err, store.ErrNoSecret) {
		return nil, coredrive.ErrNoSecret
	}
	return b, err
}

// driveSessionLive is the browser login's rule for the session an upload
// belongs to: a session of the application host that is not over.
func driveSessionLive(s coredrive.Session, at time.Time) bool {
	return s.Host == auth.HostApp && !auth.SessionOver(s.Host, s.Created, s.Seen, at)
}
