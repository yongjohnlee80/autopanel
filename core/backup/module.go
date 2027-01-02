package backup

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

var (
	// ErrNoPlace is a host whose administrator named no repository.
	ErrNoPlace = errors.New("backup: no place for backups is set")
	// ErrLocked is a vault that is locked: the repository's key is in it.
	ErrLocked = errors.New("backup: the vault is locked")
	// ErrBusy is a run while another goes on.
	ErrBusy = errors.New("backup: a run is going on")
	// ErrNotTheKey is a last group that is not the recovery key's.
	ErrNotTheKey = errors.New("backup: that is not the recovery key's last group")
)

// Recovery is what AutoPanel keeps of the recovery key.
type Recovery struct {
	Last      string `json:"last"` // LastGroup of it
	Made      int64  `json:"made"`
	Confirmed int64  `json:"confirmed"` // when somebody showed that they have it; 0 for never
}

// Settings are what an administrator chose, and what is kept beside it.
type Settings interface {
	// Place is where the copies go, for people: "" for nowhere.
	Place(ctx context.Context) (string, error)
	// Able is nil when a run could begin: ErrNoPlace, or ErrLocked.
	Able(ctx context.Context) error
	Recovery(ctx context.Context) (Recovery, error)
	SetRecovery(ctx context.Context, r Recovery) error
}

// Keys changes who can open the repository.
type Keys interface {
	// NewRecovery has the recovery key open it, and none before it.
	NewRecovery(ctx context.Context, secret []byte) error
}

// Module answers for the backups, and makes the runs.
type Module struct {
	set  Settings
	open func(ctx context.Context) (*Runner, Keys, error)
	log  *slog.Logger

	one   sync.Mutex     // held while a run, or a change of the keys, goes on
	going sync.WaitGroup // the runs

	mu   sync.Mutex
	now  *Run // the run that goes on
	life context.Context
}

// NewModule is the backups of a host. open makes what runs them, by the
// settings as they are then; it works without a place, for Settle. All are nil
// for the list of contracts.
func NewModule(set Settings, open func(context.Context) (*Runner, Keys, error), log *slog.Logger) *Module {
	return &Module{set: set, open: open, log: log}
}

// Serve settles what the last core left, and makes the runs until ctx ends.
func (m *Module) Serve(ctx context.Context) error {
	m.one.Lock()
	r, _, err := m.open(ctx)
	if err == nil {
		err = r.Settle(ctx)
	}
	m.one.Unlock()
	if err != nil && ctx.Err() == nil {
		m.log.Error("backup: what the last core left is not settled; the next run tries again", "err", err)
	}
	m.mu.Lock()
	m.life = ctx
	m.mu.Unlock()
	<-ctx.Done()
	m.going.Wait() // it starts what it stopped
	return nil
}

// begin begins a run, which goes on when ctx ends, and answers its id.
func (m *Module) begin(ctx context.Context, only string) (string, error) {
	m.mu.Lock()
	life := m.life
	m.mu.Unlock()
	if life == nil || life.Err() != nil || !m.one.TryLock() {
		return "", ErrBusy
	}
	r, _, err := m.ready(ctx)
	if err != nil {
		m.one.Unlock()
		return "", err
	}
	if only != "" { // said now, and not by a run that fails
		names, err := r.Stacks.Names(ctx)
		if err == nil && !slices.Contains(names, only) {
			err = ErrNoStack
		}
		if err != nil {
			m.one.Unlock()
			return "", err
		}
	}
	id := r.NewID()
	r.NewID = func() string { return id }
	m.tell(&Run{ID: id, Stack: only, Began: r.Now().Unix()})
	m.going.Go(func() {
		defer m.one.Unlock()
		defer m.tell(nil)
		run, err := r.Run(life, only)
		switch {
		case err != nil:
			m.log.Error("backup: the run was not kept", "err", err)
		case run.Outcome != Whole:
			m.log.Error("backup: the run did not copy everything", "outcome", run.Outcome, "why", run.Why)
		}
	})
	return id, nil
}

func (m *Module) ready(ctx context.Context) (*Runner, Keys, error) {
	if err := m.set.Able(ctx); err != nil {
		return nil, nil, err
	}
	return m.open(ctx)
}

func (m *Module) tell(r *Run) {
	m.mu.Lock()
	m.now = r
	m.mu.Unlock()
}

// --- the verbs ----------------------------------------------------------------

// Name is the module's.
func (m *Module) Name() string { return "backup" }

const since = 21 // the protocol these verbs arrived in

