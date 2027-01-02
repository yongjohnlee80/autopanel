package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/services"
	hostbackup "github.com/yongjohnlee80/autopanel/host/backup"
	hostservices "github.com/yongjohnlee80/autopanel/host/services"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// Where the backups' settings are, and what is noted beside them; two are sealed.
const (
	backupPlace    = "backup.place"
	backupRecovery = "backup.recovery"
	backupPlan     = "backup.plan"
	backupCare     = "backup.care"
	backupKey      = "backup/key"
	backupRemote   = "backup/remote"
)

const (
	backupCache   = "/var/cache/autopanel/restic"
	backupRuntime = systemRuntime + "/backup"
	coreEnvFile   = "/etc/autopanel/autopanel.env"
)

// backupSettings are core/backup's, in the store and the vault.
type backupSettings struct {
	st    *store.Store
	vault *keyslot.Vault
}

// place is where the repository is; false when none was named.
func (b backupSettings) place(ctx context.Context) (p hostbackup.Place, set bool, err error) {
	set, err = b.kept(ctx, backupPlace, &p)
	return p, set, err
}

// holds reports whether the copies go to that bucket.
func (b backupSettings) holds(ctx context.Context, d coredrive.Bucket) (bool, error) {
	p, set, err := b.place(ctx)
	return set && sameBucket(p, d), err
}

func sameBucket(p hostbackup.Place, d coredrive.Bucket) bool {
	return p.Folder == "" && d.Name == p.Bucket && hostOf(d.Endpoint) == hostOf(p.Endpoint)
}

func (b backupSettings) Place(ctx context.Context) (string, error) {
	p, set, err := b.place(ctx)
	if err != nil || !set {
		return "", err
	}
	return p.String(), nil
}

func (b backupSettings) Able(ctx context.Context) error {
	if _, set, err := b.place(ctx); err != nil || !set {
		return errors.Join(err, backup.ErrNoPlace)
	}
	if !b.vault.Unlocked() {
		return backup.ErrLocked
	}
	return nil
}

func (b backupSettings) Recovery(ctx context.Context) (r backup.Recovery, err error) {
	_, err = b.kept(ctx, backupRecovery, &r)
	return r, err
}

func (b backupSettings) SetRecovery(ctx context.Context, r backup.Recovery) error {
	v, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return b.st.Keep(ctx, [2]string{backupRecovery, string(v)})
}

// kept reads a note of AutoPanel's own, or a setting, into to; false for none.
func (b backupSettings) kept(ctx context.Context, name string, to any) (bool, error) {
	v, set, err := b.st.Setting(ctx, name)
	if err != nil || !set || v == "" {
		return false, err
	}
	return true, json.Unmarshal([]byte(v), to)
}

func (b backupSettings) Plan(ctx context.Context) (backup.Plan, error) {
	var p backup.Plan
	set, err := b.kept(ctx, backupPlan, &p)
	if err != nil || !set {
		return backup.DefaultPlan(), err
	}
	return p, nil
}

func (b backupSettings) SetPlan(ctx context.Context, p backup.Plan) error {
	v, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return b.st.PutSetting(ctx, backupPlan, string(v))
}

func (b backupSettings) Care(ctx context.Context) (c backup.Care, err error) {
	_, err = b.kept(ctx, backupCare, &c)
	return c, err
}

func (b backupSettings) SetCare(ctx context.Context, c backup.Care) error {
	v, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return b.st.Keep(ctx, [2]string{backupCare, string(v)})
}

func (b backupSettings) Here(ctx context.Context) (string, error) {
	p, _, err := b.place(ctx)
	return p.Folder, err
}

