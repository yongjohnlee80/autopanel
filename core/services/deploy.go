package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// A DEPLOY — the images a stack names are pulled again, and what moved is
// restarted onto the new one, watched, and put back when it does not come up.
// It is the core's from the line that admits it: the call that asked answers
// at once, and services.deploy.get says how it ended.
//
// What undoes a step is in the store before the step is taken. So a core that
// stops in the middle finds the deploy at its next start, and brings it to an
// end from what is installed and what runs (SettleDeploys). A deploy has ended
// when the store says so, and not before.
//
// Decision: docs/decisions/services.md#a-deploy-is-watched-and-taken-back

// Deploy is a deploy under way, as the store keeps it with its stack.
type Deploy struct {
	ID    string     `json:"id"`
	By    string     `json:"by"`
	At    int64      `json:"at"`    // Unix seconds
	Was   []UnitFile `json:"was"`   // the units before it
	Now   []UnitFile `json:"now"`   // the units it writes; none until the images are pulled, and then no unit was written
	Moved []string   `json:"moved"` // the services whose image moved, stopped ones among them
	Wait  int        `json:"wait"`  // the seconds a service may take to be up
	Why   string     `json:"why"`   // set when it could not be put back: it waits for a person
}

// LastDeploy is a deploy that ended, as the stack's record keeps it.
type LastDeploy struct {
	ID       string         `json:"id"`
	By       string         `json:"by"`
	At       int64          `json:"at"`
	Ended    int64          `json:"ended"`
	Outcome  string         `json:"outcome"`
	Why      string         `json:"why,omitempty"`
	Services []DeployedUnit `json:"services,omitempty"`
	// TakenBack: this deploy was taken back, or one before it was and the new
	// image has not come up since. It is what the host's check asks.
	TakenBack bool `json:"taken_back,omitempty"`
}

// How a deploy stands.
const (
	DeployRunning   = "running"
	DeployStayed    = "stayed"       // the new images run
	DeployUnchanged = "unchanged"    // nothing was written: nothing moved, or why says what stood in the way
	DeployBack      = "taken back"   // the images before run again
	DeployNotBack   = "not put back" // neither is known to run: services.deploy.resolve
	DeployKept      = "kept"         // a person kept the units as they were found
)

// DeployAsk is services.deploy's param.
type DeployAsk struct {
	Ref
	Wait int `json:"wait,omitempty"` // seconds a service may take to be up: 120 when 0; 30 to 600
}

// DeployOf is services.deploy.get's param: a deploy by its id, or the stack's
// last.
type DeployOf struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

// ResolveAsk is services.deploy.resolve's param.
type ResolveAsk struct {
	Name string `json:"name"`
	Keep bool   `json:"keep,omitempty"`
}

// DeployView is a deploy as a caller sees it: names, digests and an outcome.
type DeployView struct {
	Name     string         `json:"name"`
	ID       string         `json:"id"`
	Outcome  string         `json:"outcome"`
	Services []DeployedUnit `json:"services,omitempty"`
	Why      string         `json:"why,omitempty"`
}

// DeployedUnit is one service whose image moved.
type DeployedUnit struct {
	Service string `json:"service"`
	Image   string `json:"image"`
	Was     string `json:"was"`
	Now     string `json:"now"`
}

var (
	ErrDeploying     = errors.New("services: a deploy of the stack is under way, or was not put back")
	ErrNoDeploy      = errors.New("services: the stack has no such deploy")
	ErrNotThisDeploy = errors.New("services: the stack's deploy under way is not this one")
	ErrBadWait       = errors.New("services: a deploy waits for a service between 30 and 600 seconds")
)

// pace is a deploy's clocks.
type pace struct {
	look   time.Duration // between two looks at what was restarted
	steady time.Duration // how long a service runs without a restart to be up
	wait   time.Duration // how long it may take to be up, when the caller does not say
	pull   time.Duration // for each image
	end    time.Duration // for the write of an end the store does not take
	retry  time.Duration // before the first retry of that write, and doubled after each
}

