package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/services"
	hostbackup "github.com/yongjohnlee80/autopanel/host/backup"
	hostservices "github.com/yongjohnlee80/autopanel/host/services"
	"github.com/yongjohnlee80/autopanel/internal/budget"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/store"
)

// Where the backups' settings are, and what is noted beside them; two are sealed.
const (
	backupPlace  = "backup.place" // with its credential's name and its recovery key: one setting, set at once
	backupPlan   = "backup.plan"
	backupCare   = "backup.care"
	backupKey    = "backup/key"
	backupRemote = "backup/remote/" // and a number: each setting up keeps its own, and the last one's goes after
)

const (
	backupCache   = "/var/cache/autopanel/restic"
	backupRuntime = systemRuntime + "/backup"
	backupLock    = "/run/autopanel-backup.lock"
	coreEnvFile   = "/etc/autopanel/autopanel.env"
)

// backupSettings are core/backup's, in the store and the vault.
type backupSettings struct {
	st    *store.Store
	vault *keyslot.Vault
}

// placed is the place with what belongs to it. It is one setting, so that a
// place never has another's credential or recovery key.
type placed struct {
	hostbackup.Place
	Remote   string          `json:"remote,omitempty"` // the sealed credential's name
	Recovery backup.Recovery `json:"recovery"`
	Since    int64           `json:"since"`
}

// place is where the repository is; false when none was named.
func (b backupSettings) place(ctx context.Context) (p placed, set bool, err error) {
	set, err = b.kept(ctx, backupPlace, &p)
	return p, set, err
}

func (b backupSettings) setPlace(ctx context.Context, p placed) error {
	v, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return b.st.PutSetting(ctx, backupPlace, string(v))
}

// holds reports whether the copies go to that bucket.
func (b backupSettings) holds(ctx context.Context, d coredrive.Bucket) (bool, error) {
	p, set, err := b.place(ctx)
	return set && sameBucket(p.Place, d), err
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

func (b backupSettings) Since(ctx context.Context) (int64, error) {
	p, _, err := b.place(ctx)
	return p.Since, err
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

func (b backupSettings) Recovery(ctx context.Context) (backup.Recovery, error) {
	p, _, err := b.place(ctx)
	return p.Recovery, err
}

func (b backupSettings) SetRecovery(ctx context.Context, r backup.Recovery) error {
	p, set, err := b.place(ctx)
	if err != nil || !set {
		return errors.Join(err, backup.ErrNoPlace)
	}
	p.Recovery = r
	return b.setPlace(ctx, p)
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

// key is this host's own key to the repository.
func (b backupSettings) key(ctx context.Context) ([]byte, error) {
	if !b.vault.Unlocked() {
		return nil, backup.ErrLocked
	}
	return b.st.Secret(ctx, b.vault, backupKey)
}

// remote is the credential of that name; "" has none.
func (b backupSettings) remote(ctx context.Context, name string) (r hostbackup.Remote, err error) {
	if name == "" {
		return r, nil
	}
	if !b.vault.Unlocked() {
		return r, backup.ErrLocked
	}
	v, err := b.st.Secret(ctx, b.vault, name)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(v, &r)
}

// restic is restic on that place, with the credential that remote answers.
func (b backupSettings) restic(p hostbackup.Place, remote func(context.Context) (hostbackup.Remote, error)) *hostbackup.Restic {
	return &hostbackup.Restic{Place: p, Runtime: backupRuntime, Cache: backupCache, Get: fetchRestic,
		Secrets: func(ctx context.Context) ([]byte, hostbackup.Remote, error) {
			key, err := b.key(ctx)
			if err != nil {
				return nil, hostbackup.Remote{}, err
			}
			r, err := remote(ctx)
			return key, r, err
		}}
}

func fetchRestic(ctx context.Context) error {
	return hostbackup.Fetch(ctx, http.DefaultClient, runtime.GOARCH, hostbackup.Program)
}

// lockBackups keeps the core's runs and a setting up at a terminal apart.
func lockBackups() (func(), error) {
	release, err := hostbackup.Lock(backupLock)
	if errors.Is(err, hostbackup.ErrBusy) {
		return nil, backup.ErrBusy
	}
	return release, err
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
	return backup.NewModule(set, func(ctx context.Context) (*backup.Tools, error) {
		p, _, err := set.place(ctx)
		if err != nil {
			return nil, err
		}
		r := set.restic(p.Place, func(ctx context.Context) (hostbackup.Remote, error) { return set.remote(ctx, p.Remote) })
		repo := &hostbackup.Repository{Restic: r, Now: time.Now, Stack: copiedStack(cfg, st, backupRuntime),
			Self: hostbackup.Self{Dir: filepath.Join(cfg.StateDir, "backup"), Paths: ownPaths(cfg),
				Store: func(ctx context.Context, dir string) error { return st.CopyTo(ctx, storeConfig(cfg), dir) },
				Look:  func(ctx context.Context, dir string) error { return store.LookAtCopy(ctx, storeConfig(cfg), dir) },
				Sheet: func(ctx context.Context) (backup.HostSheet, error) {
					head, err := store.Peek(ctx, storeConfig(cfg))
					return backup.HostSheet{AutoPanel: Version, Engine: st.Engine(), Script: head}, err
				}}}
		host := hostservices.New(cfg.Services, cfg.Stacks)
		shelf := &hostbackup.Shelf{Restic: r, Root: cfg.Services, Owner: host.Owner}
		return &backup.Tools{Keys: r,
			Runner:   &backup.Runner{Store: st.Backups(), Stacks: svcs.Halts(), Repository: repo, Mail: mail.Stack, Now: time.Now, NewID: runID, Log: log, Stuck: stuckData(st)},
			Restorer: &backup.Restorer{Store: st.Backups(), Stacks: svcs.Halts(), Shelf: shelf, Now: time.Now, Log: log},
			Copies:   copies{r, shelf, st.Services()},
		}, nil
	}, lockBackups, sees, log)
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
// in the folder below.
func copiedStack(cfg Config, st *store.Store, below string) func(context.Context, string, string) (hostbackup.Stack, error) {
	host := hostservices.New(cfg.Services, cfg.Stacks)
	return func(ctx context.Context, name, run string) (hostbackup.Stack, error) {
		s, err := st.Services().Get(ctx, name)
		if err != nil {
			return hostbackup.Stack{}, err
		}
		home, folders, left, err := host.Copied(ctx, name, s.Applied)
		if err != nil {
			return hostbackup.Stack{}, err
		}
		sheet := backup.StackSheet{Version: backup.SheetVersion, Run: run, Stack: name, At: time.Now().Unix(), Home: home, Folders: folders, LeftOut: left}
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
		dir := filepath.Join(below, "sheet")
		if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
			return hostbackup.Stack{}, err
		}
		return hostbackup.Stack{Home: home, Folders: folders, Sheet: dir, Without: strings.Join(left, " ")}, os.WriteFile(filepath.Join(dir, backup.StackSheetFile), b, 0o600)
	}
}

// stuckData reports whether the data of a stack is that of a restore that is
// stuck: by its name for a run, and by its id for the stacks themselves.
func stuckData(st *store.Store) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, name string) (bool, error) {
		s, err := st.Services().Get(ctx, name)
		if errors.Is(err, services.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return stuckByID(st)(ctx, s.ID)
	}
}

func stuckByID(st *store.Store) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, id string) (bool, error) {
		all, err := st.Backups().RestoresOf(ctx, id)
		_, stuck := backup.StuckIn(all)
		return stuck, err
	}
}

