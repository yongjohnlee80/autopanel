package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
)

// REVIEW, THEN APPLY. A review stages the definition (reads each of its files
// once, into a folder only root reaches) and answers what it holds. An apply
// stages it again, is refused unless the two are the same, and then works
// from the staged copy alone: what was reviewed is what runs.

// Planned is a container as a review shows it, before anything is made.
type Planned struct {
	Service   string   `json:"service"`
	Image     string   `json:"image"`
	User      string   `json:"user"`    // "991:991", or "" for the image's own
	Network   string   `json:"network"` // "private" or "host"
	Ports     []string `json:"ports"`
	Mounts    []string `json:"mounts"`
	Memory    int64    `json:"memory"` // bytes; 0 for no limit
	ReadOnly  bool     `json:"read_only"`
	Restart   string   `json:"restart"`
	DependsOn []string `json:"depends_on"`
	CapAdd    []string `json:"cap_add"`
	CapDrop   []string `json:"cap_drop"`
}

// Review is services.check's answer.
type Review struct {
	SHA256     string    `json:"sha256"` // what an apply must be given
	Files      []Input   `json:"files"`
	Containers []Planned `json:"containers"`
	Findings   []Finding `json:"findings"`
	Removes    []string  `json:"removes"` // the services an apply would stop and remove
	// Firewall is each port the stack publishes on a public address, with
	// the firewall's verdict on it and whether it needs a rule; empty when
	// this core drives no firewall.
	Firewall []corefw.PortState `json:"firewall"`
}

// reviewed is a staged definition, read and checked.
type reviewed struct {
	stack    Stack
	manifest Manifest
	findings []Finding
}

// base is everything a stack may have on the host: what was applied, and what
// an apply that did not finish may have made.
func base(svc Service) (Applied, []string) {
	if svc.Pending == nil {
		return svc.Applied, svc.Applied.managed()
	}
	return union(svc.Applied, nil, svc.Pending.Applied, svc.Pending.Managed)
}

// review stages name's definition and checks it. The caller holds the stack's
// lock, and the ports lock when what it does next depends on the ports being
// free.
//
// draft, when not nil, is the definition to review in place of the one in the
// stacks' directory: one AutoPanel holds in memory until it is applied. It may
// mount no file of its own.
//
// from, when not "", is a folder of the host to read the definition from in
// place of the stacks' directory: an import, or a stack's source asked for
// again, reviewed where it is.
func (m *Module) review(ctx context.Context, name string, svc Service, draft []byte, from string) (reviewed, error) {
	compose, envText := draft, []byte(nil)
	var err error
	switch {
	case draft != nil:
		err = m.host.StageDraft(ctx, name, draft)
	case from != "":
		compose, envText, err = m.host.StageSource(ctx, name, from)
	default:
		compose, envText, err = m.host.Stage(ctx, name)
	}
	if err != nil {
		return reviewed{}, err
	}
	env, bad := ParseEnv(envText)
	st, findings := Parse(compose, env)
	for _, line := range bad {
		findings = append(findings, Finding{ID: "bad-env-line", Severity: Refused, Detail: ".env line " + strconv.Itoa(line)})
	}
	managed, data := managedPaths(st), dataPaths(st)
	if draft != nil && len(managed) > 0 {
		return reviewed{}, fmt.Errorf("services: a draft definition mounts files of its own: %v", managed)
	}
	var files []Input
	var missing, links []string
	if from != "" {
		files, missing, links, err = m.host.StageSourcePaths(ctx, name, from, managed)
	} else {
		files, missing, links, err = m.host.StagePaths(ctx, name, managed)
	}
	if err != nil {
		return reviewed{}, err
	}
	for _, p := range missing {
		findings = append(findings, Finding{ID: "missing-file", Severity: Refused, Detail: short(p)})
	}
	present, more, err := m.host.Look(ctx, name, append(append([]string{}, managed...), data...))
	if err != nil {
		return reviewed{}, err
	}
	before, managedBefore := base(svc)
	facts := Facts{Data: before.Data, Managed: managedBefore, Present: present, Links: append(links, more...)}
	all, err := m.store.All(ctx)
	if err != nil {
		return reviewed{}, err
	}
	for _, o := range all {
		if o.Name == name {
			continue
		}
		theirs, _ := base(o)
		for _, p := range theirs.ports() {
			facts.Taken = append(facts.Taken, Claim{Stack: o.Name, PortUse: p})
		}
	}
	if facts.Listening, err = m.host.Listening(ctx, name); err != nil {
		return reviewed{}, err
	}
	if m.guard != nil {
		for _, c := range m.guard.Reserved() {
			if c.Stack != name {
				facts.Taken = append(facts.Taken, c)
			}
		}
		findings = append(findings, m.guard.Review(ctx, name, compose)...)
	}
	findings = append(findings, m.sealedFindings(name, st)...)
	findings = append(findings, m.credentialFindings(ctx, name, st)...)
	findings = append(findings, check(st, facts)...)
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Severity < findings[j].Severity })
	return reviewed{stack: st, manifest: NewManifest(files), findings: findings}, nil
}