var defaultPace = pace{look: time.Second, steady: 15 * time.Second, wait: 2 * time.Minute, pull: 10 * time.Minute, end: time.Minute, retry: time.Second}

// minWait leaves room for the steady time: a shorter one would take back every
// deploy.
const minWait, maxWait = 30, 600

// Seen is what the host says of a container.
type Seen struct {
	Asked  bool   // it runs the image that was asked for
	Check  bool   // it has a health check
	Health string // "healthy", "unhealthy", "starting"; "" when it is not known
}

// Auditor records what a deploy came to: it ends after the call that asked.
type Auditor interface {
	Audit(ctx context.Context, actor, action, subject, detail string) error
}

// SetLife gives the deploys the core's own time: they end with it, not with a
// call. SetAudit gives them the audit log. Each is set once, before the verbs
// are served.
func (m *Module) SetLife(ctx context.Context) { m.life = ctx }
func (m *Module) SetAudit(a Auditor)          { m.audit = a }

// Limits says whether the caller of a verb may touch a stack, by the stack's
// id; "" is a name no stack has. A caller that is limited to one stack is
// refused the same for another and for none.
type Limits interface {
	OnStack(ctx context.Context, stackID string) error
}

// SetLimits gives the verbs a limited token may call their judge of stacks. Set
// once, before the verbs are served.
func (m *Module) SetLimits(l Limits) { m.limits = l }

// deployable is the one way the verbs a limited token may call come to their
// stack: the limit is read again, for the row the verb acts on. A deploy
// holds the stack's lock, so that the row stays that one.
func (m *Module) deployable(ctx context.Context, name string) (Service, error) {
	svc, err := m.known(ctx, name)
	if m.limits != nil {
		if lerr := m.limits.OnStack(ctx, svc.ID); lerr != nil {
			return Service{}, lerr
		}
	}
	return svc, err
}

// free refuses a change to a stack whose deploy is under way, or was not put
// back: its units are the deploy's to write until it has ended. The caller
// holds the stack's lock, and svc is its row as read under it.
func (m *Module) free(svc Service) error {
	if svc.Deploying != nil {
		return with(ErrDeploying, svc.Deploying.ID)
	}
	return nil
}

func (m *Module) deploy(ctx context.Context, r DeployAsk) (DeployView, error) {
	if r.Wait != 0 && (r.Wait < minWait || r.Wait > maxWait) {
		return DeployView{}, ErrBadWait
	}
	// Refused before the lock is waited for: how long another stack's change
	// takes is nothing for a limited caller to learn. And again under it.
	if m.limits != nil {
		if _, err := m.deployable(ctx, r.Name); err != nil {
			return DeployView{}, err
		}
	}
	defer m.lock(r.Name)()
	svc, err := m.deployable(ctx, r.Name)
	if err != nil {
		return DeployView{}, err
	}
	if err := m.mayChange(ctx, r.Name); err != nil { // after the limit: it tells a limited caller of its own stack alone
		return DeployView{}, err
	}
	if svc, err = m.ready(svc, r.Ref); err != nil {
		return DeployView{}, err
	}
	if svc.Pending != nil {
		// Its units are not all as the record says: an apply finishes it first.
		return DeployView{}, with(ErrNotApplied, "an apply did not finish")
	}
	id, err := newDeployID()
	if err != nil {
		return DeployView{}, err
	}
	by := module.Principal(ctx)
	d := Deploy{ID: id, By: by, At: m.now().Unix(), Was: slices.Clone(svc.Applied.Units), Wait: r.Wait}
	// The record first: a core stopped after this line finds it, and every
	// other change of the stack is refused from it on.
	if err := m.store.AdmitDeploy(ctx, svc.ID, d); err != nil {
		if errors.Is(err, ErrNotThisDeploy) {
			return DeployView{}, with(ErrDeploying, svc.Name)
		}
		// The store may have taken it all the same, and nothing would end it.
		m.goes(func(life context.Context) {
			m.end(life, svc, d, DeployUnchanged, fmt.Errorf("its admission failed: %w", err))
		})
		return DeployView{}, err
	}
	svc.Deploying = &d
	m.goes(func(life context.Context) { m.carry(life, svc, r.Service, d) })
	return DeployView{Name: svc.Name, ID: d.ID, Outcome: DeployRunning}, nil
}