// secrets are the repository's key, and a bucket's credential where there is one.
func (b backupSettings) secrets(ctx context.Context) (key []byte, remote hostbackup.Remote, err error) {
	if !b.vault.Unlocked() {
		return nil, remote, backup.ErrLocked
	}
	if key, err = b.st.Secret(ctx, b.vault, backupKey); err != nil {
		return nil, remote, err
	}
	v, err := b.st.Secret(ctx, b.vault, backupRemote)
	if errors.Is(err, store.ErrNoSecret) {
		return key, remote, nil
	}
	if err != nil {
		return nil, remote, err
	}
	return key, remote, json.Unmarshal(v, &remote)
}

func (b backupSettings) restic(p hostbackup.Place) *hostbackup.Restic {
	return &hostbackup.Restic{Place: p, Secrets: b.secrets, Runtime: backupRuntime, Cache: backupCache}
}

// runID names a run.
func runID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // it never fails
	return hex.EncodeToString(b[:])
}

// backupsOf is the backups of this core: what runs them is made by the settings
// as they are then.
func backupsOf(cfg Config, st *store.Store, vault *keyslot.Vault, svcs *services.Module, sees func(context.Context) bool, log *slog.Logger) *backup.Module {
	set := backupSettings{st: st, vault: vault}
	return backup.NewModule(set, func(ctx context.Context) (*backup.Runner, backup.Keys, error) {
		p, _, err := set.place(ctx)
		if err != nil {
			return nil, nil, err
		}
		r := set.restic(p)
		repo := &hostbackup.Repository{Restic: r, Now: time.Now, Stack: copiedStack(cfg, st, backupRuntime),
			Self: hostbackup.Self{Dir: filepath.Join(cfg.StateDir, "backup"), Paths: ownPaths(cfg),
				Store: func(ctx context.Context, dir string) error { return st.CopyTo(ctx, storeConfig(cfg), dir) },
				Look:  func(ctx context.Context, dir string) error { return store.LookAtCopy(ctx, storeConfig(cfg), dir) },
				Sheet: func(ctx context.Context) (backup.HostSheet, error) {
					head, err := store.Peek(ctx, storeConfig(cfg))
					return backup.HostSheet{AutoPanel: Version, Engine: st.Engine(), Script: head}, err
				}}}
		return &backup.Runner{Store: st.Backups(), Stacks: svcs.Halts(), Repository: repo, Mail: mail.Stack, Now: time.Now, NewID: runID, Log: log}, r, nil
	}, sees, log)
}

// ownPaths are the settings' file and the stacks' definitions, as far as they
// are there. The folder they are in is not named: the keyfile is in it too.
func ownPaths(cfg Config) (out []string) {
	for _, p := range []string{coreEnvFile, cfg.Stacks} {
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// copiedStack tells what of a stack is copied, and writes its sheet beside it,
// below runtime.
func copiedStack(cfg Config, st *store.Store, runtime string) func(context.Context, string, string) (hostbackup.Stack, error) {
	host := hostservices.New(cfg.Services, cfg.Stacks)
	return func(ctx context.Context, name, run string) (hostbackup.Stack, error) {
		s, err := st.Services().Get(ctx, name)
		if err != nil {
			return hostbackup.Stack{}, err
		}
		home, folders, err := host.Copied(name, s.Applied)
		if err != nil {
			return hostbackup.Stack{}, err
		}
		sheet := backup.StackSheet{Version: backup.SheetVersion, Run: run, Stack: name, At: time.Now().Unix(), Home: home, Folders: folders}
		if sheet.Owner, err = host.Owner(name); err != nil {
			return hostbackup.Stack{}, err
		}
		if sheet.Applied, err = json.Marshal(s.Applied); err != nil {
			return hostbackup.Stack{}, err
		}
		b, err := json.MarshalIndent(sheet, "", "  ")
		if err != nil {
			return hostbackup.Stack{}, err
		}
		dir := filepath.Join(runtime, "sheet")
		if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
			return hostbackup.Stack{}, err
		}
		return hostbackup.Stack{Home: home, Folders: folders, Sheet: dir}, os.WriteFile(filepath.Join(dir, backup.StackSheetFile), b, 0o600)
	}
}
