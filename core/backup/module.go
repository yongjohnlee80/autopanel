package backup

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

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
	ID        string `json:"id"`   // what the repository calls it
	Last      string `json:"last"` // LastGroup of it
	Made      int64  `json:"made"`
	Confirmed int64  `json:"confirmed"` // when somebody showed that they have it; 0 for never
}

// Settings are what an administrator chose, and what is kept beside it.
type Settings interface {
	// Place is where the copies go, for people: "" for nowhere.
	Place(ctx context.Context) (string, error)
	// Since is when it was named.
	Since(ctx context.Context) (int64, error)
	// Able is nil when a run could begin: ErrNoPlace, or ErrLocked.
	Able(ctx context.Context) error
	Recovery(ctx context.Context) (Recovery, error)
	SetRecovery(ctx context.Context, r Recovery) error
	// Plan is what an administrator set, DefaultPlan before.
	Plan(ctx context.Context) (Plan, error)
	SetPlan(ctx context.Context, p Plan) error
	Care(ctx context.Context) (Care, error)
	SetCare(ctx context.Context, c Care) error
	// Here is the folder the copies go to when it is on a disk of this host, ""
	// otherwise.
	Here(ctx context.Context) (string, error)
}

// Keys changes who can open the repository.
type Keys interface {
	// AddRecovery has another recovery key open it, and answers its id there.
	AddRecovery(ctx context.Context, secret []byte) (id string, err error)
	// OnlyRecovery removes every recovery key but that one.
	OnlyRecovery(ctx context.Context, id string) error
}

// Tools are what works with the repository and the stacks.
type Tools struct {
	Runner   *Runner
	Restorer *Restorer
	Keys     Keys
	Copies   Copies
}

// Module answers for the backups, and makes the runs.
type Module struct {
	set  Settings
	open func(ctx context.Context) (*Tools, error)
	sees func(ctx context.Context) bool // whether the caller may read the stacks
	log  *slog.Logger
	// lock keeps the other processes of this host from the repository.
	lock func() (release func(), err error)

	clock func() time.Time
	look  time.Duration // how often the nights look at the clock

	one   sync.Mutex     // held while a run, or a change of the keys, goes on
	going sync.WaitGroup // the runs

	mu   sync.Mutex
	now  *Run     // the run that goes on
	back *Restore // the restore that does
	life context.Context
}

// NewModule is the backups of a host. open makes what runs them, by the
// settings as they are then; it works without a place, for Settle. All are nil
// for the list of contracts.
func NewModule(set Settings, open func(context.Context) (*Tools, error), lock func() (func(), error), sees func(context.Context) bool, log *slog.Logger) *Module {
	return &Module{set: set, open: open, lock: lock, sees: sees, log: log, clock: time.Now, look: 20 * time.Second}
}

// Serve settles what the last core left, and makes the runs until ctx ends.
func (m *Module) Serve(ctx context.Context) error {
	// A setting up at a terminal that goes on right now is not waited for: what
	// is down is to be up, and it says that it was ended.
	m.one.Lock()
	release, err := m.lock()
	if err != nil {
		m.log.Warn("backup: backups are being set up while the core starts", "err", err)
		release = func() {}
	}
	t, err := m.open(ctx)
	if err == nil {
		// What a run stopped first: a restore that goes back may take its time.
		err = errors.Join(t.Runner.Settle(ctx), t.Restorer.Settle(ctx))
	}
	release()
	m.one.Unlock()
	if err != nil && ctx.Err() == nil {
		m.log.Error("backup: what the last core left is not settled; the next run tries again", "err", err)
	}
	m.mu.Lock()
	m.life = ctx
	m.mu.Unlock()
	m.nights(ctx)
	m.going.Wait() // it starts what it stopped
	return nil
}

// take has the repository for this caller alone, in this process and on this
// host: ErrBusy when another has it.
func (m *Module) take() (release func(), err error) {
	if !m.one.TryLock() {
		return nil, ErrBusy
	}
	free, err := m.lock()
	if err != nil {
		m.one.Unlock()
		return nil, err
	}
	return func() { free(); m.one.Unlock() }, nil
}