func planned(s Spec) Planned {
	p := Planned{Service: s.Name, Image: s.Image, Network: "private", Memory: s.MemLimit, ReadOnly: s.ReadOnly, Restart: s.Restart,
		DependsOn: s.DependsOn, CapAdd: s.CapAdd, CapDrop: s.CapDrop, Ports: []string{}, Mounts: []string{}}
	if s.HasUser {
		p.User = strconv.Itoa(s.UID) + ":" + strconv.Itoa(s.GID)
	}
	if s.HostNetwork {
		p.Network = "host"
	}
	for _, pub := range s.Ports {
		if s.HostNetwork {
			p.Ports = append(p.Ports, portText(pub.Use()))
		} else {
			p.Ports = append(p.Ports, publish(pub))
		}
	}
	for _, mnt := range s.Volumes {
		text := mnt.Source + " → " + mnt.Target
		switch {
		case mnt.Named:
			text += " (volume)"
		case mnt.ReadOnly:
			text += " (read-only)"
		default:
			text += " (data)"
		}
		p.Mounts = append(p.Mounts, text)
	}
	for _, list := range []*[]string{&p.DependsOn, &p.CapAdd, &p.CapDrop} {
		if *list == nil {
			*list = []string{}
		}
	}
	return p
}

func (m *Module) check(ctx context.Context, a CheckAsk) (Review, error) {
	return m.checkOf(ctx, a.Name, nil, a.Origin)
}

// checkOwn is services.check: the review of a stack's own definition, which
// any role may read. It takes no folder: a param that names one is refused as
// a param the verb does not take.
func (m *Module) checkOwn(ctx context.Context, a Named) (Review, error) {
	return m.check(ctx, CheckAsk{Name: a.Name})
}

// checkSource is services.source.check: the review of a definition outside
// the stacks' directory, a folder to import or a stack's recorded source. It
// has the core read a folder of the host, so it is a verb of its own, which
// the read-only roles may not call (docs/decisions/services.md).
func (m *Module) checkSource(ctx context.Context, a CheckAsk) (Review, error) {
	if a.From == "" && !a.Source {
		return Review{}, ErrNoOrigin
	}
	return m.check(ctx, a)
}

// Check is services.check for another module: the review of name's
// definition as it is written, registered or not.
func (m *Module) Check(ctx context.Context, name string) (Review, error) {
	return m.check(ctx, CheckAsk{Name: name})
}

// CheckDraft reviews compose as name's definition without writing it where
// it takes effect: a stack AutoPanel makes (mail) is reviewed from memory,
// and its definition is written only when the administrator applies it. The
// review's sha256 is the one an add of the same bytes, written, answers.
// Refused with ErrDuplicate while a stack of that name is registered, unless
// its owner asks: the next definition of a stack AutoPanel writes is
// reviewed before it is written, and Apply then applies it.
func (m *Module) CheckDraft(ctx context.Context, name string, compose []byte) (Review, error) {
	if compose == nil {
		compose = []byte{}
	}
	return m.checkOf(ctx, name, compose, Origin{})
}

