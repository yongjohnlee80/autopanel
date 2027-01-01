package mail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// MOVING THE MAIL SERVER — to the image this AutoPanel pins, when an
// administrator says so. A newer server changes its data as it starts, so the
// data is copied first, and the newer one is tried on the copy:
//
//   - mail's ports are closed at the gate and the server is stopped. Mail that
//     others send meanwhile waits with them;
//   - its folder is copied, and the new server is started on the copy, on a
//     network with no way out: what waits to leave would otherwise leave, and
//     leave again from the old server if the move is taken back;
//   - it has to answer with AutoPanel's key, and to have the domains, the
//     accounts and the DKIM keys that the old one had;
//   - then the move is decided. The copy takes the folder's place, the folder
//     is kept beside it as it was, and the new server is started for use.
//
// Until it is decided the old server's own data is not touched, so taking the
// move back is starting the old server. After it there is no way back. The old
// server is never started on data the new one has opened.
//
// Each step is in the store before it is taken: a core that stops in a move
// takes it up at its next start (settleUpdate), and the stack, stopped, does
// not start by itself at a boot.
//
// Decision: docs/decisions/mail.md#the-mail-server-moves-by-a-reviewed-step

var (
	ErrUpdating   = errors.New("mail: the mail server is being moved to a newer version")
	ErrNoMove     = errors.New("mail: no move for the mail server this host runs")
	ErrNotLasting = errors.New("mail: the store can lose what it has answered for")
	ErrNoRoom     = errors.New("mail: the disk has no room for a copy of mail's data")
)

// The steps of a move, as the store has them.
const (
	stepPull  = "pulling" // the new image; mail still runs
	stepCopy  = "copying" // mail is stopped
	stepTry   = "trying"  // the new server runs on the copy
	stepMove  = "moving"  // decided: it goes forward from here, never back
	stepBack  = "going back"
	stepEnded = ""
)

// How a move ended.
const (
	endMoved = "updated"
	endBack  = "taken back"
)

// trialDir is the copy's folder, in the stack user's home, and KeptDir what
// the folder it replaced is kept as, until the next move.
const (
	TrialDir = "stack.next"
	KeptDir  = "stack.before"
)

// The times of a move. Variables so a test need not wait.
var (
	updateTime = 6 * time.Hour // all of it: a large mailbox is copied whole
	trialTime  = 30 * time.Minute
	trialBegin = time.Minute // until its process is there
	lookEvery  = 2 * time.Second
)

// Update is the record of a move.
type Update struct {
	Step    string `json:"step"`    // "" when it has ended
	Outcome string `json:"outcome"` // "updated" or "taken back"; "" while it has not ended
	Was     string `json:"was"`     // the image before
	To      string `json:"to"`
	At      int64  `json:"at"` // when Step or Outcome was written, Unix seconds
	Why     string `json:"why,omitempty"`
	// Def is the SHA-256 of the definition that was accepted and tried: the
	// move ends with it and no other, whatever AutoPanel takes it up.
	Def string `json:"def"`
	// Of a step that gives the server more memory (memory.go): Kind is "memory",
	// Earlier that the definition before is the earlier one, and File the
	// settings the server started with, when they were changed.
	Kind    string `json:"kind,omitempty"`
	Earlier bool   `json:"earlier,omitempty"`
	File    []byte `json:"file,omitempty"`
}

// holds reports whether the move has mail stopped, or is about to.
func (u Update) holds() bool { return u.Step != stepEnded && !u.before() }

// before reports whether the move was admitted and has changed nothing yet.
func (u Update) before() bool { return u.Step == stepPull || u.Step == stepWait }

