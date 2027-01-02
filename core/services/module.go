package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// State is where a stack's deployment got to, as the store keeps it. Whether
// its containers run is the host's to say, and is read when asked, never kept.
type State string

const (
	// Deploying is a stack whose row is written and that no apply has
	// finished for.
	Deploying State = "deploying"
	Deployed  State = "deployed"
	Removing  State = "removing"
)

// Service is a stack as the store keeps it.
type Service struct {
	Name   string
	ID     string // its own: no other stack ever has it, of the same name or another
	Tokens int    // the tokens that may deploy it and nothing else, and go with it
	State  State
	// Legacy marks a row an older AutoPanel made from a template. It has no
	// definition, and can only be removed.
	Legacy    bool
	Applied   Applied
	AppliedAt time.Time
	Stopped   []string // the services a person stopped
	Pending   *Pending // an apply that did not finish
	Deploying *Deploy  // a deploy under way, or one that was not put back
}

// Store is where stacks are kept.
type Store interface {
	All(ctx context.Context) ([]Service, error)
	Get(ctx context.Context, name string) (Service, error) // ErrNotFound
	// Accept records an accepted plan, all of it or none of it: the stack's
	// row when it is new (ErrDuplicate when there is one), where its
	// definition was imported from when src is given, and the plan.
	Accept(ctx context.Context, name string, isNew bool, src *Source, p Pending) error
	SetState(ctx context.Context, name string, state State) error
	SetPending(ctx context.Context, name string, p Pending) error
	// SetApplied records what an apply left, clears what was pending, and
	// makes the stack Deployed.
	SetApplied(ctx context.Context, name string, a Applied) error
	SetStopped(ctx context.Context, name string, services []string) error
	Remove(ctx context.Context, name string) error

	// The record of a deploy under way. Each write names the stack by its id,
	// and the deploy by its own; one that finds another, or none, changes
	// nothing and is ErrNotThisDeploy. AdmitDeploy is for a stack with none.
	AdmitDeploy(ctx context.Context, stackID string, d Deploy) error
	PlanDeploy(ctx context.Context, stackID string, d Deploy) error // Now and Moved
	FailDeploy(ctx context.Context, stackID string, d Deploy) error // Why
	// EndDeploy records what is applied and clears the deploy, in one write.
	EndDeploy(ctx context.Context, stackID, deployID string, a Applied) error
	// Deploying are the stacks that have one.
	Deploying(ctx context.Context) ([]Service, error)
	// Source is where a stack's definition was imported from; ok is false for
	// one written into the stacks' directory by hand. It outlives the stack, as
	// the definition does. Accept alone writes it.
	Source(ctx context.Context, name string) (src Source, ok bool, err error)
}

// Unit is what the host writes into a stack's home: its unit files.
type Unit struct {
	Name  string
	Files []File
}

// Running is a unit as systemd reports it.
type Running struct {
	Active      string `json:"active"` // "active", "activating", "failed", "inactive"; "absent" with no user or unit
	Sub         string `json:"sub"`
	MemoryBytes uint64 `json:"memory_bytes"`
	Restarts    int    `json:"restarts"`  // the times systemd restarted it on its own
	Since       int64  `json:"since"`     // when it last became active, Unix seconds; 0 when never
	CPUNanos    uint64 `json:"cpu_nanos"` // the processor time it has used
	Invocation  string `json:"-"`         // systemd's id of this start of it
	Queued      bool   `json:"-"`         // systemd has a start or a stop of it still to do
}

// Commit is what an apply moves into a stack's own folder.
type Commit struct {
	Managed   []string // the staged files that replace the folder's
	Stale     []string // managed files, and folders of them, the definition no longer has
	Data      []string // paths made when absent, and never written otherwise
	Generated []File   // the files the core writes itself; any other it wrote before goes
}