// Add is services.add for another module: it registers and applies name.
func (m *Module) Add(ctx context.Context, name, accept string) error {
	_, err := m.add(asOwner(ctx), Accept{Name: name, Accept: accept})
	return err
}

// Apply is services.apply for another module: it applies the registered
// stack name's definition as it is written, given its review's sha256, with
// the ports it opened before still open.
func (m *Module) Apply(ctx context.Context, name, accept string) error {
	svc, err := m.store.Get(ctx, name)
	if err != nil {
		return err
	}
	_, err = m.applyVerb(asOwner(ctx), Accept{Name: name, Accept: accept, Open: svc.Applied.Open})
	return err
}

// checkOf is a review of name's definition: the one in the stacks' directory,
// a draft held in memory, or the folder o names.
func (m *Module) checkOf(ctx context.Context, name string, draft []byte, o Origin) (Review, error) {
	if !ValidName(name) {
		return Review{}, ErrBadName
	}
	defer m.lock(name)()
	svc, err := m.store.Get(ctx, name)
	registered := err == nil
	switch {
	case errors.Is(err, ErrNotFound):
		svc = Service{Name: name}
	case err != nil:
		return Review{}, err
	case draft != nil && (m.guard == nil || !m.guard.Owns(name)):
		return Review{}, ErrDuplicate
	case svc.Legacy:
		return Review{}, ErrLegacy
	}
	from, err := m.origin(ctx, name, registered, o)
	if err != nil {
		return Review{}, err
	}
	r := Ref{Name: name}
	rev, err := m.review(ctx, r.Name, svc, draft, from)
	if err != nil {
		return Review{}, err
	}
	out := Review{SHA256: rev.manifest.SHA256, Files: rev.manifest.Files, Findings: rev.findings, Containers: []Planned{}, Removes: []string{}}
	if out.Findings == nil {
		out.Findings = []Finding{}
	}
	now := map[string]bool{}
	for _, s := range rev.stack.Services {
		out.Containers = append(out.Containers, planned(s))
		now[s.Name] = true
	}
	for _, u := range svc.Applied.Units {
		if u.Kind == KindContainer && !now[u.Service] {
			out.Removes = append(out.Removes, u.Service)
		}
	}
	out.Firewall = []corefw.PortState{}
	if m.firewall != nil {
		if out.Firewall, err = m.firewall.Review(ctx, corefw.StackOwner(name), PublicWants(rev.stack)); err != nil {
			return Review{}, err
		}
	}
	return out, nil
}

// PublicWants are the ports a stack publishes on a public address, and the
// declared ports of a host-network service: what it may ask the firewall to
// open. A port published on one address keeps it.
//
// Decision: docs/decisions/firewall.md#owners
func PublicWants(st Stack) []corefw.Want {
	var out []corefw.Want
	seen := map[string]bool{}
	for _, s := range st.Services {
		for _, p := range s.Ports {
			if !p.Public() {
				continue
			}
			w := corefw.Want{Proto: p.Proto, From: p.HostFrom, To: p.HostTo}
			if p.Addr.IsValid() && !p.Addr.IsUnspecified() {
				w.Addr = p.Addr
			}
			if !seen[w.Key()] {
				seen[w.Key()] = true
				out = append(out, w)
			}
		}
	}
	return out
}

// ownWants checks that every port to open is one of the stack's own.
func ownWants(st Stack, open []corefw.Want) error {
	mine := map[string]bool{}
	for _, w := range PublicWants(st) {
		mine[w.Key()] = true
	}
	for _, w := range open {
		if !mine[w.Key()] {
			return with(ErrNotOwnPort, w.Key())
		}
	}
	return nil
}

// dropped are the ports the last apply opened that open no longer has.
func dropped(before, open []corefw.Want) []corefw.Want {
	keep := map[string]bool{}
	for _, w := range open {
		keep[w.Key()] = true
	}
	var out []corefw.Want
	for _, w := range before {
		if !keep[w.Key()] {
			out = append(out, w)
		}
	}
	return out
}

func (m *Module) prepare(ctx context.Context, p Accept) (View, error) {
	return m.run(ctx, p, true, true)
}

func (m *Module) add(ctx context.Context, p Accept) (View, error) {
	return m.run(ctx, p, true, false)
}