func newDeployID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// goes runs a deploy apart from the call that asked for it.
func (m *Module) goes(fn func(life context.Context)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.life.Err() != nil {
		return // the core stops: what is on record is the next start's
	}
	m.running.Add(1)
	go func() {
		defer m.running.Done()
		fn(m.life)
	}()
}

// DeploysEnd waits until no deploy is under way in this core. Once its life
// has ended each stops where it is, for the next start.
func (m *Module) DeploysEnd() {
	m.mu.Lock()   // one that is being started is counted, or sees that life has ended
	m.mu.Unlock() //nolint:staticcheck // SA2001: the lock is a barrier
	m.running.Wait()
}

func (m *Module) waitOf(d Deploy) time.Duration {
	if d.Wait > 0 {
		return time.Duration(d.Wait) * time.Second
	}
	return m.pace.wait
}

// carry is one deploy, from the pull to its end.
func (m *Module) carry(life context.Context, svc Service, service string, d Deploy) {
	// What runs is kept before anything is pulled: a pull that moves a tag
	// takes the image's name away, and its unit would find it no more. The way
	// back then needs no registry, and a prune meanwhile leaves it.
	if err := m.keep(life, svc.Name, d.Was); err != nil {
		if life.Err() == nil {
			m.end(life, svc, d, DeployUnchanged, fmt.Errorf("the images that run now could not be kept for the way back: %w", err))
		}
		return
	}
	now, moved, err := m.pulled(life, svc, service)
	if life.Err() != nil {
		return // the core stops: nothing was written, and the next start ends it
	}
	if err != nil || len(moved) == 0 {
		m.end(life, svc, d, DeployUnchanged, err)
		return
	}
	// The plan is in the store before the first unit is touched.
	d.Now, d.Moved = now, moved
	if err := m.store.PlanDeploy(life, svc.ID, d); err != nil {
		if errors.Is(err, ErrNotThisDeploy) {
			m.gone(life, svc, d)
		} else if life.Err() == nil {
			d.Now, d.Moved = nil, nil
			m.end(life, svc, d, DeployUnchanged, fmt.Errorf("the plan could not be kept: %w", err))
		}
		return
	}
	up := m.bring(life, svc, d.Now, moved, m.waitOf(d))
	switch {
	case life.Err() != nil:
	case up == nil:
		m.end(life, svc, d, DeployStayed, nil)
	default:
		m.takeBack(life, svc, d, up)
	}
}