// copies are core/backup's: the repository's list, and what a review needs of a
// copy, of the stack's definition and of this host.
type copies struct {
	*hostbackup.Restic
	shelf *hostbackup.Shelf
	all   services.Store
}

func (c copies) List(ctx context.Context, stack string) ([]backup.Kept, error) {
	return c.Copies(ctx, stack)
}

func (c copies) Forget(ctx context.Context, r backup.Restore) error { return c.shelf.Forget(ctx, r) }

func (c copies) Facts(ctx context.Context, stack, snapshot string) (f backup.Facts, err error) {
	s, err := c.all.Get(ctx, stack)
	if errors.Is(err, services.ErrNotFound) {
		return f, backup.ErrNoStack
	}
	if err != nil {
		return f, err
	}
	list, err := c.Copies(ctx, stack)
	if err != nil {
		return f, err
	}
	i := slices.IndexFunc(list, func(k backup.Kept) bool { return k.Snapshot == snapshot && k.Stack != backup.Host })
	if i < 0 {
		return f, backup.ErrNoCopy
	}
	sheet, err := c.Sheet(ctx, snapshot)
	if err != nil {
		return f, err
	}
	var then services.Applied
	if err := json.Unmarshal(sheet.Applied, &then); err != nil {
		return f, fmt.Errorf("backup: the definition in the copy's sheet: %w", err)
	}
	if f.Then, err = hostservices.Data(then); err != nil {
		return f, err
	}
	if f.Now, err = hostservices.Data(s.Applied); err != nil {
		return f, err
	}
	f.Copy, f.LeftOut, f.Images, f.Files = list[i], hostservices.VolumePaths(sheet.LeftOut), imagesOf(then, s.Applied), then.Manifest.SHA256 != s.Applied.Manifest.SHA256
	f.StackID, f.Definition = s.ID, s.Definition()
	if f.Elsewhere, err = c.shelf.Elsewhere(stack, f.Now); err != nil {
		return f, err
	}
	f.Needs = budget.Restore(f.Copy.Files).High
	f.Disk, f.Memory, err = c.shelf.Room()
	return f, err
}

// imagesOf are the services whose image is not the same in both, by name.
func imagesOf(then, now services.Applied) (out []backup.Image) {
	ref := func(a services.Applied) map[string]string {
		m := map[string]string{}
		for _, u := range a.Units {
			if u.Kind == services.KindContainer {
				m[u.Service] = u.Image + "@" + u.Digest
			}
		}
		return m
	}
	a, b := ref(then), ref(now)
	both := maps.Clone(a)
	maps.Copy(both, b)
	for _, s := range slices.Sorted(maps.Keys(both)) {
		if a[s] != b[s] {
			out = append(out, backup.Image{Service: s, Copy: a[s], Now: b[s]})
		}
	}
	return out
}