// Host is the machine the stacks run on. Every method names a stack by a
// name the module has validated; none takes a command.
type Host interface {
	// Podman is the host's Podman version, or ErrNoPodman.
	Podman(ctx context.Context) (major, minor int, err error)
	// Available are the folders that hold a stack's definition.
	Available(ctx context.Context) ([]string, error)
	// Stage reads a stack's compose.yaml and .env once, into a folder only
	// root reaches, and answers them: ErrNoDefinition without a compose.yaml.
	Stage(ctx context.Context, name string) (compose, env []byte, err error)
	// StageDraft starts a fresh staged copy holding compose alone: a
	// definition held in memory, not yet written to the stacks' directory.
	StageDraft(ctx context.Context, name string, compose []byte) error
	// StagePaths adds the files at paths to the staged copy and answers every
	// staged file. missing are the paths the definition does not have; links
	// are the ones that are, or hold, a symbolic link.
	StagePaths(ctx context.Context, name string, paths []string) (files []Input, missing, links []string, err error)
	// StageSource and StageSourcePaths are Stage and StagePaths for a
	// definition that is not in the stacks' directory: they read the folder
	// from, into name's staged copy. Nothing else is written.
	StageSource(ctx context.Context, name, from string) (compose, env []byte, err error)
	StageSourcePaths(ctx context.Context, name, from string, paths []string) (files []Input, missing, links []string, err error)
	// Adopt writes name's staged copy into the stacks' directory as its
	// definition: what a review read is what is written. Without replace, a
	// definition of that name there is ErrDuplicate; with it, the one it
	// replaces is kept aside. It writes a down before it changes anything, and
	// the adoption stays begun, wherever it stopped or failed, until Settle
	// goes forward from it (the new definition stays) or Restore goes back
	// (the definition is as it was). Both are safe to run again, and do
	// nothing with no adoption begun.
	Adopt(ctx context.Context, name string, replace bool, a Adoption) error
	Settle(ctx context.Context, name string) error
	Restore(ctx context.Context, name string) error
	// Adopting is the adoption of name begun and not ended; Unsettled are the
	// names that have one.
	Adopting(ctx context.Context, name string) (a Adoption, ok bool, err error)
	Unsettled(ctx context.Context) ([]string, error)
	// LeftAside are definitions an import of an older AutoPanel moved aside
	// and never removed, by path, each beside a stack that has its definition
	// in place (or one of several, where none could be chosen). Nothing
	// removes them: they are said, for a person to look at.
	LeftAside(ctx context.Context) ([]string, error)
	// Look says which of paths are in the stack's own folder already, and
	// which of those are, or pass through, a symbolic link.
	Look(ctx context.Context, name string, paths []string) (present map[string]bool, links []string, err error)
	// Changed reports whether the definition differs from m, by each file's
	// size and time: enough to say a review is due, never to skip one.
	Changed(ctx context.Context, name string, m Manifest, since time.Time) bool
	// EnsureUser makes the stack's user, with its sub-id range and a systemd
	// of its own. It is safe to run again.
	EnsureUser(ctx context.Context, name string) error
	Commit(ctx context.Context, name string, c Commit) error
	// Install writes the unit files and has the user's systemd read them.
	Install(ctx context.Context, u Unit) error
	// DeleteUnits removes unit files and has the user's systemd forget them.
	DeleteUnits(ctx context.Context, name string, paths []string) error
	// HasImage reports whether the stack's user holds the image ref.
	HasImage(ctx context.Context, name, ref string) (bool, error)
	// Pull pulls ref as the stack's user and answers the digest it resolved.
	Pull(ctx context.Context, name, ref string, c *Credential) (digest string, err error)
	Start(ctx context.Context, name string, units []string) error
	Stop(ctx context.Context, name string, units []string) error
	Restart(ctx context.Context, name string, units []string) error
	// Uninstall stops the units and deletes the user; with purge, its
	// directory too. Each step tolerates the one before having already
	// happened.
	Uninstall(ctx context.Context, name string, purge bool) error
	Running(ctx context.Context, name string, units []string) (map[string]Running, error)
	// Health is each container's health by its name: "healthy", "unhealthy",
	// "starting", or "" with no check.
	Health(ctx context.Context, name string) (map[string]string, error)
	Logs(ctx context.Context, name, container string, limit int) ([]string, error)
	// Seen is what each container of images' keys is, by its name: whether it
	// runs the image it is given there ("repository@digest"), and its health
	// check. One that is not there is left out.
	Seen(ctx context.Context, name string, images map[string]string) (map[string]Seen, error)
	// Installed are the unit files at paths, as they are; one that is not there
	// is left out.
	Installed(ctx context.Context, name string, paths []string) (map[string]string, error)
	// Keep holds images ("repository@digest") in the stack user's storage under
	// a name of AutoPanel's, so that they are found there when their tag has
	// moved and a prune leaves them; the images kept before and not among them
	// are let go.
	Keep(ctx context.Context, name string, images []string, creds Creds) error
	// Listening are the host's listening sockets that the stack's own user,
	// and the ids under it, do not hold.
	Listening(ctx context.Context, name string) ([]PortUse, error)

	// Browse lists a folder of the host; a link is listed, never followed.
	Browse(ctx context.Context, dir string) (Listing, error)
	// Preview reads a file inside a stack's folder, as text, bounded.
	Preview(ctx context.Context, file string) (text []byte, cut bool, err error)
	// ReadSource reads a source folder's compose.yaml and .env.
	ReadSource(ctx context.Context, from string) (compose, env []byte, err error)
	// SourceManifest hashes a source folder's definition files as an import
	// would copy them: compose.yaml, .env and paths.
	SourceManifest(ctx context.Context, from string, paths []string) (files []Input, missing, links []string, err error)
}

var (
	ErrNoDefinition = errors.New("services: no definition of that name")
	ErrNotFound     = errors.New("services: no such stack")
	ErrDuplicate    = errors.New("services: a stack of this name exists")
	ErrRefused      = errors.New("services: the stack was refused")
	ErrChanged      = errors.New("services: the definition changed since its review")
	ErrNoPodman     = errors.New("services: the host has no Podman")
	ErrOldPodman    = errors.New("services: the host's Podman is older than 4.9")
	ErrStoppedNeed  = errors.New("services: a service it depends on is stopped")
	ErrBrokenData   = errors.New("services: its data could not be put back whole")
	ErrBusy         = errors.New("services: the stack is being removed")
	ErrNoService    = errors.New("services: the stack has no such service")
	ErrLegacy       = errors.New("services: the stack was deployed from a template")
	ErrTooLarge     = errors.New("services: the definition is too large")
	ErrNotApplied   = errors.New("services: the stack has not been applied")
	ErrIncomplete   = errors.New("services: the apply did not finish")
	ErrReserved     = errors.New("services: the name is AutoPanel's own")
	ErrNotOwnPort   = errors.New("services: a port to open is not one the stack publishes on a public address")
	ErrHeld         = errors.New("services: the stack's owner is changing it")
	ErrSealed       = errors.New("services: a sealed value the definition names cannot be read")
)

// Guard is a module that owns a stack: mail owns the stack named mail, whose
// definition AutoPanel writes, and the loopback ports it publishes. The
// services module asks it about every review and import.
type Guard interface {
	// Owns reports whether name is a stack only its owner may write.
	Owns(name string) bool
	// Review adds the owner's findings about a stack's staged compose file.
	Review(ctx context.Context, name string, compose []byte) []Finding
	// Reserved are ports no stack but their owner may publish.
	Reserved() []Claim
	// Mask hides what an owned stack's log lines must not show (a credential
	// its service prints), before services.logs answers them.
	Mask(name string, lines []string) []string
	// Sealed are the keys name's definition may reference as
	// ${sealed:stack/<name>/<key>}: the ones its owner made for it. None for
	// a stack it does not own.
	Sealed(name string) []string
	// Held is an error while the owner changes name and nobody else may: what
	// starts, stops or changes it asks, under the stack's lock. An owner that
	// cannot tell holds it.
	Held(ctx context.Context, name string) error
}