// keep holds the images units name in the stack's storage.
func (m *Module) keep(ctx context.Context, name string, units []UnitFile) error {
	ctx, cancel := context.WithTimeout(ctx, m.pace.pull)
	defer cancel()
	var refs []string
	for _, u := range units {
		if ref := u.imageRef(); u.Kind == KindContainer && u.Digest != "" && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return m.host.Keep(ctx, name, refs, func(ctx context.Context, image string) (*Credential, error) { return m.credential(ctx, name, image) })
}

// takeBack puts the units before a deploy back, and sees them up.
func (m *Module) takeBack(life context.Context, svc Service, d Deploy, why error) {
	err := m.bring(life, svc, d.Was, d.Moved, m.waitOf(d))
	switch {
	case life.Err() != nil:
	case err == nil:
		m.end(life, svc, d, DeployBack, why)
	default:
		// It is not known which units run. The deploy stays with the stack, and
		// says why; the next start of the core tries again, or a person does.
		d.Why = said(why) + "; and the way back: " + said(err)
		if err := m.store.FailDeploy(life, svc.ID, d); errors.Is(err, ErrNotThisDeploy) {
			m.gone(life, svc, d)
			return
		} else if err != nil {
			m.log.Error("services: why a deploy was not put back could not be written; the core's next start finds the deploy", "stack", svc.Name, "deploy", d.ID, "why", d.Why, "err", err)
		}
		m.said(life, svc, d, DeployNotBack, d.Why)
	}
}

// pulled asks the registry what each image's reference points to now, and
// answers the units with the new digests, and the services whose digest moved.
func (m *Module) pulled(life context.Context, svc Service, service string) (now []UnitFile, moved []string, err error) {
	now = slices.Clone(svc.Applied.Units)
	for i, u := range now {
		if u.Kind != KindContainer || service != "" && service != u.Service {
			continue
		}
		ctx, cancel := context.WithTimeout(life, m.pace.pull)
		d, err := m.pullImage(ctx, svc.Name, u.Image)
		cancel()
		if err != nil {
			return nil, nil, fmt.Errorf("pulling %s: %w", u.Image, err)
		}
		if d == u.Digest {
			continue
		}
		now[i].Body = strings.Replace(u.Body, "@"+u.Digest+"\n", "@"+d+"\n", 1)
		now[i].Digest = d
		moved = append(moved, u.Service)
	}
	return now, moved, nil
}

// bring writes units, restarts those of moved that no person stopped, and
// answers nil once each is up on its image.
func (m *Module) bring(life context.Context, svc Service, units []UnitFile, moved []string, wait time.Duration) error {
	which := slices.DeleteFunc(slices.Clone(moved), func(s string) bool { return slices.Contains(svc.Stopped, s) })
	before := map[string]Running{}
	if len(which) > 0 {
		var err error
		if before, err = m.host.Running(life, svc.Name, systemdNames(units, which)); err != nil {
			return fmt.Errorf("reading what runs: %w", err)
		}
	}
	if err := m.host.Install(life, Unit{Name: svc.Name, Files: unitFiles(units, svc.Stopped)}); err != nil {
		return fmt.Errorf("writing the units: %w", err)
	}
	if len(which) == 0 {
		return nil
	}
	if err := m.host.Restart(life, svc.Name, systemdNames(units, which)); err != nil {
		return fmt.Errorf("restarting: %w", err)
	}
	return m.watch(life, svc, units, which, before, wait)
}

// watch looks at the services which until each is up or wait is over. One is
// up when its container runs the image its unit names, in a start that is not
// the one before (when that is known), for the steady time without a restart;
// and is healthy, when it has a check. A container of which that cannot be
// read is not up.
func (m *Module) watch(life context.Context, svc Service, units []UnitFile, which []string, before map[string]Running, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(life, wait)
	defer cancel()
	type start struct {
		invocation string
		restarts   int
	}
	last, since := map[string]start{}, map[string]time.Time{}
	refs := map[string]string{}
	for _, s := range which {
		u, _ := Applied{Units: units}.unit(s)
		refs[svc.Name+"-"+s] = u.imageRef()
	}
	tick := time.NewTicker(m.pace.look)
	defer tick.Stop()
	why := "nothing was seen of it"
	for {
		saw := why
		why = ""
		running, err := m.host.Running(ctx, svc.Name, systemdNames(units, which))
		seen := map[string]Seen{}
		if err == nil {
			seen, err = m.host.Seen(ctx, svc.Name, refs)
		}
		if err != nil {
			if why = "what runs could not be read: " + reason(err); ctx.Err() != nil {
				why = saw // the look was cut off by the limit: the one before says more
			}
		}
		for _, s := range which {
			if err != nil {
				break
			}
			u, _ := Applied{Units: units}.unit(s)
			r, c := running[u.systemdName()], seen[svc.Name+"-"+s]
			now := start{r.Invocation, r.Restarts}
			if last[s] != now || r.Active != "active" || r.Queued {
				last[s], since[s] = now, m.now()
			}
			w := ""
			switch old, known := before[u.systemdName()]; {
			// The start first: a unit that waits for its turn, behind one it
			// needs, shows how its old start ended, "failed" for a program that
			// ends with a status of its own when it is told to stop.
			case r.Queued, r.Invocation == "", known && r.Invocation == old.Invocation:
				w = "was not started again yet"
			case r.Active == "failed":
				return fmt.Errorf("%s failed: systemd gave up on it after %d restarts", s, r.Restarts)
			case r.Active != "active":
				w = "is " + r.Active
			case !c.Asked:
				w = "does not run the image yet"
			case c.Check && c.Health != "healthy":
				w = "has a health check that says " + orUnknown(c.Health)
			case m.now().Sub(since[s]) < m.pace.steady:
				w = "has not run long enough without a restart"
			}
			if w != "" && r.Restarts > 0 {
				w += fmt.Sprintf(", restarted %d times by systemd", r.Restarts)
			}
			if w != "" && why == "" {
				why = s + " " + w
			}
		}
		if why == "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not up after %s: %s", wait, why)
		case <-tick.C:
		}
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "nothing yet"
	}
	return s
}