// takeForLife is take for what goes on when its call has ended: life is the
// core's own time.
func (m *Module) takeForLife() (life context.Context, release func(), err error) {
	m.mu.Lock()
	life = m.life
	m.mu.Unlock()
	if life == nil || life.Err() != nil {
		return nil, nil, ErrBusy
	}
	release, err = m.take()
	return life, release, err
}

// begin begins a run, which goes on when ctx ends, and answers its id.
func (m *Module) begin(ctx context.Context, only string) (string, error) {
	life, release, err := m.takeForLife()
	if err != nil {
		return "", err
	}
	t, err := m.ready(ctx)
	if err != nil {
		release()
		return "", err
	}
	r := t.Runner
	if only != "" { // said now, and not by a run that fails
		names, err := r.Stacks.Names(ctx)
		if err == nil && !slices.Contains(names, only) {
			err = ErrNoStack
		}
		if err != nil {
			release()
			return "", err
		}
	}
	id := r.NewID()
	r.NewID = func() string { return id }
	m.tell(&Run{ID: id, Stack: only, Began: r.Now().Unix()})
	m.going.Go(func() {
		defer release()
		defer m.tell(nil)
		run, err := r.Run(life, only)
		switch {
		case err != nil:
			m.log.Error("backup: the run was not kept", "err", err)
		case run.Outcome != Whole:
			m.log.Error("backup: the run did not copy everything", "outcome", run.Outcome, "why", run.Why)
		}
		if only != "" || life.Err() != nil {
			return
		}
		if run.Outcome != Whole { // there is nothing to look after in a place that is away
			if err := r.Repository.Answers(life); err != nil {
				m.log.Error("backup: the place of the copies does not answer; old ones are not let go, and nothing is read back", "err", err)
				return
			}
		}
		m.care(life, r)
	})
	return id, nil
}

func (m *Module) ready(ctx context.Context) (*Tools, error) {
	if err := m.set.Able(ctx); err != nil {
		return nil, err
	}
	t, err := m.open(ctx)
	if err != nil {
		return nil, err
	}
	p, err := m.set.Plan(ctx)
	t.Runner.StopLimit = time.Duration(p.Stop) * time.Minute
	return t, err
}