func (m *Module) applyVerb(ctx context.Context, p Accept) (View, error) {
	return m.run(ctx, p, false, false)
}

// run is prepare, add and apply. first says the stack may be new: add and
// prepare register it, and refuse one an apply has already finished for.
func (m *Module) run(ctx context.Context, p Accept, first, prepareOnly bool) (View, error) {
	if !ValidName(p.Name) {
		return View{}, ErrBadName
	}
	if err := m.podman(ctx); err != nil {
		return View{}, err
	}
	defer m.lock(p.Name)()
	if err := m.mayChange(ctx, p.Name); err != nil {
		return View{}, err
	}
	// What an adoption left when the core stopped in it, before anything
	// reads the definition or begins another.
	if err := m.settle(ctx, p.Name); err != nil {
		return View{}, err
	}
	svc, err := m.store.Get(ctx, p.Name)
	switch {
	case errors.Is(err, ErrNotFound) && first:
		svc = Service{Name: p.Name, State: Deploying}
	case err != nil:
		return View{}, err
	case svc.State == Removing:
		return View{}, ErrBusy
	case svc.Legacy:
		return View{}, ErrLegacy
	case first && len(svc.Applied.Units) > 0:
		return View{}, ErrDuplicate
	}
	if err := m.free(svc); err != nil {
		return View{}, err
	}
	isNew := errors.Is(err, ErrNotFound)
	from, err := m.origin(ctx, p.Name, !isNew, p.Origin)
	if err != nil {
		return View{}, err
	}

	// The ports are claimed under one lock: the check that finds them free
	// and the record that claims them are one step to every other stack.
	m.ports.Lock()
	rev, err := m.review(ctx, p.Name, svc, nil, from)
	if err == nil && rev.manifest.SHA256 != p.Accept {
		err = ErrChanged
	}
	if err == nil {
		err = ownWants(rev.stack, p.Open)
	}
	if err == nil {
		for _, f := range rev.findings {
			if f.Severity == Refused {
				err = with(ErrRefused, strings.TrimSpace(f.ID+" "+f.Service+" "+f.Detail))
				break
			}
		}
	}
	if err == nil {
		err = m.resolveSealed(ctx, rev.stack)
	}
	if err != nil {
		m.ports.Unlock()
		return View{}, err
	}
	before, managedBefore := base(svc)
	next, _ := units(p.Name, rev.stack, nil)
	plan := Applied{Manifest: rev.manifest, Units: next, Data: dataPaths(rev.stack), Roots: managedPaths(rev.stack), Open: p.Open}
	pend := Pending{Step: "user", MayRun: mayRun(svc)}
	var strays []string // what may run from a plan that the last one replaced
	if svc.Pending != nil {
		strays = svc.Pending.MayRun
	}
	pend.Applied, pend.Managed = union(before, managedBefore, plan, nil)
	// A definition read from a folder is written now, and not before: the
	// review was accepted. It is written from the staged copy, so what was
	// reviewed is what is kept, and the definition it replaces is kept aside.
	//
	// The plan is where an adoption turns. Its row, its source's record and
	// the plan are one transaction: written, the stack is the new definition's
	// and its apply is finished by asking again; not written, the definition
	// is put back as it was and the store holds nothing of the attempt. Which
	// of the two it was is read from the store (settle), and never taken from
	// the answer of the write: the same reading finishes an adoption the core
	// stopped in.
	var src *Source
	if from != "" {
		var at int64
		if at, err = m.attempt(ctx, p.Name); err == nil {
			src = &Source{Path: from, ImportedAt: time.Unix(at, 0), SHA256: rev.manifest.SHA256}
			err = m.host.Adopt(ctx, p.Name, !isNew, Adoption{SHA256: src.SHA256, At: at})
		}
	}
	if err == nil {
		err = m.store.Accept(ctx, p.Name, isNew, src, pend)
	}
	if from != "" {
		// A settle that fails after the plan was written stops nothing: the
		// definition is in place, and what the adoption kept aside waits for
		// the next settle. After a plan that was not written, it is said.
		if serr := m.settle(context.WithoutCancel(ctx), p.Name); serr != nil && err != nil {
			err = fmt.Errorf("%w; and the definition is not yet as it was (%v): the next add or apply of the stack, or the core's next start, puts it back", err, serr)
		}
	}
	m.ports.Unlock()
	if err != nil {
		return View{}, err
	}
	svc.Pending = &pend

	m.working(p.Name, true)
	defer m.working(p.Name, false)
	// A step that fails says which, and why, to the caller: its error is the
	// host's own (a tool's message), cut short.
	fail := func(step string, err error) (View, error) {
		pend.Step = step
		_ = m.store.SetPending(context.WithoutCancel(ctx), p.Name, pend)
		return View{}, &detailed{err: fmt.Errorf("%w: %s, at %q: %v", ErrIncomplete, p.Name, step, err), detail: step + ": " + reason(err)}
	}
	if err := m.host.EnsureUser(ctx, p.Name); err != nil {
		return fail("user", err)
	}

	// The images that run are kept before one is pulled: a new service of the
	// same repository and tag moves the tag, and the digest that runs would then
	// be found under no name (deploy.go). An apply goes on without it: it needs
	// no registry for what it has, and keeping an image that is gone would.
	m.keepRunning(ctx, p.Name, append(slices.Clone(svc.Applied.Units), before.Units...))
	// Only an image whose reference is new or changed is pulled. One that is
	// as it was runs the digest already recorded: an apply does not move a
	// tag, and needs no registry for what it has.
	digests := map[string]string{}
	for _, s := range rev.stack.Services {
		if d := digestOf(svc.Applied, before, s.Name, s.Image); d != "" {
			repo, _ := ImageRef(s.Image)
			if has, err := m.host.HasImage(ctx, p.Name, repo+"@"+d); err != nil {
				return fail("pull", err)
			} else if has {
				digests[s.Name] = d
				continue
			}
		}
		// Nor does an image named by its digest that the stack's user has: it
		// was pulled ahead (PullImage), and the registry has no say in it.
		if repo, pick := ImageRef(s.Image); strings.HasPrefix(pick, "@") {
			if has, err := m.host.HasImage(ctx, p.Name, repo+pick); err == nil && has {
				digests[s.Name] = pick[1:]
				continue
			}
		}
		d, err := m.pullImage(ctx, p.Name, s.Image)
		if err != nil {
			return fail("pull", err)
		}
		digests[s.Name] = d
	}
	next, generated := units(p.Name, rev.stack, digests)
	plan.Units = next
	pend.Applied, pend.Managed = union(before, managedBefore, plan, nil)

	// What was managed and no longer is goes: a file the definition lost, and
	// a folder it no longer mounts.
	commit := Commit{Managed: rev.manifest.paths(), Data: plan.Data, Generated: generated}
	have := map[string]bool{}
	for _, f := range plan.managed() {
		have[f] = true
	}
	for _, f := range managedBefore {
		if !have[f] {
			commit.Stale = append(commit.Stale, f)
		}
	}
	if prepareOnly {
		if err := m.host.Commit(ctx, p.Name, commit); err != nil {
			return fail("files", err)
		}
		pend.Step, pend.Prepared = "prepared", true
		if err := m.store.SetPending(ctx, p.Name, pend); err != nil {
			return View{}, err
		}
		svc.Pending = &pend
		m.working(p.Name, false)
		return m.view(ctx, svc), nil
	}

	// From here the services can change, so what they may be started from is
	// in the store first: a core that stops before the end leaves it there.
	pend.Step = "files"
	if err := m.store.SetPending(ctx, p.Name, pend); err != nil {
		return fail("record", err)
	}

	// What the new file no longer has, and what an apply that failed wrote
	// and this one does not want: stopped, and its unit deleted, so that a
	// boot cannot bring it back.
	keep := map[string]bool{}
	for _, u := range next {
		keep[u.Path] = true
	}
	var gonePaths, goneUnits []string
	for _, u := range before.Units {
		if !keep[u.Path] {
			gonePaths = append(gonePaths, u.Path)
			goneUnits = append(goneUnits, u.systemdName())
		}
	}
	if len(gonePaths) > 0 {
		if err := m.host.Stop(ctx, p.Name, goneUnits); err != nil {
			return fail("remove", err)
		}
		if err := m.host.DeleteUnits(ctx, p.Name, gonePaths); err != nil {
			return fail("remove", err)
		}
	}
	// The ports the last apply opened that this one does not: closed through
	// the lockout guard, before anything new starts.
	if gone := dropped(svc.Applied.Open, p.Open); m.firewall != nil && len(gone) > 0 {
		if err := m.firewall.Close(ctx, corefw.StackOwner(p.Name), gone); err != nil {
			return fail("firewall", err)
		}
	}
	if err := m.host.Commit(ctx, p.Name, commit); err != nil {
		return fail("files", err)
	}

	// A service a person stopped stays stopped, and so does every service
	// that needs one: started, it would start what was stopped.
	stopped := map[string]bool{}
	for _, s := range svc.Stopped {
		if _, ok := (Applied{Units: next}).unit(s); ok {
			stopped[s] = true
			for _, d := range dependants(next, s) {
				stopped[d] = true
			}
		}
	}
	svc.Stopped = keys(stopped)
	if err := m.store.SetStopped(ctx, p.Name, svc.Stopped); err != nil {
		return fail("units", err)
	}
	if err := m.host.Install(ctx, Unit{Name: p.Name, Files: unitFiles(next, svc.Stopped)}); err != nil {
		return fail("units", err)
	}

	// Changed is measured against what was applied, never against the disk:
	// after a failure the disk already holds the new files.
	var again, fresh []string
	for _, u := range next {
		if u.Kind != KindContainer || stopped[u.Service] {
			continue
		}
		old, ok := svc.Applied.unit(u.Service)
		switch {
		case startedAs(before, u, rev.manifest), slices.Contains(strays, u.Service):
			again = append(again, u.Service)
		case !ok:
			fresh = append(fresh, u.Service)
		case !sameUnit(old, u, svc.Applied.Manifest, rev.manifest):
			again = append(again, u.Service)
		default:
			fresh = append(fresh, u.Service) // a start of what runs changes nothing
		}
	}
	if len(again) > 0 {
		if err := m.host.Restart(ctx, p.Name, systemdNames(next, again)); err != nil {
			return fail("start", err)
		}
	}
	if len(fresh) > 0 {
		if err := m.host.Start(ctx, p.Name, systemdNames(next, fresh)); err != nil {
			return fail("start", err)
		}
	}
	// Opening is the last change before the record: after the containers are
	// up, so a failed apply leaves no port open with nothing behind it.
	if m.firewall != nil && len(p.Open) > 0 {
		if err := m.firewall.Open(ctx, corefw.StackOwner(p.Name), p.Open); err != nil {
			return fail("firewall", err)
		}
	}
	applied := plan
	applied.Last = svc.Applied.Last
	if applied.Last != nil && applied.Last.TakenBack && otherImages(svc.Applied.Units, next) {
		// A person chose another image than the one that did not come up.
		last := *applied.Last
		last.TakenBack = false
		applied.Last = &last
	}
	if err := m.store.SetApplied(ctx, p.Name, applied); err != nil {
		return fail("record", err)
	}
	svc.Applied, svc.Pending, svc.State = applied, nil, Deployed
	m.keepRunning(ctx, p.Name, next)
	m.working(p.Name, false)
	return m.view(ctx, svc), nil
}