// ended is what is applied once a deploy came to outcome.
func (a Applied) ended(d Deploy, outcome string, at int64, why string) Applied {
	back := outcome == DeployBack || outcome == DeployKept || outcome == DeployUnchanged && why != "" && a.Last != nil && a.Last.TakenBack
	a.Units = d.Was
	if outcome == DeployStayed {
		a.Units = d.Now
	}
	a.Last = &LastDeploy{ID: d.ID, By: d.By, At: d.At, Ended: at, Outcome: outcome, Why: why, Services: d.services(), TakenBack: back}
	return a
}

func (d Deploy) services() (out []DeployedUnit) {
	for _, s := range d.Moved {
		was, _ := Applied{Units: d.Was}.unit(s)
		now, _ := Applied{Units: d.Now}.unit(s)
		out = append(out, DeployedUnit{Service: s, Image: now.Image, Was: was.Digest, Now: now.Digest})
	}
	return out
}

// end writes a deploy's end: what is applied, the deploy as the last one, and
// the deploy under way cleared, in one statement. When the store does not take
// it, the deploy has not ended, and reads as running: the write is tried again
// for a while here, and then at the core's next start.
func (m *Module) end(life context.Context, svc Service, d Deploy, outcome string, cause error) {
	why := ""
	if cause != nil {
		why = said(cause)
	}
	a := svc.Applied.ended(d, outcome, m.now().Unix(), why)
	ctx, cancel := context.WithTimeout(life, m.pace.end)
	defer cancel()
	for wait := m.pace.retry; ; wait *= 2 {
		err := m.store.EndDeploy(ctx, svc.ID, d.ID, a)
		if err == nil || errors.Is(err, ErrNotThisDeploy) && m.wasEnded(ctx, svc, d) {
			break
		}
		if errors.Is(err, ErrNotThisDeploy) {
			m.gone(ctx, svc, d)
			return
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
			continue
		case <-ctx.Done():
			t.Stop()
		}
		m.log.Error("services: a deploy's end could not be written; the core's next start does", "stack", svc.Name, "deploy", d.ID, "outcome", outcome, "err", err)
		return
	}
	// The images that are applied are kept, and no other: a tag that moved by
	// a pull whose deploy came to nothing leaves them found.
	if err := m.keep(ctx, svc.Name, a.Units); err != nil {
		m.log.Warn("services: the images a stack keeps are not those it runs", "stack", svc.Name, "err", err)
	}
	m.said(ctx, svc, d, outcome, why)
}

// wasEnded says whether the end of d is on record: a write that landed and
// whose answer was lost finds, when it is tried again, no deploy to end.
func (m *Module) wasEnded(ctx context.Context, svc Service, d Deploy) bool {
	now, err := m.store.Get(ctx, svc.Name)
	return err == nil && now.ID == svc.ID && now.Applied.Last != nil && now.Applied.Last.ID == d.ID
}

// gone is a deploy whose record another took the place of: nothing more is
// done for it.
func (m *Module) gone(ctx context.Context, svc Service, d Deploy) {
	m.said(ctx, svc, d, "not on record", "the stack's deploy under way is not this one any more")
}