// ownerKey marks the context of a call the stack's owner makes.
type ownerKey struct{}

func asOwner(ctx context.Context) context.Context { return context.WithValue(ctx, ownerKey{}, true) }

// held is asked under name's lock, before a person's call changes the stack:
// an owner writes down that it holds the stack before it stops it under the
// same lock, so a call is either before that stop or refused.
func (m *Module) held(ctx context.Context, name string) error {
	if m.guard == nil || !m.guard.Owns(name) || ctx.Value(ownerKey{}) != nil {
		return nil
	}
	return m.guard.Held(ctx, name)
}

// mayChange is held, and what the backups say of the stack's data: one that is
// half a copy's is not to be started by anybody, its owner included.
func (m *Module) mayChange(ctx context.Context, name string) error {
	if err := m.held(ctx, name); err != nil {
		return err
	}
	if m.broken == nil {
		return nil
	}
	svc, err := m.store.Get(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil // whoever asks says so
	}
	if err != nil {
		return err
	}
	if broken, err := m.broken(ctx, svc.ID); err != nil {
		return err
	} else if broken {
		return ErrBrokenData
	}
	return nil
}

// SetBroken gives the module its judge of a stack's data, by the stack's id.
// Set once, before the verbs are served.
func (m *Module) SetBroken(broken func(ctx context.Context, id string) (bool, error)) {
	m.broken = broken
}

// detailed is a declared error that names what it is about.
type detailed struct {
	err    error
	detail string
}

func (e *detailed) Error() string        { return e.err.Error() + ": " + e.detail }
func (e *detailed) Unwrap() error        { return e.err }
func (e *detailed) PublicDetail() string { return e.detail }

func with(err error, detail string) error { return &detailed{err: err, detail: short(detail)} }

// Module is the services.* verbs.
type Module struct {
	store Store
	host  Host
	// broken reports whether the data of the stack of that id is a restore's that
	// is stuck; nil for never.
	broken func(ctx context.Context, id string) (bool, error)
	// mu guards locks and busy; ports orders the checks that claim ports, so
	// two stacks cannot both be given one. A caller that holds several takes
	// them in this order: a stack's lock, then ports.
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	busy  map[string]bool
	ports sync.Mutex
	guard Guard // nil: no stack is anyone's
	// firewall opens and closes the ports a stack chose to open; nil when
	// this core drives no firewall.
	firewall Firewall
	sealed   func(ctx context.Context, name string) ([]byte, error) // nil: no definition may reference one
	now      func() time.Time                                       // the clock; a test sets it

	// The deploys (deploy.go): the core's life, the ones that run, their
	// clocks, and where they are said.
	life    context.Context
	running sync.WaitGroup
	pace    pace
	audit   Auditor
	limits  Limits

	registries Registries // the credentials of private registries; nil: none
	log        *slog.Logger
}

// Firewall is the core's firewall as an owner of rules uses it.
//
// Decision: docs/decisions/firewall.md#owners
type Firewall interface {
	Review(ctx context.Context, owner string, wants []corefw.Want) ([]corefw.PortState, error)
	Open(ctx context.Context, owner string, wants []corefw.Want) error
	Close(ctx context.Context, owner string, wants []corefw.Want) error
}

// SetFirewall gives the module the firewall. It is set once, before the
// verbs are served.
func (m *Module) SetFirewall(f Firewall) { m.firewall = f }

// SetSealed gives the apply the vault's sealed values, by name, for the
// definitions that reference them. Set once, before the verbs are served.
func (m *Module) SetSealed(read func(ctx context.Context, name string) ([]byte, error)) {
	m.sealed = read
}

// SetGuard names the module that owns stacks of its own. It is set once,
// before the verbs are served.
func (m *Module) SetGuard(g Guard) { m.guard = g }

// NewModule returns the verbs.
func NewModule(store Store, host Host) *Module {
	return &Module{store: store, host: host, locks: map[string]*sync.Mutex{}, busy: map[string]bool{}, now: time.Now, life: context.Background(), pace: defaultPace, log: slog.Default()}
}

func (m *Module) Name() string { return "services" }