// startedAs reports whether an apply that did not finish may have started u's
// service from something else than u: its images were pulled, so its units can
// have been written and restarted, though what was applied is u's, or nothing.
// With no such apply, before is what was applied.
func startedAs(before Applied, u UnitFile, m Manifest) bool {
	was, ok := before.unit(u.Service)
	return ok && was.Digest != "" && !sameUnit(was, u, before.Manifest, m)
}

// sameUnit reports whether a service started from either unit is the same: the
// unit, its environment and the managed files it reads.
func sameUnit(old, now UnitFile, was, is Manifest) bool {
	return old.Body == now.Body && old.EnvSHA == now.EnvSHA && sameInputs(old, now, was, is)
}

// digestOf is the digest a service's image was last resolved to, "" for none:
// the one an apply that did not finish had pulled, or the applied one's. Each
// counts only for the same image. A plan is written before its images are
// pulled, so its units can name none; taken for what runs, every tag would be
// pulled again, and a service moved to whatever its tag points to now. And
// when the plan tried another image, going back is to the applied one.
func digestOf(applied, before Applied, service, image string) string {
	for _, a := range []Applied{before, applied} {
		if u, ok := a.unit(service); ok && u.Image == image && u.Digest != "" {
			return u.Digest
		}
	}
	return ""
}