// said leaves a deploy's outcome in the audit log, as its caller's.
func (m *Module) said(ctx context.Context, svc Service, d Deploy, outcome, why string) {
	m.log.Info("services: a deploy ended", "stack", svc.Name, "deploy", d.ID, "outcome", outcome, "why", why)
	if m.audit == nil {
		return
	}
	by := d.By
	if by == "" {
		by = "autopanel"
	}
	if err := m.audit.Audit(ctx, by, "services.deploy.ended", "stack "+svc.Name, d.told(outcome, why)); err != nil {
		m.log.Warn("services: a deploy's audit entry", "stack", svc.Name, "err", err)
	}
}

// told is a deploy's end for the audit log: its id, how it ended, each image
// that moved, and why.
func (d Deploy) told(outcome, why string) string {
	s := outcome
	for _, u := range d.services() {
		s += fmt.Sprintf(", %s %s to %s", u.Service, shortDigest(u.Was), shortDigest(u.Now))
	}
	if why != "" {
		s += ": " + why
	}
	return s + " (deploy " + d.ID + ")"
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	return d[:min(12, len(d))]
}

// deployGet reads the store and nothing else.
func (m *Module) deployGet(ctx context.Context, r DeployOf) (DeployView, error) {
	svc, err := m.deployable(ctx, r.Name)
	if err != nil {
		return DeployView{}, err
	}
	d := svc.deployed()
	if d == nil || r.ID != "" && d.ID != r.ID {
		return DeployView{}, ErrNoDeploy
	}
	return *d, nil
}

// deployed is the stack's deploy under way, or its last; nil for none.
func (s Service) deployed() *DeployView {
	if d := s.Deploying; d != nil {
		out := &DeployView{Name: s.Name, ID: d.ID, Outcome: DeployRunning, Services: d.services(), Why: d.Why}
		if d.Why != "" {
			out.Outcome = DeployNotBack
		}
		return out
	}
	if l := s.Applied.Last; l != nil {
		return &DeployView{Name: s.Name, ID: l.ID, Outcome: l.Outcome, Services: l.Services, Why: l.Why}
	}
	return nil
}

// resolve ends a deploy that was not put back: by the way back once more, or,
// with keep, by recording the units that are installed as the ones applied.
func (m *Module) resolve(ctx context.Context, r ResolveAsk) (DeployView, error) {
	defer m.lock(r.Name)()
	if err := m.mayChange(ctx, r.Name); err != nil {
		return DeployView{}, err
	}
	svc, err := m.known(ctx, r.Name)
	if err != nil {
		return DeployView{}, err
	}
	d := svc.Deploying
	switch {
	case d == nil:
		return DeployView{}, ErrNoDeploy
	case d.Why == "":
		return DeployView{}, with(ErrDeploying, d.ID)
	}
	again := *d
	again.Why = ""
	if err := m.store.FailDeploy(ctx, svc.ID, again); err != nil { // it is under way again
		return DeployView{}, err
	}
	why := errors.New(d.Why)
	m.goes(func(life context.Context) {
		if !r.Keep {
			m.takeBack(life, svc, again, why)
			return
		}
		switch now, err := m.installed(life, svc, again); {
		case life.Err() != nil:
		case err == nil && now:
			m.end(life, svc, again, DeployStayed, errors.New("kept by a person, as it was found"))
		case err == nil:
			m.end(life, svc, again, DeployKept, errors.New("the units before it are installed, and were kept"))
		default:
			_ = m.store.FailDeploy(life, svc.ID, *d)
			m.log.Warn("services: a deploy's units could not be kept", "stack", svc.Name, "err", err)
		}
	})
	return DeployView{Name: svc.Name, ID: d.ID, Outcome: DeployRunning}, nil
}

var errMixed = errors.New("the units on the host are neither the deploy's nor the ones before it")