func (m *Module) tellRestore(r *Restore) {
	m.mu.Lock()
	m.back = r
	m.mu.Unlock()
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
		module.Handle(c("backup.status", "", "{place, why, plan: {at, stop, keep: {daily, weekly, monthly}}, care: {pruned, checked, well, why?, since}, running?: {id, stack?, began}, recovery: {made, confirmed}, runs: [{id, stack?, began, ended, outcome, why?, parts: [{stack, ran?, was?, started, left?, outcome, why?, snapshot?, at, bytes, files, without?, down}]}], restoring?, restores: [{id, stack, snapshot, began, ended, outcome, why?, down?, kept, paths: [{path, had, state}]}]}",
			"Where the copies go, when, and how the last ten runs ended. care says when the room of old copies was last given back, and when what is there was last read back, and last well. why says why no run can begin: no-place, or locked. A part is a stack's, or AutoPanel's own, .host: when it was copied, and for how many seconds it was down. ran is what was stopped for it, was what was up before, and left why that is not up again; without are its named volumes that were not there. outcome is whole, partial, failed, interrupted or gone. A restore's is done; back, when the stack didn't come up and has its own data again; failed, when nothing was changed; stuck, and then nothing starts the stack; or left, when somebody said that it is right as it is. down says why a stack that has its own data again did not come up. kept says that what it replaced is still there."), m.status),
		module.Handle(change(c("backup.run", "{stack?}", "{id}", "Begins a run now: every stack, one after another, and AutoPanel itself; or one stack alone. Each stack is stopped for its copy. backup.status says how it goes.")), m.run),
		module.Handle(change(c("backup.set", "{at?, stop?, keep?: {daily, weekly, monthly}}", "{at, stop, keep: {daily, weekly, monthly}}",
			"Sets the plan, as much of it as is given: at is the hour of the night's run by the server's clock, such as 03:30, and \"\" for none; stop is for how many minutes a stack may be down for its copy; keep is how many days', weeks' and months' last copies stay.")), m.plan),
		module.Handle(c("backup.list", "{stack?}", "[{stack, night, snapshot, at, bytes, files}]",
			"The copies that can be put back, of one stack or of all, the newest first. night is one of a run of everything; .host is AutoPanel's own."), m.list),
		module.Handle(c("backup.restore.check", "{stack, snapshot}", "{sha256, stack, copy, replaces, images: [{service, copy, now}], files_changed, disk_needs, disk_free, memory_needs, memory_free, refused}",
			"What putting a stack back from that copy would do. Its data is replaced, and the definition that is applied now stays. refused says why it can't be done. What the stack writes until it is stopped for it is not in the copy."), m.checkRestore),
		module.Handle(change(c("backup.restore.apply", "{stack, snapshot, accept}", "{id}",
			"Puts a stack's data back as it was reviewed: accept is the review's sha256. The stack runs until the copy is there, and is then stopped for a moment. What is replaced is kept until backup.kept.remove; when the stack doesn't come up, its own data goes back. backup.status says how it goes.")), m.applyRestore),
		module.Handle(change(c("backup.restore.leave", "{stack, restore}", "", "Says that the data of a stack whose restore is stuck is right as it is now: it may be started again, by services.start, and is copied as any other. Until then nothing starts it, and no run copies it.")), m.leave),
		module.Handle(change(c("backup.kept.remove", "{stack, restore}", "", "Removes what that restore replaced. This cannot be undone.")), m.removeKept),
		module.Handle(change(c("backup.recovery.new", "", "{key}", "Makes a recovery key, which opens the copies when this host is gone, and answers it, once. The one before opens them too until backup.recovery.confirm confirms the new one.")), m.newRecovery),
		module.Handle(change(c("backup.recovery.confirm", "{last}", "", "Says that somebody kept the recovery key: last is its last group of letters. No other recovery key opens the copies from then on.")), m.confirm),
	}
}

// Errors are the module's, for clients.
func (m *Module) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: ErrNoPlace, Code: -32440, Name: "backup.no_place", Message: "no place for backups is set: run sudo autopanel --backups set on the server"},
		{Err: ErrLocked, Code: -32441, Name: "backup.locked", Message: "the vault is locked, and the key of the copies is in it: root logs in once"},
		{Err: ErrBusy, Code: -32442, Name: "backup.busy", Message: "a run is going on, backups are being set up at a terminal, or AutoPanel is just starting"},
		{Err: ErrNoStack, Code: -32443, Name: "backup.no_stack", Message: "there is no such stack, or it was never applied"},
		{Err: ErrNoCopy, Code: -32446, Name: "backup.no_copy", Message: "there is no such copy of this stack"},
		{Err: ErrChanged, Code: -32447, Name: "backup.changed", Message: "this is not what was reviewed: review it again"},
		{Err: ErrRefused, Code: -32448, Name: "backup.refused", Message: "the review refuses it, and says why"},
		{Err: ErrNotStuck, Code: -32451, Name: "backup.not_stuck", Message: "this is not the stack's last restore, or it is not stuck"},
		{Err: ErrNothingKept, Code: -32449, Name: "backup.nothing_kept", Message: "nothing that this restore replaced is there to be removed"},
		{Err: ErrBadPlan, Code: -32445, Name: "backup.bad_plan", Message: "the plan can't be used"},
		{Err: ErrNotTheKey, Code: -32444, Name: "backup.not_the_key", Message: "that is not the last group of the recovery key"},
	}
}