// reason is the last part of a host error, which says what went wrong: "Error:
// …" of a tool, or the error itself.
func reason(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, "Error: "); i >= 0 {
		s = s[i+len("Error: "):]
	}
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160])
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// sameInputs reports whether the managed files a unit reads are the same in
// both manifests.
func sameInputs(old, now UnitFile, was, is Manifest) bool {
	if strings.Join(old.Inputs, "\x00") != strings.Join(now.Inputs, "\x00") {
		return false
	}
	for _, p := range now.Inputs {
		if !was.sameUnder(is, p) {
			return false
		}
	}
	return true
}

// keepRunning keeps the images units name by a digest: a plan's whose images
// were not pulled has none. One that can't be is said in the log.
func (m *Module) keepRunning(ctx context.Context, name string, units []UnitFile) {
	if len(units) == 0 {
		return
	}
	if err := m.keep(ctx, name, units); err != nil {
		m.log.Warn("services: the images a stack keeps are not those it runs", "stack", name, "err", err)
	}
}

// otherImages reports whether next names another image than was for a service.
func otherImages(was, next []UnitFile) bool {
	for _, u := range next {
		old, ok := Applied{Units: was}.unit(u.Service)
		if u.Kind == KindContainer && ok && old.Image != u.Image {
			return true
		}
	}
	return false
}