// installed says which units are on the host: the deploy's (true), or the ones
// before it.
func (m *Module) installed(ctx context.Context, svc Service, d Deploy) (now bool, err error) {
	paths := make([]string, 0, len(d.Was))
	for _, u := range d.Was {
		paths = append(paths, u.Path)
	}
	have, err := m.host.Installed(ctx, svc.Name, paths)
	if err != nil {
		return false, err
	}
	are := func(units []UnitFile) bool {
		for _, f := range unitFiles(units, svc.Stopped) {
			if have[f.Path] != string(f.Body) {
				return false
			}
		}
		return true
	}
	switch {
	case are(d.Now):
		return true, nil
	case are(d.Was):
		return false, nil
	}
	return false, errMixed
}

// SettleDeploys ends the deploys a core that stopped left under way, and tries
// again those that were not put back. Each is judged by what is installed and
// what runs: a deploy that had stayed, and lacked only its last write, is not
// taken back. It takes as long as a stack takes to be seen running, so it runs
// beside the core's start; the stack refuses other changes until then. Call it
// before the first verb is served: every deploy it finds then is a left one.
func (m *Module) SettleDeploys(ctx context.Context) error {
	left, err := m.store.Deploying(ctx)
	if err != nil {
		return err
	}
	for _, svc := range left {
		m.goes(func(life context.Context) {
			if d, ok := m.takeUp(life, svc); ok {
				m.settleDeploy(life, svc, d, svc.Deploying.Why)
			}
		})
	}
	return nil
}

// takeUp makes the deploy of svc, as it was listed, this goroutine's to end,
// under the stack's lock. One that was not put back can be resolved, or its
// stack removed, by a call that came first: then it is that call's. After
// takeUp it is under way again, and nothing else changes the stack.
func (m *Module) takeUp(life context.Context, svc Service) (Deploy, bool) {
	defer m.lock(svc.Name)()
	now, err := m.store.Get(life, svc.Name)
	if err != nil || now.ID != svc.ID || now.State == Removing || !reflect.DeepEqual(now.Deploying, svc.Deploying) {
		if err != nil && !errors.Is(err, ErrNotFound) {
			m.log.Error("services: a deploy could not be taken up; the next start tries", "stack", svc.Name, "err", err)
		}
		return Deploy{}, false
	}
	d := *now.Deploying
	if d.Why != "" {
		d.Why = ""
		if err := m.store.FailDeploy(life, svc.ID, d); err != nil {
			m.log.Error("services: a deploy could not be taken up again; the next start tries", "stack", svc.Name, "deploy", d.ID, "err", err)
			return Deploy{}, false
		}
	}
	return d, true
}

func (m *Module) settleDeploy(life context.Context, svc Service, d Deploy, before string) {
	if len(d.Now) == 0 {
		m.end(life, svc, d, DeployUnchanged, errors.New("the core stopped before anything was changed"))
		return
	}
	why := errors.New("the core stopped while it was under way")
	if before != "" {
		why = errors.New(before)
	}
	which := slices.DeleteFunc(slices.Clone(d.Moved), func(s string) bool { return slices.Contains(svc.Stopped, s) })
	now, err := m.installed(life, svc, d)
	if err == nil {
		units, outcome := d.Was, DeployBack
		if now {
			units, outcome = d.Now, DeployStayed
		}
		// The start before the restart is not known any more: the same one has
		// to be seen running for the steady time.
		seen := error(nil)
		if len(which) > 0 {
			seen = m.watch(life, svc, units, which, nil, m.waitOf(d))
		}
		if seen == nil {
			if outcome == DeployStayed {
				why = nil
			}
			m.end(life, svc, d, outcome, why)
			return
		}
		why = fmt.Errorf("%w; then %w", why, seen)
	}
	if life.Err() == nil {
		m.takeBack(life, svc, d, why)
	}
}

// said is an error as a deploy's record says it: printable, and brief.
func said(err error) string {
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, err.Error())
	if r := []rune(s); len(r) > 400 {
		s = string(r[:200]) + " … " + string(r[len(r)-197:])
	}
	return s
}