// UpdateState is mail.update.check's answer.
type UpdateState struct {
	Runs      string `json:"runs"`   // the version this host runs; "" when it is none AutoPanel knows
	Pinned    string `json:"pinned"` // this AutoPanel's
	Available bool   `json:"available"`
	// Kind is "memory" when what is available gives the server more memory and
	// leaves its version: from Memory to MemoryTo bytes, on a host that has
	// HostMemory. Small says that this is little for it, and Partly that only
	// settings differ: not taken, or changed in the server since.
	Kind       string `json:"kind,omitempty"`
	Memory     int64  `json:"memory,omitempty"`
	MemoryTo   int64  `json:"memory_to,omitempty"`
	HostMemory int64  `json:"host_memory,omitempty"`
	Small      bool   `json:"small,omitempty"`
	Partly     bool   `json:"partly,omitempty"`
	// What a move would do, when one is available.
	Size   int64    `json:"size,omitempty"` // bytes to copy
	Free   int64    `json:"free,omitempty"`
	Enough bool     `json:"enough,omitempty"`
	Accept string   `json:"accept,omitempty"` // what mail.update is given
	Plan   []string `json:"plan,omitempty"`
	// The move that runs, or the last one.
	Step    string `json:"step,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Why     string `json:"why,omitempty"`
	At      int64  `json:"at,omitempty"`
	Kept    string `json:"kept,omitempty"` // the folder the data before the last move is kept in
}

// UpdateAsk is mail.update's param.
type UpdateAsk struct {
	Accept string `json:"accept"`
}

// images are the images AutoPanel has written a definition with.
func (m *Module) images() []string {
	out := []string{m.product.Image()}
	for image := range m.product.Moves() {
		out = append(out, image)
	}
	return out
}

// runsForm is the form of the stack's written definition. One that cannot be
// read, or names an image AutoPanel never wrote, is an error and no guess: a
// definition written in its place would move the server's own data to another
// version, untried and unasked.
func (m *Module) runsForm(ctx context.Context) (form, error) {
	def, err := m.host.Definition(ctx)
	if err != nil {
		return form{}, fmt.Errorf("reading the mail stack's definition: %w", err)
	}
	// The one service's own image, as the services module reads it: not a
	// digest that stands anywhere in the text.
	if st, _ := services.Parse(def, nil); len(st.Services) == 1 && slices.Contains(m.images(), st.Services[0].Image) {
		_, earlier := m.product.Memory()
		return form{st.Services[0].Image, st.Services[0].MemLimit == earlier}, nil
	}
	return form{}, with(ErrNotOurs, "it names an image that is none of AutoPanel's")
}

func sumOf(def []byte) string {
	s := sha256.Sum256(def)
	return hex.EncodeToString(s[:])
}

// accepted is the definition u was accepted with. An AutoPanel that writes it
// differently, or does not know its image, does not end the move.
func (m *Module) accepted(u *Update) ([]byte, error) {
	if slices.Contains(m.images(), u.To) {
		// The earlier one too: a move that the AutoPanel before this one began
		// ends with what it was begun with.
		for _, earlier := range []bool{false, true} {
			if def := m.composeOf(form{u.To, earlier}, ""); sumOf(def) == u.Def {
				return def, nil
			}
		}
	}
	return nil, errors.New("this AutoPanel is another than the one the move was begun with, and does not write the definition that was accepted: install that one again, and it ends the move")
}

// trialOf is the definition image is tried with: without mail's ports, and
// with the management API at a port of its own. What the gate still holds, a
// program of this host, or a change that was admitted before the move, then
// reaches nothing of a server whose data may be thrown away.
func (m *Module) trialOf(image string) []byte {
	return m.product.Compose(provider.Stack{Name: Stack, Manage: TrialPort, Image: image})
}

// setDoors has the gate's mail ports as the store says: open unless a move
// holds mail. A store that cannot say changes nothing, and they start closed.
// The record is read and followed under the lock a move closes them under, so
// what was read before the move began is never followed after.
func (m *Module) setDoors(ctx context.Context) {
	m.doorMu.Lock()
	defer m.doorMu.Unlock()
	if u, err := m.lastUpdate(ctx); err != nil {
		m.log.Error("mail: reading the mail server's move; mail's ports stay as they are", "err", err)
	} else {
		m.streams(!u.holds())
	}
}

// shut writes that the move holds mail, and closes its ports. While a deploy of
// the stack is under way it does neither: the deploy has the stack, and mail
// would be closed for as long as it takes.
func (m *Module) shut(ctx context.Context, u *Update, step string) error {
	return m.stacks.Reserve(ctx, Stack, func() error {
		m.doorMu.Lock()
		defer m.doorMu.Unlock()
		err := m.putUpdate(ctx, u, step, "", nil)
		m.streams(false)
		return err
	})
}

func (m *Module) lastUpdate(ctx context.Context) (u Update, err error) {
	raw, err := m.store.Updating(ctx)
	if err != nil || raw == "" {
		return u, err
	}
	return u, json.Unmarshal([]byte(raw), &u)
}

// putUpdate writes the step a move takes next, before it is taken.
func (m *Module) putUpdate(ctx context.Context, u *Update, step, outcome string, why error) error {
	next := *u
	next.Step, next.Outcome, next.At = step, outcome, m.now().Unix()
	if why != nil {
		next.Why = oneLine(why.Error())
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := m.store.SetUpdating(ctx, string(raw)); err != nil {
		return err
	}
	*u = next
	return nil
}

// room is what a copy of size needs free: itself, and some for the new server
// to work in.
func room(size int64) int64 { return size + size/10 + 256<<20 }

func (m *Module) updateCheck(ctx context.Context, _ struct{}) (UpdateState, error) {
	if _, ok, err := m.store.State(ctx); err != nil {
		return UpdateState{}, err
	} else if !ok {
		return UpdateState{}, ErrNotSetUp
	}
	last, err := m.lastUpdate(ctx)
	if err != nil {
		return UpdateState{}, err
	}
	out := UpdateState{Pinned: m.product.Version(), Step: last.Step, Outcome: last.Outcome, Why: last.Why, At: last.At}
	if last.Outcome == endMoved {
		out.Kept = KeptDir
	}
	def, err := m.host.Definition(ctx)
	if err != nil {
		return UpdateState{}, err
	}
	runs, ours := m.formOf(def)
	if !ours {
		return out, nil
	}
	older := runs.image != m.product.Image()
	if out.Runs = m.product.Version(); older {
		out.Runs = m.product.Moves()[runs.image]
	}
	if last.Step != stepEnded {
		return out, nil
	}
	// An older server that is ended again and again cannot be asked what it
	// has, which a move begins with: it is given memory first, and moved once
	// it runs. One that was given it is not offered it again: what it has not
	// done yet by itself, the same once more does not help.
	lacks := runs.earlier || last.Outcome == endPartly
	if older && lacks && !m.steady(ctx) || !older && (lacks || m.untuned(ctx)) {
		return out, m.offerMemory(ctx, &out, runs, last)
	}
	if !older {
		return out, nil
	}
	rev, err := m.stacks.CheckDraft(ctx, Stack, m.compose())
	if err != nil {
		return UpdateState{}, err
	}
	if refused(rev.Findings) {
		return UpdateState{}, ErrNotOurs
	}
	if out.Size, out.Free, err = m.host.DataSize(ctx); err != nil {
		return UpdateState{}, err
	}
	out.Available, out.Accept, out.Enough = true, rev.SHA256, out.Free >= room(out.Size)
	out.Plan = []string{
		"the mail server " + m.product.Version() + " is pulled; mail still runs",
		"mail stops: nothing is taken in or sent from here. Others' servers keep what they have for it, and try again",
		"mail's data is copied, which takes as long as its size asks for",
		m.product.Version() + " is tried on the copy, with no way in or out, and has to have every domain, account and key",
		"it is used from then on, and " + out.Runs + " and its data cannot be gone back to. The data before is kept beside it until the next move",
		"if the trial fails, " + out.Runs + " is started again on its own data, which was not touched",
	}
	return out, nil
}

// Moving is mail.update's answer.
type Moving struct {
	Step string `json:"step"`
}

// update is mail.update: admitted here, done by the core in its own time. The
// call that asked may end; the move and its way back do not end with it.
func (m *Module) update(ctx context.Context, p UpdateAsk) (Moving, error) {
	if !m.pendMu.TryLock() { // a set-up, a removal or another move
		return Moving{}, ErrUpdating
	}
	m.setupMu.Lock()
	handed := false
	defer func() {
		if !handed {
			m.setupMu.Unlock()
			m.pendMu.Unlock()
		}
	}()
	st, err := m.updateCheck(ctx, struct{}{})
	switch {
	case err != nil:
		return Moving{}, err
	case st.Step != stepEnded:
		return Moving{}, ErrUpdating
	case !st.Available:
		return Moving{}, ErrNoMove
	case !st.Enough:
		return Moving{}, with(ErrNoRoom, fmt.Sprintf("%d MiB are free and %d are needed", st.Free>>20, room(st.Size)>>20))
	case p.Accept == "" || p.Accept != st.Accept:
		return Moving{}, ErrChanged
	}
	if boot, _, err := m.store.State(ctx); err != nil {
		return Moving{}, err
	} else if boot.Bootstrapped == 0 {
		return Moving{}, ErrNotReady
	}
	if err := m.store.Lasting(ctx); err != nil {
		return Moving{}, errors.Join(ErrNotLasting, err)
	}
	def, err := m.host.Definition(ctx)
	if err != nil {
		return Moving{}, err
	}
	was, ours := m.formOf(def)
	if !ours {
		return Moving{}, ErrChanged
	}
	u := Update{Was: was.image, To: m.product.Image(), Def: sumOf(m.compose())}
	var had []string
	if st.Kind == kindMemory {
		// The last of its settings go through the API, with the sealed key.
		if _, err := m.vault.Get(ctx, sealedKey); errors.Is(err, ErrLocked) {
			return Moving{}, err
		}
		if u, err = m.beginMemory(ctx, was); err != nil {
			return Moving{}, err
		}
	} else if had, err = holds(ctx, m.client()); err != nil {
		return Moving{}, serverErr(err)
	}
	first := stepPull
	if u.Kind == kindMemory {
		first = stepWait
	}
	if err := m.putUpdate(ctx, &u, first, "", nil); err != nil {
		return Moving{}, err
	}
	// The two locks go with the move: a removal, a set-up and a repair wait
	// for its end.
	handed = true
	own := audit.WithActor(context.WithoutCancel(ctx), audit.Actor(ctx))
	m.movers.Add(1)
	go func() {
		defer m.movers.Done()
		defer m.pendMu.Unlock()
		defer m.setupMu.Unlock()
		if u.Kind == kindMemory {
			m.giveMemory(own, u)
		} else {
			m.move(own, u, had)
		}
	}()
	return Moving{Step: u.Step}, nil
}

// life is a move's context: it ends with the core, or when a move has taken
// longer than any should.
func (m *Module) life(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, updateTime)
	ending := m.ending.Load()
	if ending == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(*ending, cancel)
	return ctx, func() { stop(); cancel() }
}

// move takes an admitted move to its end, or leaves the store saying how far
// it came.
func (m *Module) move(ctx context.Context, u Update, had []string) {
	ctx, cancel := m.life(ctx)
	defer cancel()
	if err := m.stacks.PullImage(ctx, Stack, u.To); err != nil {
		// Nothing was changed, so there is nothing to put back.
		m.endUpdate(ctx, &u, endBack, fmt.Errorf("the new version could not be pulled: %w", err))
		return
	}
	m.passMu.Lock() // a pass that runs is waited for
	defer m.passMu.Unlock()
	m.updating.Store(true)
	why := m.try(ctx, &u, had)
	if errors.Is(why, services.ErrDeploying) && u.Step == stepPull {
		// Nothing was written or closed, and mail runs: nothing to put back.
		m.endUpdate(ctx, &u, endBack, fmt.Errorf("the mail stack is being deployed; try again when that has ended: %w", why))
		return
	}
	if why == nil {
		why = m.host.Settled(ctx)
	}
	if why == nil {
		why = m.store.Lasting(ctx) // it may have been changed since
	}
	if why == nil {
		if why = m.putUpdate(ctx, &u, stepMove, "", nil); why != nil {
			// The answer was lost, and the decision perhaps was not. The store
			// says which, and until it does mail stays as it is: the loop asks
			// it again.
			asked, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			now, err := m.lastUpdate(asked)
			done()
			if err != nil {
				m.log.Error("mail: whether the mail server's move was decided is not known yet", "err", errors.Join(why, err))
				return
			}
			u = now
		}
	}
	if u.Step == stepMove {
		m.forward(ctx, &u)
		return
	}
	m.log.Error("mail: the mail server was not moved", "why", why)
	m.goBack(ctx, &u, why)
}

// try stops mail, copies its data, and has the new server answer on the copy.
func (m *Module) try(ctx context.Context, u *Update, had []string) error {
	if err := m.shut(ctx, u, stepCopy); err != nil {
		return err
	}
	if err := m.stacks.Stop(ctx, Stack); err != nil {
		return fmt.Errorf("stopping mail: %w", err)
	}
	if err := m.host.CopyData(ctx); err != nil {
		return fmt.Errorf("copying mail's data: %w", err)
	}
	if err := m.tuneStart(ctx, TrialDir); err != nil {
		return fmt.Errorf("the settings of its start: %w", err)
	}
	if err := m.putUpdate(ctx, u, stepTry, "", nil); err != nil {
		return err
	}
	// The rule that keeps the trial's port root's: this may be the first start
	// of an AutoPanel that has one.
	uid, err := m.host.StackUID(ctx)
	if err != nil {
		return err
	}
	if _, err := m.host.EnsureLoopback(ctx, uid); err != nil {
		return fmt.Errorf("the loopback rule: %w", err)
	}
	if err := m.stacks.TrialStart(ctx, Stack, m.trialOf(u.To), TrialDir); err != nil {
		return fmt.Errorf("starting the new version: %w", err)
	}
	has, err := m.trialHolds(ctx, m.trialOf(u.To))
	if err != nil {
		return err
	}
	if missing := lacking(had, has); len(missing) > 0 {
		return fmt.Errorf("the new version lacks %s", strings.Join(missing[:min(3, len(missing))], ", "))
	}
	// Its settings for memory are in the copy, and so in use from its first
	// start as the mail server.
	if err := m.until(ctx, restartTimeout, func(ctx context.Context) error { return m.clientAt(m.trialBase).Tune(ctx) }); err != nil {
		return fmt.Errorf("the new version's settings for memory: %w", err)
	}
	if err := m.stacks.TrialStop(ctx, Stack, m.trialOf(u.To), TrialDir); err != nil {
		return fmt.Errorf("stopping the trial: %w", err)
	}
	return nil
}

// trialHolds waits until the trial answers, and answers what it holds. A
// trial that has ended is not waited for.
func (m *Module) trialHolds(ctx context.Context, trial []byte) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, trialTime)
	defer cancel()
	var last error
	began, ran := time.Now(), false
	for {
		up, failed, err := m.stacks.TrialRuns(ctx, Stack, trial, TrialDir)
		switch {
		case err != nil:
			last = err
		case failed, ran && !up:
			return nil, errors.New("the new version ended by itself")
		case !up && time.Since(began) > trialBegin:
			return nil, errors.New("the new version was not started")
		case up:
			ran = true
			has, err := holds(ctx, m.clientAt(m.trialBase))
			if err == nil {
				return has, nil
			}
			if last = err; lostKey(err) {
				return nil, fmt.Errorf("the new version refuses AutoPanel's key: %w", err)
			}
		}
		sleep(ctx, lookEvery)
		if ctx.Err() != nil {
			return nil, fmt.Errorf("the new version did not answer: %w", errors.Join(last, ctx.Err()))
		}
	}
}

// holds is what c's mail server has, a line for each thing: its domains, its
// accounts with their aliases, and its DKIM keys.
func holds(ctx context.Context, c provider.Server) ([]string, error) {
	ds, err := c.Domains(ctx)
	if err != nil {
		return nil, err
	}
	name := map[string]string{}
	var out []string
	for _, d := range ds {
		name[d.ID] = d.Name
		out = append(out, "the domain "+d.Name)
	}
	as, err := c.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		out = append(out, "the account "+a.Address)
		for _, l := range a.Aliases {
			out = append(out, "the alias "+l.Local+"@"+name[l.DomainID]+" of "+a.Address)
		}
	}
	ks, err := c.DKIMKeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range ks {
		out = append(out, "the key "+k.Selector+" of "+name[k.DomainID])
	}
	return out, nil
}

func lacking(had, has []string) (missing []string) {
	for _, h := range had {
		if !slices.Contains(has, h) {
			missing = append(missing, h)
		}
	}
	return missing
}

// forward ends a move that was decided: the copy in the folder's place, the
// new definition, the server started and answering. Each part is done once
// however often this is run; what fails is tried again by the loop.
func (m *Module) forward(ctx context.Context, u *Update) {
	err := func() error {
		def, err := m.accepted(u) // before anything is touched
		if err != nil {
			return err
		}
		if err := m.stacks.TrialStop(ctx, Stack, m.trialOf(u.To), TrialDir); err != nil {
			return err
		}
		if err := m.stacks.Stop(ctx, Stack); err != nil {
			return err
		}
		if err := m.host.SwapData(ctx); err != nil {
			return fmt.Errorf("putting the copy in its place: %w", err)
		}
		if err := m.host.WriteDefinition(ctx, def); err != nil {
			return err
		}
		r, err := m.stacks.Check(ctx, Stack)
		if err != nil {
			return err
		}
		if err := m.stacks.Apply(ctx, Stack, r.SHA256); err != nil {
			return err
		}
		return m.startAndAnswer(ctx)
	}()
	if err != nil {
		m.log.Error("mail: the mail server was moved and does not run yet; it is tried again", "err", err)
		_ = m.putUpdate(ctx, u, stepMove, "", err)
		return
	}
	u.Why = ""
	m.endUpdate(ctx, u, endMoved, nil)
}

// goBack starts the old server on its own data, which nothing has touched.
func (m *Module) goBack(ctx context.Context, u *Update, why error) {
	// The move's time may be spent, and the way back is not to be.
	ctx, cancel := m.life(context.WithoutCancel(ctx))
	defer cancel()
	if err := m.putUpdate(ctx, u, stepBack, "", why); err != nil {
		m.log.Error("mail: the way back could not be written down; it is tried again", "err", err)
		return
	}
	err := func() error {
		if err := m.stacks.TrialStop(ctx, Stack, m.trialOf(u.To), TrialDir); err != nil {
			return err
		}
		if err := m.host.DropCopy(ctx); err != nil {
			return err
		}
		return m.startAndAnswer(ctx)
	}()
	if err != nil {
		m.log.Error("mail: the mail server before does not run yet; it is tried again", "err", err)
		return
	}
	m.endUpdate(ctx, u, endBack, nil)
}

// startAndAnswer starts the stack and waits until it answers with the key.
func (m *Module) startAndAnswer(ctx context.Context) error {
	before := m.now().Unix()
	if err := m.stacks.Start(ctx, Stack); err != nil {
		return err
	}
	// One that runs already was started by an earlier try.
	if _, since, err := m.stacks.Up(ctx, Stack); err != nil || since == 0 {
		if err := m.waitUp(ctx, before); err != nil {
			return err
		}
	}
	deadline := m.now().Add(restartTimeout)
	for {
		_, err := m.client().Domains(ctx)
		if err == nil || errors.Is(err, ErrLocked) { // a locked vault: root's to open, and no fault of the server's
			return nil
		}
		if ctx.Err() != nil || lostKey(err) || m.now().After(deadline) {
			return err
		}
		sleep(ctx, lookEvery)
	}
}

// endUpdate writes a move's end, once what it did is on the host's disks. An
// end the store did not take is no end: the loop works from the step that is
// written.
func (m *Module) endUpdate(ctx context.Context, u *Update, outcome string, why error) {
	err := m.host.Settled(ctx)
	if err == nil {
		err = m.putUpdate(ctx, u, stepEnded, outcome, why)
	}
	if err != nil {
		m.log.Error("mail: the end of the mail server's move could not be written", "outcome", outcome, "err", err)
		return
	}
	m.updating.Store(false)
	m.log.Info("mail: the mail server's move has ended", "outcome", outcome, "why", u.Why)
	select { // the loop opens the ports, and a pass reads what the server needs published
	case m.sync.kick <- struct{}{}:
	default:
	}
}

// settleUpdate takes up a move that a stopped core left, or a step that
// failed, and reports whether mail is to be used: false while a move is not
// at its end.
func (m *Module) settleUpdate(ctx context.Context) bool {
	u, err := m.lastUpdate(ctx)
	if err != nil {
		m.log.Error("mail: reading the mail server's move", "err", err)
		return false
	}
	if u.Step == stepEnded {
		m.updating.Store(false)
		return true
	}
	if !m.pendMu.TryLock() {
		return u.before() // the move that holds it is at work
	}
	defer m.pendMu.Unlock()
	m.setupMu.Lock()
	defer m.setupMu.Unlock()
	if u, err = m.lastUpdate(ctx); err != nil || u.Step == stepEnded { // it ended meanwhile
		return err == nil
	}
	ctx, cancel := m.life(ctx)
	defer cancel()
	if u.Kind == kindMemory && !u.before() {
		m.updating.Store(true)
		m.settleMemory(ctx, &u)
		return u.Step == stepEnded
	}
	switch u.Step {
	case stepPull, stepWait: // nothing was changed
		m.endUpdate(ctx, &u, endBack, errors.New("AutoPanel stopped before anything was changed"))
	case stepMove:
		m.updating.Store(true)
		m.forward(ctx, &u)
	default:
		m.updating.Store(true)
		why := errors.New("AutoPanel stopped while the new version was being tried")
		if u.Step == stepBack {
			why = nil // it is written already
		}
		m.goBack(ctx, &u, why)
	}
	return u.Step == stepEnded
}

// Standing is the mail server's part of sys.update.get.
type Standing struct {
	Runs   string `json:"runs"`             // "" when its definition is none of AutoPanel's, or cannot be read
	Pinned string `json:"pinned"`           // what this AutoPanel has
	Offer  string `json:"offer"`            // what mail.update has for it: "version", "memory" or ""
	Step   string `json:"step,omitempty"`   // of a move or a change of memory that runs
	Unread bool   `json:"unread,omitempty"` // it cannot be told whether mail is set up: nothing else is said
}

// What mail.update has for the server, beside kindMemory.
const offerVersion = "version"

// Standing is how the mail server stands beside this AutoPanel, as the store
// and the definition say it; nil when mail is not set up. The server is not
// asked: mail.update.check does that, and may offer the memory first to an
// older one that hardly runs. What could not be read is in the answer, and
// err says why, for the log.
func (m *Module) Standing(ctx context.Context) (*Standing, error) {
	if _, ok, err := m.store.State(ctx); err != nil {
		return &Standing{Unread: true}, err
	} else if !ok {
		return nil, nil
	}
	out := &Standing{Pinned: m.product.Version()}
	last, err := m.lastUpdate(ctx)
	if err != nil {
		return out, err
	}
	out.Step = last.Step
	def, err := m.host.Definition(ctx)
	if err != nil {
		return out, err
	}
	runs, ours := m.formOf(def)
	if !ours {
		return out, nil
	}
	older := runs.image != m.product.Image()
	if out.Runs = out.Pinned; older {
		out.Runs = m.product.Moves()[runs.image]
	}
	switch {
	case last.Step != stepEnded:
	case older:
		out.Offer = offerVersion
	case runs.earlier || last.Outcome == endPartly:
		out.Offer = kindMemory
	}
	return out, nil
}

// updateFindings are the host checks of a move.
func (m *Module) updateFindings(ctx context.Context) []Finding {
	u, err := m.lastUpdate(ctx)
	if err != nil {
		return nil
	}
	if u.Step != stepEnded && u.Why != "" {
		return []Finding{{ID: "mail-update-stuck", Alert: true, Detail: u.Step + ": " + u.Why}}
	}
	def, err := m.host.Definition(ctx)
	if err != nil {
		return nil
	}
	runs, ours := m.formOf(def)
	switch {
	case !ours || u.Step != stepEnded:
		return nil
	case runs.image != m.product.Image():
		return []Finding{{ID: "mail-update", Alert: true, Detail: m.product.Moves()[runs.image] + " → " + m.product.Version()}}
	}
	return m.memoryFindings(runs, u)
}