// pull is a deploy by its older name.
func (m *Module) pull(ctx context.Context, r Ref) (DeployView, error) {
	return m.deploy(ctx, DeployAsk{Ref: r})
}

// sealedFindings checks each sealed reference of name's definition: it must
// be stack/<name>/<key>, the key one its owner made for it. A good one is
// shown in the review by its name, never its value.
func (m *Module) sealedFindings(name string, st Stack) []Finding {
	var allowed []string
	if m.guard != nil && m.guard.Owns(name) {
		allowed = m.guard.Sealed(name)
	}
	var out []Finding
	for _, s := range st.Services {
		for _, e := range s.Environment {
			if e.Sealed == "" {
				continue
			}
			key, ok := strings.CutPrefix(e.Sealed, "stack/"+name+"/")
			if !ok || key == "" || strings.Contains(key, "/") || !slices.Contains(allowed, key) {
				out = append(out, Finding{ID: "sealed-not-allowed", Severity: Refused, Service: s.Name, Detail: short(e.Key + ": " + e.Sealed)})
				continue
			}
			out = append(out, Finding{ID: "sealed-reference", Severity: Warning, Service: s.Name, Detail: short(e.Key + " ← " + e.Sealed)})
		}
	}
	return out
}

// resolveSealed reads each sealed reference of a reviewed stack from the
// vault into its variable, which then reaches the container through the
// service's generated environment file (0400), as a value from .env does.
// The value is in no review, record or log.
func (m *Module) resolveSealed(ctx context.Context, st Stack) error {
	for i := range st.Services {
		env := st.Services[i].Environment
		for j := range env {
			if env[j].Sealed == "" {
				continue
			}
			if m.sealed == nil {
				return with(ErrSealed, env[j].Sealed)
			}
			v, err := m.sealed(ctx, env[j].Sealed)
			if err != nil {
				return with(ErrSealed, env[j].Sealed)
			}
			if len(v) == 0 || strings.ContainsAny(string(v), "\n\r\x00") {
				clear(v)
				return with(ErrSealed, env[j].Sealed+": not a value one line can hold")
			}
			env[j].Value, env[j].FromEnv = string(v), true
			clear(v)
		}
	}
	return nil
}