// Verbs are an administrator's alone, at a terminal: none is served to a
// browser or a token.
func (m *Module) Verbs() []module.Verb {
	c := func(verb, param, result, doc string) module.Contract {
		return module.Contract{Verb: verb, Area: "backups", Since: since, Param: param, Result: result, Doc: doc}
	}
	change := func(c module.Contract) module.Contract { c.Mutates, c.Privileged = true, true; return c }
	return []module.Verb{
		module.Handle(c("backup.status", "", "{place, why, running?: {id, stack?, began}, recovery: {made, confirmed}, runs: [{id, stack?, began, ended, outcome, why?, parts: [{stack, ran?, started, outcome, why?, snapshot?, at, bytes, files, down}]}]}",
			"Where the copies go, and how the last ten runs ended. why says why no run can begin: no-place, or locked. A part is a stack's, or AutoPanel's own, .host: when it was copied, and for how many seconds it was down. outcome is whole, partial, failed, interrupted or gone."), m.status),
		module.Handle(change(c("backup.run", "{stack?}", "{id}", "Begins a run now: every stack, one after another, and AutoPanel itself; or one stack alone. Each stack is stopped for its copy. backup.status says how it goes.")), m.run),
		module.Handle(change(c("backup.recovery.new", "", "{key}", "Makes a recovery key, which opens the copies when this host is gone, and answers it, once. The one before no longer opens them.")), m.newRecovery),
		module.Handle(change(c("backup.recovery.confirm", "{last}", "", "Says that somebody kept the recovery key: last is its last group of letters.")), m.confirm),
	}
}

// Errors are the module's, for clients.
func (m *Module) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: ErrNoPlace, Code: -32440, Name: "backup.no_place", Message: "no place for backups is set: run sudo autopanel --backups set on the server"},
		{Err: ErrLocked, Code: -32441, Name: "backup.locked", Message: "the vault is locked, and the key of the copies is in it: root logs in once"},
		{Err: ErrBusy, Code: -32442, Name: "backup.busy", Message: "a run is going on, or AutoPanel is just starting"},
		{Err: ErrNoStack, Code: -32443, Name: "backup.no_stack", Message: "there is no such stack, or it was never applied"},
		{Err: ErrNotTheKey, Code: -32444, Name: "backup.not_the_key", Message: "that is not the last group of the recovery key"},
	}
}

// Status is backup.status's answer.
type Status struct {
	Place    string `json:"place"`
	Why      string `json:"why"` // why no run can begin: "", "no-place" or "locked"
	Running  *Run   `json:"running,omitempty"`
	Recovery struct {
		Made      int64 `json:"made"`
		Confirmed int64 `json:"confirmed"`
	} `json:"recovery"`
	Runs []Told `json:"runs"`
}

func (m *Module) status(ctx context.Context, _ struct{}) (s Status, err error) {
	if s.Place, err = m.set.Place(ctx); err != nil {
		return Status{}, err
	}
	switch err := m.set.Able(ctx); {
	case errors.Is(err, ErrNoPlace):
		s.Why = "no-place"
	case errors.Is(err, ErrLocked):
		s.Why = "locked"
	case err != nil:
		return Status{}, err
	}
	k, err := m.set.Recovery(ctx)
	if err != nil {
		return Status{}, err
	}
	s.Recovery.Made, s.Recovery.Confirmed = k.Made, k.Confirmed
	r, _, err := m.open(ctx)
	if err != nil {
		return Status{}, err
	}
	if s.Runs, err = r.Store.Last(ctx, 10); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.now != nil {
		now := *m.now
		s.Running = &now
	}
	return s, nil
}

// RunAsk is backup.run's param.
type RunAsk struct {
	Stack string `json:"stack,omitempty"`
}

// Begun is its answer.
type Begun struct {
	ID string `json:"id"`
}

func (m *Module) run(ctx context.Context, p RunAsk) (Begun, error) {
	id, err := m.begin(ctx, p.Stack)
	return Begun{ID: id}, err
}

// Made is a recovery key, told once.
type Made struct {
	Key string `json:"key"`
}

func (m *Module) newRecovery(ctx context.Context, _ struct{}) (Made, error) {
	if !m.one.TryLock() {
		return Made{}, ErrBusy
	}
	defer m.one.Unlock()
	r, keys, err := m.ready(ctx)
	if err != nil {
		return Made{}, err
	}
	key, err := ReplaceRecovery(ctx, m.set, keys, r.Now().Unix())
	return Made{Key: key}, err
}

// ReplaceRecovery makes a recovery key, and answers it once it opens the
// repository and what shows it is kept.
func ReplaceRecovery(ctx context.Context, set Settings, keys Keys, now int64) (string, error) {
	key := NewKey()
	// First what is kept: a key that opens it and that nobody can confirm
	// would be told as one that somebody has.
	if err := set.SetRecovery(ctx, Recovery{Last: LastGroup(key), Made: now}); err != nil {
		return "", err
	}
	if err := keys.NewRecovery(ctx, []byte(key)); err != nil {
		return "", err
	}
	return key, nil
}

// ConfirmAsk is backup.recovery.confirm's param.
type ConfirmAsk struct {
	Last string `json:"last"`
}

func (m *Module) confirm(ctx context.Context, p ConfirmAsk) (struct{}, error) {
	r, _, err := m.open(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, Confirm(ctx, m.set, p.Last, r.Now().Unix())
}

// Confirm notes that somebody showed the recovery key's last group.
func Confirm(ctx context.Context, set Settings, last string, now int64) error {
	k, err := set.Recovery(ctx)
	if err != nil {
		return err
	}
	if k.Last == "" || strings.TrimSpace(last) == "" || LastGroup(last) != k.Last {
		return ErrNotTheKey
	}
	k.Confirmed = now
	return set.SetRecovery(ctx, k)
}