func (m *Module) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: ErrBadPath, Code: -32179, Name: "services.bad_path", Message: "the browser cannot read that path"},
		{Err: ErrNotInStack, Code: -32276, Name: "services.not_in_stack", Message: "only a file in a stack's folder (one that holds a compose.yaml) can be previewed"},
		{Err: ErrNotText, Code: -32277, Name: "services.not_text", Message: "the file is not text"},
		{Err: ErrNoSource, Code: -32278, Name: "services.no_source", Message: "the stack was not imported from a folder"},
		{Err: ErrNoOrigin, Code: -32227, Name: "services.no_origin", Message: "say where the definition is read from: from (a folder) or source (the stack's recorded one); services.check reviews a stack's own definition"},
		{Err: ErrIncomplete, Code: -32279, Name: "services.incomplete", Message: "the apply did not finish; fix the cause and apply again to finish it"},
		{Err: ErrTooLarge, Code: -32184, Name: "services.too_large", Message: "the stack's definition is too large: 1,000 files and 64 MB at most"},
		{Err: ErrNotApplied, Code: -32185, Name: "services.not_applied", Message: "the stack has not been applied yet"},
		{Err: ErrLegacy, Code: -32186, Name: "services.legacy", Message: "the stack was deployed from a template by an older AutoPanel; remove it, and add it again as a stack"},
		{Err: ErrNoService, Code: -32187, Name: "services.no_service", Message: "the stack has no such service"},
		{Err: ErrReserved, Code: -32188, Name: "services.reserved", Message: "that name is AutoPanel's own: the mail stack is written and changed from its menu (Mail), and site is the site builder's user; neither is imported or removed as a stack"},
		{Err: ErrHeld, Code: -32298, Name: "services.held", Message: "AutoPanel is moving this stack to a newer version, and nothing else may start, stop or change it until that has ended: Mail → Server says how far it is"},
		{Err: ErrNotOwnPort, Code: -32143, Name: "services.not_own_port", Message: "a port to open is not one the stack publishes on a public address"},
		{Err: ErrNoDefinition, Code: -32280, Name: "services.no_definition", Message: "no folder of that name with a compose.yaml in it"},
		{Err: ErrNotFound, Code: -32191, Name: "services.not_found", Message: "no such stack"},
		{Err: ErrDuplicate, Code: -32192, Name: "services.duplicate", Message: "a stack of this name exists"},
		{Err: ErrBadName, Code: -32193, Name: "services.bad_name", Message: "a stack's name is a lower-case letter, then letters, digits and hyphens, 29 characters at most"},
		{Err: ErrRefused, Code: -32194, Name: "services.refused", Message: "the stack was refused"},
		{Err: ErrChanged, Code: -32195, Name: "services.changed", Message: "the definition changed since its review; review it again"},
		{Err: ErrNoPodman, Code: -32196, Name: "services.no_podman", Message: "the host has no Podman; install it (4.9 or newer) to run a stack"},
		{Err: ErrOldPodman, Code: -32197, Name: "services.old_podman", Message: "the host's Podman is older than 4.9, which running a stack needs"},
		{Err: ErrBrokenData, Code: -32450, Name: "services.broken_data", Message: "a restore of this stack could be neither finished nor taken back, so it stays stopped: put it back again, or say that its data is right with backup.restore.leave"},
		{Err: ErrStoppedNeed, Code: -32198, Name: "services.stopped_dependency", Message: "a service it depends on is stopped; start that one first"},
		{Err: ErrBusy, Code: -32199, Name: "services.busy", Message: "the stack is being removed"},
		{Err: ErrDeploying, Code: -32282, Name: "services.deploying", Message: "a deploy of the stack is under way, or was not put back: services.deploy.get says which, and services.deploy.resolve ends the second"},
		{Err: ErrNoDeploy, Code: -32283, Name: "services.no_deploy", Message: "the stack has no such deploy"},
		{Err: ErrBadWait, Code: -32284, Name: "services.bad_wait", Message: "a deploy waits for a service between 30 and 600 seconds"},
		{Err: ErrBadCredential, Code: -32286, Name: "services.bad_credential", Message: "a registry is a host, with its port when it has one, such as ghcr.io; its credential is a user's name with no colon, and a secret"},
		{Err: ErrNoCredential, Code: -32287, Name: "services.no_credential", Message: "the stack has no credential for that registry"},
		{Err: ErrVaultLocked, Code: -32288, Name: "services.vault_locked", Message: "the vault is locked: log in with the master passphrase first"},
		{Err: ErrSealed, Code: -32220, Name: "services.sealed", Message: "a sealed value the definition names cannot be read: the vault is locked, or it holds no such value"},
	}
}

// View states beyond the stored ones.
const (
	Prepared   = "prepared"   // its user, files and images are in place; nothing runs
	Incomplete = "incomplete" // an apply did not finish
	LegacyRow  = "legacy"     // deployed from a template by an older AutoPanel
)

// View is a stack as a client sees it.
type View struct {
	Name       string      `json:"name"`
	State      string      `json:"state"`
	Step       string      `json:"step"` // for Incomplete: the step the apply stopped at
	User       string      `json:"user"`
	SHA256     string      `json:"sha256"`           // of the manifest last applied
	Changed    bool        `json:"changed"`          // the definition differs from the one applied
	Source     *SourceView `json:"source,omitempty"` // where it was imported from, and whether that changed since
	Containers []Container `json:"containers"`
	Deploy     *DeployView `json:"deploy,omitempty"`        // the deploy under way, or the last
	Registries []string    `json:"registries,omitempty"`    // the private registries it has a credential for
	Tokens     int         `json:"deploy_tokens,omitempty"` // the tokens that may deploy it alone, and go when it is removed
}

// Container is one of a stack's containers, as the host reports it now.
type Container struct {
	Service string    `json:"service"`
	Image   string    `json:"image"`
	Digest  string    `json:"digest"`
	Ports   []PortUse `json:"ports"`
	Stopped bool      `json:"stopped"` // a person stopped it: it stays so across a boot
	Health  string    `json:"health"`
	Running
}

// Ref names a stack, and one service of it or all.
type Ref struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
}

// Accept is the param of the verbs that apply a definition.
type Accept struct {
	Name   string `json:"name"`
	Accept string `json:"accept"` // the review's sha256
	// Open are the ports to open in the host's firewall, of those the review
	// lists: the administrator's choice at the moment, so not part of the
	// definition. Each must be one the stack publishes on a public address.
	Open []corefw.Want `json:"open,omitempty"`
	Origin
}

// Origin is where a definition is read from when it is not the one in the
// stacks' directory: a folder of the host for a stack that is not registered
// (an import), or a registered stack's recorded source (the same folder,
// asked for again). The call that reviews and the call that accepts each say
// it; nothing is kept between them, so a review that is left leaves nothing.
type Origin struct {
	From   string `json:"from,omitempty"`
	Source bool   `json:"source,omitempty"`
}

// Named is services.check's param: a stack, by its name. Nothing in it says
// where a definition is read from: that verb reviews a stack's own.
type Named struct {
	Name string `json:"name"`
}