// Status is backup.status's answer.
type Status struct {
	Place    string `json:"place"`
	Why      string `json:"why"` // why no run can begin: "", "no-place" or "locked"
	Plan     Plan   `json:"plan"`
	Care     Care   `json:"care"`
	Running  *Run   `json:"running,omitempty"`
	Recovery struct {
		Made      int64 `json:"made"`
		Confirmed int64 `json:"confirmed"`
	} `json:"recovery"`
	Runs []Told `json:"runs"`
	// Restoring is the one that goes on, and Restores the last ten.
	Restoring *Restore  `json:"restoring,omitempty"`
	Restores  []Restore `json:"restores"`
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
	if s.Plan, err = m.set.Plan(ctx); err != nil {
		return Status{}, err
	}
	if s.Care, err = m.set.Care(ctx); err != nil {
		return Status{}, err
	}
	t, err := m.open(ctx)
	if err != nil {
		return Status{}, err
	}
	if s.Runs, err = t.Runner.Store.Last(ctx, 10, false); err != nil {
		return Status{}, err
	}
	if s.Restores, err = t.Restorer.Store.Restores(ctx, 10); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.now != nil {
		now := *m.now
		s.Running = &now
	}
	if m.back != nil {
		back := *m.back
		s.Restoring = &back
	}
	return s, nil
}

// PlanAsk is backup.set's param: what is not given stays.
type PlanAsk struct {
	At   *string `json:"at,omitempty"`
	Stop *int    `json:"stop,omitempty"`
	Keep *Rule   `json:"keep,omitempty"`
}

func (m *Module) plan(ctx context.Context, a PlanAsk) (Plan, error) {
	p, err := m.set.Plan(ctx)
	if err != nil {
		return Plan{}, err
	}
	if a.At != nil {
		p.At = *a.At
	}
	if a.Stop != nil {
		p.Stop = *a.Stop
	}
	if a.Keep != nil {
		p.Rule = *a.Keep
	}
	if err := p.Check(); err != nil {
		return Plan{}, err
	}
	return p, m.set.SetPlan(ctx, p)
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
	release, err := m.take()
	if err != nil {
		return Made{}, err
	}
	defer release()
	t, err := m.ready(ctx)
	if err != nil {
		return Made{}, err
	}
	key, k, err := NewRecovery(ctx, t.Keys, t.Runner.Now().Unix())
	if err != nil {
		return Made{}, err
	}
	return Made{Key: key}, m.set.SetRecovery(ctx, k)
}

// NewRecovery makes a recovery key that opens the repository, and what is kept
// of it. The ones before it open it until somebody confirms this one.
func NewRecovery(ctx context.Context, keys Keys, now int64) (string, Recovery, error) {
	key := NewKey()
	id, err := keys.AddRecovery(ctx, []byte(key))
	if err != nil {
		return "", Recovery{}, err
	}
	return key, Recovery{ID: id, Last: LastGroup(key), Made: now}, nil
}

// ConfirmAsk is backup.recovery.confirm's param.
type ConfirmAsk struct {
	Last string `json:"last"`
}

func (m *Module) confirm(ctx context.Context, p ConfirmAsk) (struct{}, error) {
	k, err := m.set.Recovery(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if !k.Is(p.Last) { // before the repository is asked, which may be far away
		return struct{}{}, ErrNotTheKey
	}
	release, err := m.take()
	if err != nil {
		return struct{}{}, err
	}
	defer release()
	t, err := m.ready(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if k, err = k.Confirm(ctx, t.Keys, t.Runner.Now().Unix()); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.set.SetRecovery(ctx, k)
}

// Is reports whether last is the key's last group.
func (k Recovery) Is(last string) bool {
	return k.Last != "" && strings.TrimSpace(last) != "" && LastGroup(last) == k.Last
}

// Confirm is for a key that somebody showed to have: no other recovery key opens
// the repository from then on.
func (k Recovery) Confirm(ctx context.Context, keys Keys, now int64) (Recovery, error) {
	if err := keys.OnlyRecovery(ctx, k.ID); err != nil {
		return k, err
	}
	k.Confirmed = now
	return k, nil
}