// CheckAsk is services.source.check's param: a stack, and the folder outside
// the stacks' directory its definition is to be read from.
type CheckAsk struct {
	Name string `json:"name"`
	Origin
}

// Remove is services.remove's param.
type Remove struct {
	Name  string `json:"name"`
	Purge bool   `json:"purge,omitempty"`
}

// LogsAsk is services.logs's param.
type LogsAsk struct {
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// Logs is services.logs's answer.
type Logs struct {
	Lines []string `json:"lines"`
}

// Folder is a definition folder that no stack is registered for.
type Folder struct {
	Name string `json:"name"`
}

const (
	viewShape   = "{name, state, step, user, sha256, changed, source?: {path, imported_at, state}, containers: [{service, image, digest, ports: [{proto, from, to}], stopped, health, active, sub, memory_bytes, restarts, since, cpu_nanos}], deploy?: " + deployShape + ", deploy_tokens?, registries?: [string]}"
	deployShape = "{name, id, outcome, services?: [{service, image, was, now}], why?}"
	deploy      = "services.deploy"
	// reviewShape is a review, as services.check and services.source.check answer it.
	reviewShape = "{sha256, files: [{path, mode, size, sha256}], containers: [{service, image, user, network, ports, mounts, memory, read_only, restart, depends_on, cap_add, cap_drop}], findings: [{id, severity, service, detail}], removes}"
)

func (m *Module) Verbs() []module.Verb {
	change := func(verb, param, doc string) module.Contract {
		return module.Contract{Verb: verb, Since: 4, Param: param, Result: viewShape, Mutates: true, Privileged: true, Right: deploy, Doc: doc}
	}
	return []module.Verb{
		module.Handle(module.Contract{Verb: "services.available", Discloses: module.Plain, Since: 4, Result: "[{name}]",
			Doc: "The folders under the stacks' directory that hold a compose.yaml and that no stack is registered for."}, m.available),
		module.Handle(module.Contract{Verb: "services.check", Discloses: module.Plain, Since: 4, Param: "{name}",
			Result: reviewShape,
			Doc:    "Reviews a stack's own definition, in the stacks' directory, and changes nothing: every file that defines it, by hash; each container it would run; and what the policy refuses or warns of. Its sha256 is what an apply must be given."}, m.checkOwn),
		module.Handle(module.Contract{Verb: "services.source.check", Since: 12, Right: deploy, Param: "{name, from?, source?}",
			Result: reviewShape,
			Doc:    "Reviews a definition where it is, outside the stacks' directory, and changes nothing: with from, that folder's, for a stack not registered yet (an import); with source, a registered stack's recorded source as it is now (an update). It reads a folder of the host, as an import does, so it is not for the read-only roles."}, m.checkSource),
		module.Handle(change("services.prepare", "{name, accept, from?}",
			"Registers a stack, makes its user, copies its definition and pulls its images. It writes no unit and starts nothing, so its data can be put in place first. With from, as services.add."), m.prepare),
		module.Handle(change("services.add", "{name, accept, from?}",
			"Registers a stack and applies it; on a prepared stack, starts it. Refused unless accept is the sha256 its review answered. Needs Podman 4.9 or newer. With from, the stack is imported: that folder is read again, held to accept, and only then written into the stacks' directory, root's alone, with where it came from."), m.add),
		module.Handle(change("services.apply", "{name, accept, source?}",
			"Applies a registered stack's definition as it is now: stops and removes what it no longer has, replaces its configuration, restarts what changed. Also finishes an apply that did not end. A stack's data is never written. With source, the stack's recorded source is read again, held to accept, and written over its definition first."), m.applyVerb),
		module.Handle(module.Contract{Verb: "services.deploy", Area: "services.deploy", Public: true, Discloses: module.Plain, Since: 17, Param: "{name, service?, wait?}", Result: deployShape, Mutates: true, Privileged: true, Right: deploy,
			Doc: "Deploys a stack, or one service of it: its images are pulled again, and what moved is restarted onto the new image, watched, and put back when it is not up within wait seconds (120 unless said; 30 to 600). It answers at once with the deploy's id: services.deploy.get says how it ended."}, m.deploy),
		module.Handle(module.Contract{Verb: "services.deploy.get", Area: "services.deploy", Public: true, Since: 17, Discloses: module.Plain, Param: "{name, id?}", Result: deployShape,
			Doc: "A stack's deploy by its id, or its last. Its outcome is running; then stayed (the new images run), unchanged (nothing was changed), taken back (the images before run again, and why), kept, or not put back: that one waits for services.deploy.resolve, or the core's next start."}, m.deployGet),
		module.Handle(module.Contract{Verb: "services.deploy.resolve", Since: 17, Param: "{name, keep?}", Result: deployShape, Mutates: true, Privileged: true, Right: deploy,
			Doc: "Ends a deploy that was not put back: tries the way back again, or with keep records the units that are installed as the stack's."}, m.resolve),
		module.Handle(module.Contract{Verb: "services.pull", Since: 4, Param: "{name, service?}", Result: deployShape, Mutates: true, Privileged: true, Right: deploy,
			Doc: "services.deploy by its older name. Before protocol 17 it answered the stack, once its containers had been told to restart."}, m.pull),
		module.Handle(module.Contract{Verb: "services.registry.set", Since: 17, Param: "{name, registry, user, secret}", Mutates: true, Privileged: true, Right: deploy,
			Doc: "Keeps, sealed, the user and the secret a stack's images are pulled from a private registry with, in place of the one it had. From the command line give the param on stdin (autopanel --call services.registry.set - < param.json), so that the secret is on no command line. It goes when the stack is removed."}, m.registrySet),
		module.Handle(module.Contract{Verb: "services.registry.list", Since: 17, Param: "{name}", Result: "[{registry, user?}]",
			Doc: "The registries a stack has a credential for, and as which user; never a secret. The user is left out while the vault is locked."}, m.registryList),
		module.Handle(module.Contract{Verb: "services.registry.remove", Since: 17, Param: "{name, registry}", Mutates: true, Privileged: true, Right: deploy,
			Doc: "Forgets a stack's credential for a registry."}, m.registryRemove),
		module.Handle(module.Contract{Verb: "services.browse", Since: 5, Param: "{path}", Result: "{path, stack, entries: [{name, kind, size, stack}], truncated}",
			Doc: "A folder of the host, for the file browser: its entries, folders first, each folder saying whether it holds a compose.yaml. A link is listed, never followed."}, m.browse),
		module.Handle(module.Contract{Verb: "services.preview", Since: 5, Param: "{path}", Result: "{path, text, masked, cut}",
			Doc: "A file inside a stack's folder, as text, for the browser's preview: 64 KB at most, every value of a .env and each secret's value masked."}, m.preview),
		module.Handle(module.Contract{Verb: "services.import", Since: 5, Param: "{from, name?}", Result: "{name, from, sha256, files: [{path, mode, size, sha256}]}",
			Mutates: true, Privileged: true, Right: deploy,
			Doc: "Reads a folder's stack definition (compose.yaml, .env, its env_files and read-only mounts; not its data) and answers what an import of it would copy. It writes nothing and keeps nothing: services.check with from reviews it, and services.add with from copies it into the stacks' directory, records where it came from, and starts it."}, m.importVerb),
		module.Handle(module.Contract{Verb: "services.reimport", Since: 5, Param: "{name}", Result: "{name, from, sha256, files: [{path, mode, size, sha256}]}",
			Mutates: true, Privileged: true, Right: deploy,
			Doc: "Reads a stack's source again and answers what it holds now. It writes nothing: services.check with source reviews it, and services.apply with source writes it over the stack's definition and applies it."}, m.reimport),
		module.Handle(module.Contract{Verb: "services.list", Session: true, Public: true, Discloses: module.Plain, Since: 3, Result: "[" + viewShape + "]",
			Doc: "Every stack: what was applied, and what the host says of each container now."}, m.list),
		module.Handle(change("services.start", "{name, service?}",
			"Starts a stack's containers, or one of them. Refused for a service whose requirement is stopped."), m.start),
		module.Handle(change("services.stop", "{name, service?}",
			"Stops a stack's containers, or one of them with the services that depend on it. They stay stopped across a boot, until they are started."), m.stop),
		module.Handle(change("services.restart", "{name, service?}", "Restarts a stack's containers that are not stopped, or one of them."), m.restart),
		module.Handle(module.Contract{Verb: "services.remove", Since: 3, Param: "{name, purge?}",
			Mutates: true, Privileged: true, Right: deploy,
			Doc: "Stops a stack and deletes its units and its user. Its directory, with its data, is kept as root's unless purge says to delete it. Its definition folder is never deleted."}, m.remove),
		module.Handle(module.Contract{Verb: "services.logs", Since: 3, Param: "{name, service?, limit?}", Result: "{lines}",
			Doc: "The newest journal lines of a stack, or of one of its containers, oldest first: 100 unless limit says, 500 at most."}, m.logs),
	}
}

// lock takes the stack's own lock: one change to a stack at a time.
func (m *Module) lock(name string) func() {
	if !ValidName(name) {
		return func() {} // the verb refuses the name; no lock is kept for it
	}
	m.mu.Lock()
	l, ok := m.locks[name]
	if !ok {
		l = &sync.Mutex{}
		m.locks[name] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// working marks a stack whose apply is running, for the list.
func (m *Module) working(name string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if on {
		m.busy[name] = true
	} else {
		delete(m.busy, name)
	}
}

func (m *Module) available(ctx context.Context, _ struct{}) ([]Folder, error) {
	names, err := m.host.Available(ctx)
	if err != nil {
		return nil, err
	}
	all, err := m.store.All(ctx)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, s := range all {
		have[s.Name] = true
	}
	out := []Folder{}
	sort.Strings(names)
	for _, n := range names {
		if ValidName(n) && !have[n] {
			out = append(out, Folder{Name: n})
		}
	}
	return out, nil
}

// view is s with what the host says of it. A host that cannot say leaves a
// container "unknown": the row is still worth showing.
func (m *Module) view(ctx context.Context, s Service) View {
	v := View{Name: s.Name, State: string(s.State), User: UserOf(s.Name), SHA256: s.Applied.Manifest.SHA256, Containers: []Container{}, Deploy: s.deployed(), Tokens: s.Tokens}
	if m.registries != nil {
		if of, err := m.registries.Of(ctx); err == nil {
			v.Registries = of[s.Name]
		}
	}
	m.mu.Lock()
	busy := m.busy[s.Name]
	m.mu.Unlock()
	switch {
	case s.Legacy:
		v.State = LegacyRow
	case s.State == Removing || busy:
	case s.Pending != nil && s.Pending.Prepared && len(s.Applied.Units) == 0:
		v.State = Prepared
	case s.Pending != nil:
		v.State, v.Step = Incomplete, s.Pending.Step
	}
	if src, ok, err := m.store.Source(ctx, s.Name); err == nil && ok {
		v.Source = m.sourceView(ctx, src)
	}
	var units []string
	for _, u := range s.Applied.Units {
		if u.Kind == KindContainer {
			units = append(units, u.systemdName())
		}
	}
	if len(units) == 0 {
		return v
	}
	v.Changed = m.host.Changed(ctx, s.Name, s.Applied.Manifest, s.AppliedAt)
	running, err := m.host.Running(ctx, s.Name, units)
	health, _ := m.host.Health(ctx, s.Name)
	stopped := map[string]bool{}
	for _, name := range s.Stopped {
		stopped[name] = true
	}
	for _, u := range s.Applied.Units {
		if u.Kind != KindContainer {
			continue
		}
		c := Container{Service: u.Service, Image: u.Image, Digest: u.Digest, Ports: u.Ports, Stopped: stopped[u.Service],
			Health: health[s.Name+"-"+u.Service], Running: Running{Active: "unknown"}}
		if c.Ports == nil {
			c.Ports = []PortUse{}
		}
		if r, ok := running[u.systemdName()]; ok && err == nil {
			c.Running = r
		}
		v.Containers = append(v.Containers, c)
	}
	return v
}

func (m *Module) list(ctx context.Context, _ struct{}) ([]View, error) {
	all, err := m.store.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(all))
	for _, s := range all {
		out = append(out, m.view(ctx, s))
	}
	return out, nil
}

// Users are the host users of the stacks, each with its stack's name: what
// Open ports names a stack's sockets by.
func (m *Module) Users(ctx context.Context) (map[string]string, error) {
	all, err := m.store.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(all))
	for _, s := range all {
		out[UserOf(s.Name)] = s.Name
	}
	return out, nil
}

// podman refuses a host that cannot run a stack.
func (m *Module) podman(ctx context.Context) error {
	major, minor, err := m.host.Podman(ctx)
	if err != nil {
		return err
	}
	if major < 4 || (major == 4 && minor < 9) {
		return ErrOldPodman
	}
	return nil
}

// known is the stack name, for a verb that works on what was applied. A stack
// being removed is refused: only remove may touch it.
func (m *Module) known(ctx context.Context, name string) (Service, error) {
	if !ValidName(name) {
		return Service{}, ErrBadName
	}
	svc, err := m.store.Get(ctx, name)
	switch {
	case err != nil:
		return Service{}, err
	case svc.State == Removing:
		return Service{}, ErrBusy
	case svc.Legacy:
		return Service{}, ErrLegacy
	}
	return svc, nil
}

// applied is known for a stack that an apply has finished for, with the
// service the caller named checked against it.
func (m *Module) applied(ctx context.Context, r Ref) (Service, error) {
	svc, err := m.known(ctx, r.Name)
	if err != nil {
		return Service{}, err
	}
	return m.ready(svc, r)
}

// ready holds svc to what a change of its containers needs.
func (m *Module) ready(svc Service, r Ref) (Service, error) {
	if len(svc.Applied.Units) == 0 {
		return Service{}, ErrNotApplied
	}
	if r.Service != "" {
		if _, ok := svc.Applied.unit(r.Service); !ok {
			return Service{}, ErrNoService
		}
	}
	return svc, m.free(svc)
}

// unitFiles are the files of units as the host is to write them: a stopped
// service's without its [Install] section.
func unitFiles(units []UnitFile, stopped []string) []File {
	off := map[string]bool{}
	for _, s := range stopped {
		off[s] = true
	}
	out := make([]File, 0, len(units))
	for _, u := range units {
		body := u.Body
		if u.Kind == KindContainer && off[u.Service] {
			body = withoutInstall(body)
		}
		out = append(out, File{Path: u.Path, Mode: 0o600, Body: []byte(body)})
	}
	return out
}

// systemdNames are the services of the container units of services; of every
// container unit when services is nil.
func systemdNames(units []UnitFile, services []string) []string {
	want := map[string]bool{}
	for _, s := range services {
		want[s] = true
	}
	var out []string
	for _, u := range units {
		if u.Kind == KindContainer && (services == nil || want[u.Service]) {
			out = append(out, u.systemdName())
		}
	}
	return out
}

func (m *Module) start(ctx context.Context, r Ref) (View, error) {
	defer m.lock(r.Name)()
	if err := m.mayChange(ctx, r.Name); err != nil {
		return View{}, err
	}
	svc, err := m.applied(ctx, r)
	if err != nil {
		return View{}, err
	}
	stopped := map[string]bool{}
	for _, s := range svc.Stopped {
		stopped[s] = true
	}
	var starting []string
	if r.Service == "" {
		stopped = map[string]bool{}
	} else {
		u, _ := svc.Applied.unit(r.Service)
		for _, need := range u.Needs {
			if stopped[need] {
				// Starting it would start what a person stopped.
				return View{}, with(ErrStoppedNeed, need)
			}
		}
		delete(stopped, r.Service)
		starting = []string{r.Service}
	}
	svc.Stopped = keys(stopped)
	if err := m.remember(ctx, svc); err != nil {
		return View{}, err
	}
	if err := m.host.Start(ctx, svc.Name, systemdNames(svc.Applied.Units, starting)); err != nil {
		return View{}, fmt.Errorf("services: starting %s: %w", svc.Name, err)
	}
	return m.view(ctx, svc), nil
}

func (m *Module) stop(ctx context.Context, r Ref) (View, error) {
	defer m.lock(r.Name)()
	if err := m.held(ctx, r.Name); err != nil {
		return View{}, err
	}
	svc, err := m.applied(ctx, r)
	if err != nil {
		return View{}, err
	}
	stopped := map[string]bool{}
	for _, s := range svc.Stopped {
		stopped[s] = true
	}
	var stopping []string
	if r.Service == "" {
		for _, u := range svc.Applied.Units {
			if u.Kind == KindContainer {
				stopping = append(stopping, u.Service)
			}
		}
	} else {
		// With it, every service that needs it: one of those starting again
		// would start it too.
		stopping = append([]string{r.Service}, dependants(svc.Applied.Units, r.Service)...)
	}
	for _, s := range stopping {
		stopped[s] = true
	}
	svc.Stopped = keys(stopped)
	if err := m.remember(ctx, svc); err != nil {
		return View{}, err
	}
	if err := m.host.Stop(ctx, svc.Name, systemdNames(svc.Applied.Units, stopping)); err != nil {
		return View{}, fmt.Errorf("services: stopping %s: %w", svc.Name, err)
	}
	return m.view(ctx, svc), nil
}

// remember records which services are stopped, and writes each unit with or
// without its [Install] section to match: the store first, so that a failure
// leaves a record an apply acts on. Of a stack whose data is broken none has one:
// a boot would start the others.
func (m *Module) remember(ctx context.Context, svc Service) error {
	if err := m.store.SetStopped(ctx, svc.Name, svc.Stopped); err != nil {
		return err
	}
	off := svc.Stopped
	if m.broken != nil {
		if broken, err := m.broken(ctx, svc.ID); err != nil {
			return err
		} else if broken {
			off = containers(svc.Applied.Units)
		}
	}
	if err := m.host.Install(ctx, Unit{Name: svc.Name, Files: unitFiles(svc.Applied.Units, off)}); err != nil {
		return fmt.Errorf("services: writing the units of %s: %w", svc.Name, err)
	}
	return nil
}

func (m *Module) restart(ctx context.Context, r Ref) (View, error) {
	defer m.lock(r.Name)()
	if err := m.mayChange(ctx, r.Name); err != nil {
		return View{}, err
	}
	svc, err := m.applied(ctx, r)
	if err != nil {
		return View{}, err
	}
	stopped := map[string]bool{}
	for _, s := range svc.Stopped {
		stopped[s] = true
	}
	var which []string
	for _, u := range svc.Applied.Units {
		if u.Kind == KindContainer && !stopped[u.Service] && (r.Service == "" || r.Service == u.Service) {
			which = append(which, u.Service)
		}
	}
	if len(which) == 0 {
		// A restart never starts what a person stopped.
		return m.view(ctx, svc), nil
	}
	if err := m.host.Restart(ctx, svc.Name, systemdNames(svc.Applied.Units, which)); err != nil {
		return View{}, fmt.Errorf("services: restarting %s: %w", svc.Name, err)
	}
	return m.view(ctx, svc), nil
}

func (m *Module) remove(ctx context.Context, p Remove) (struct{}, error) {
	if m.owned(p.Name) {
		return struct{}{}, ErrReserved // its owner removes it, with what it keeps beside the stack
	}
	return struct{}{}, m.removeStack(ctx, p)
}

// RemoveOwned removes a stack another module owns, for that module: mail's
// removal, which takes down what it keeps beside the stack first.
func (m *Module) RemoveOwned(ctx context.Context, name string, purge bool) error {
	return m.removeStack(ctx, Remove{Name: name, Purge: purge})
}

// removeStack closes the ports the stack opened, through the lockout guard,
// before anything else: a refusal there leaves the stack as it was.
func (m *Module) removeStack(ctx context.Context, p Remove) error {
	if !ValidName(p.Name) {
		return ErrBadName
	}
	defer m.lock(p.Name)()
	svc, err := m.store.Get(ctx, p.Name)
	if err != nil {
		return err
	}
	if d := svc.Deploying; d != nil && d.Why == "" {
		return m.free(svc) // it writes units until it has ended
	}
	if m.firewall != nil {
		if err := m.firewall.Close(ctx, corefw.StackOwner(svc.Name), nil); err != nil {
			return err
		}
	}
	if err := m.store.SetState(ctx, svc.Name, Removing); err != nil {
		return err
	}
	if err := m.host.Uninstall(ctx, svc.Name, p.Purge); err != nil {
		return fmt.Errorf("services: removing %s: %w", svc.Name, err)
	}
	if err := m.dropCredentials(ctx, svc.Name); err != nil {
		return err
	}
	return m.store.Remove(ctx, svc.Name)
}

func (m *Module) logs(ctx context.Context, p LogsAsk) (Logs, error) {
	svc, err := m.known(ctx, p.Name)
	if err != nil {
		return Logs{}, err
	}
	container := ""
	if p.Service != "" {
		if _, ok := svc.Applied.unit(p.Service); !ok {
			return Logs{}, ErrNoService
		}
		container = svc.Name + "-" + p.Service
	}
	limit := p.Limit
	switch {
	case limit <= 0:
		limit = 100
	case limit > 500:
		limit = 500
	}
	lines, err := m.host.Logs(ctx, svc.Name, container, limit)
	if err != nil {
		return Logs{}, err
	}
	if m.guard != nil {
		lines = m.guard.Mask(svc.Name, lines)
	}
	if lines == nil {
		lines = []string{}
	}
	return Logs{Lines: lines}, nil
}

// Owned is what the module that owns a stack (mail) may ask of it. It goes
// past the verbs' review: the owner wrote the definition itself.

// Up is a stack's state, and when every container of it became active (0
// while one is not). ErrNotFound for a stack never added.
func (m *Module) Up(ctx context.Context, name string) (state string, since int64, err error) {
	svc, err := m.known(ctx, name)
	if err != nil {
		return "", 0, err
	}
	v := m.view(ctx, svc)
	if len(v.Containers) == 0 {
		return v.State, 0, nil
	}
	for _, c := range v.Containers {
		if c.Active != "active" {
			return v.State, 0, nil
		}
		if c.Since > since {
			since = c.Since
		}
	}
	return v.State, since, nil
}

// Restart restarts every running service of a stack, for its owner.
func (m *Module) Restart(ctx context.Context, name string) error {
	_, err := m.restart(asOwner(ctx), Ref{Name: name})
	return err
}

// EnsureUser makes a stack's user before its first apply, for an owner that
// must know its id first (mail orders its loopback rule before that user's
// systemd).
func (m *Module) EnsureUser(ctx context.Context, name string) error {
	if !ValidName(name) {
		return ErrBadName
	}
	return m.host.EnsureUser(ctx, name)
}
