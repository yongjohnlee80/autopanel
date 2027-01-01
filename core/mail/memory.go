package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// MORE MEMORY FOR THE MAIL SERVER — a server that runs with the limit an
// earlier AutoPanel gave it is given this one's, with the settings that keep
// it within it (provider's Memory, TuneStart and Tune). Its version stays and
// its mail is not touched, so nothing is copied or tried beside it:
//
//   - mail's ports are closed at the gate and the server is stopped;
//   - the settings it reads at its start are changed, its definition is
//     written and applied, and it is started;
//   - once it has answered, it is given the settings its API takes, and is
//     started again with all of them.
//
// A server that never answers is put back as it was. One that has answered
// and is ended before it has taken every setting keeps what it was given, and
// the step is offered again: its new limit is better than the one before.
//
// Nothing is asked of the server before the step begins: one that is ended
// again and again at its start answers seldom, and it is the one in need.
//
// It is a move as the store has it (Update, with Kind): the same locks, the
// same ports, the same hold on the stack, and a core that stops in it takes it
// up at its next start.
//
// Decision: docs/decisions/mail.md#the-mail-servers-memory

// kindMemory is Update.Kind of this step; a move to another version has "".
const kindMemory = "memory"

// Its steps, as the store has them, beside stepBack.
const (
	stepWait = "waiting"  // for a pass that runs; mail runs too
	stepRoom = "changing" // the server is stopped, or has not answered since
	stepTune = "setting"  // it runs with its new limit, and is given the rest
)

// How it ended, beside endBack.
const (
	endRoom   = "given more memory"
	endPartly = "settings missing" // the limit holds, and the API's settings were not taken
)

// SmallHost is the memory under which a host is small for mail: new mail is
// refused there, and mail that is there already is told so. Less than this is
// what a machine sold with 2 GB never shows.
const SmallHost = 7 << 28 // 1.75 GiB

var (
	answerTime = 4 * time.Minute // for one answer, of a server that may be ended several times
	tuneTime   = 3 * time.Minute // for its settings
	steadyTime = time.Minute     // one that has run as long is not being ended at its start
)

// form is a definition AutoPanel writes, or wrote: its image ("" for the
// product's), and whether it is the one from before the server had more memory.
type form struct {
	image   string
	earlier bool
}

// forms are all of them.
func (m *Module) forms() []form {
	var out []form
	for _, image := range m.images() {
		out = append(out, form{image, false}, form{image, true})
	}
	return out
}

// formOf is the form compose is, to the letter.
func (m *Module) formOf(compose []byte) (form, bool) {
	for _, f := range m.forms() {
		if bytes.Equal(compose, m.composeOf(f, "")) {
			return f, true
		}
	}
	return form{}, false
}

// steady reports whether the server runs, has not been ended lately, and
// answers, with AutoPanel's key or to refuse it.
func (m *Module) steady(ctx context.Context) bool {
	_, since, err := m.stacks.Up(ctx, Stack)
	if err != nil || since == 0 || m.now().Sub(time.Unix(since, 0)) < steadyTime {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = m.client().Domains(ctx)
	return err == nil || lostKey(err) || errors.Is(err, ErrLocked)
}

// untuned reports whether the server says that it lacks a setting of
// AutoPanel's. One that cannot be asked does not say so.
func (m *Module) untuned(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ok, err := m.client().Tuned(ctx)
	return err == nil && !ok
}

// offerMemory is mail.update.check's answer for the server whose definition
// is f.
func (m *Module) offerMemory(ctx context.Context, out *UpdateState, f form, last Update) error {
	to := m.composeOf(form{image: f.image}, "")
	rev, err := m.stacks.CheckDraft(ctx, Stack, to)
	if err != nil {
		return err
	}
	if refused(rev.Findings) {
		return ErrNotOurs
	}
	now, earlier := m.product.Memory()
	out.Available, out.Enough, out.Accept, out.Kind = true, true, rev.SHA256, kindMemory
	out.Memory, out.MemoryTo = now, now
	if f.earlier {
		out.Memory = earlier
	}
	out.Partly = !f.earlier
	if out.HostMemory, err = m.host.Memory(ctx); err != nil {
		return err
	}
	out.Small = out.HostMemory < SmallHost
	out.Plan = []string{
		"mail stops for about a minute. Others' servers keep what they have for it, and try again",
		"its settings for memory are changed, and it is started again",
		"if it does not come up, it is started as it was before",
	}
	return nil
}

// beginMemory admits the step: its record, for update to write.
func (m *Module) beginMemory(ctx context.Context, f form) (Update, error) {
	if stopped, err := m.stacks.Stopped(ctx, Stack); err != nil {
		return Update{}, err
	} else if stopped {
		return Update{}, with(ErrNotReady, "the mail stack is stopped: start it first")
	}
	return Update{Kind: kindMemory, Was: f.image, To: f.image, Earlier: f.earlier, Def: sumOf(m.composeOf(form{image: f.image}, ""))}, nil
}

// giveMemory takes an admitted step to its end, or leaves the store saying
// how far it came.
func (m *Module) giveMemory(ctx context.Context, u Update) {
	ctx, cancel := m.life(ctx)
	defer cancel()
	m.passMu.Lock() // a pass that runs is waited for
	defer m.passMu.Unlock()
	m.updating.Store(true)
	if err := m.shut(ctx, &u, stepRoom); err != nil {
		if errors.Is(err, services.ErrDeploying) { // nothing was written or closed
			err = fmt.Errorf("the mail stack is being deployed; try again when that has ended: %w", err)
		}
		if u.Step == stepWait {
			m.endUpdate(ctx, &u, endBack, err)
			return
		}
	}
	m.settleMemory(ctx, &u)
}

// settleMemory goes on with the step from where the store has it.
func (m *Module) settleMemory(ctx context.Context, u *Update) {
	if u.Step == stepRoom {
		err := m.moreMemory(ctx, u)
		if ctx.Err() != nil {
			return // this core ends, and its next start goes on
		}
		if err == nil {
			// The record of it may not outlive what it is of: the file of
			// settings is looked at by no later step.
			err = m.host.Settled(ctx)
		}
		if err == nil {
			err = m.putUpdate(ctx, u, stepTune, "", nil)
		}
		if err != nil {
			m.log.Error("mail: the mail server was not given more memory", "why", err)
			if err := m.putUpdate(ctx, u, stepBack, "", err); err != nil {
				m.log.Error("mail: the way back could not be written down; it is tried again", "err", err)
				return
			}
		}
	}
	switch u.Step {
	case stepTune:
		err := m.tuneServer(ctx)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			m.endUpdate(ctx, u, endPartly, err)
		default:
			u.Why = ""
			m.endUpdate(ctx, u, endRoom, nil)
		}
	case stepBack:
		if err := m.lessMemory(ctx, u); err != nil {
			m.log.Error("mail: the mail server before does not run yet; it is tried again", "err", err)
			return
		}
		m.endUpdate(ctx, u, endBack, nil)
	}
}

// moreMemory starts the server with its new limit and the settings of its
// start, and waits for one answer. Run again it does the same once more.
func (m *Module) moreMemory(ctx context.Context, u *Update) error {
	def, err := m.accepted(u) // before anything is touched
	if err != nil {
		return err
	}
	if err := m.stacks.Stop(ctx, Stack); err != nil {
		return fmt.Errorf("stopping mail: %w", err)
	}
	was, now, err := m.startFile(ctx, dataDir)
	if err != nil {
		return err
	}
	if now != nil {
		if u.File == nil { // as it was goes into the store before it is changed
			next := *u
			next.File = was
			if err := m.putUpdate(ctx, &next, stepRoom, "", nil); err != nil {
				return err
			}
			*u = next
		}
		if err := m.host.PutStartFile(ctx, dataDir, m.product.TuneFile(), now); err != nil {
			return fmt.Errorf("the settings of its start: %w", err)
		}
	}
	return m.runsAs(ctx, def, true)
}

// lessMemory is the way back: the settings and the definition before. The
// server is started and not waited for an answer of: it may be one that
// hardly gave any.
func (m *Module) lessMemory(ctx context.Context, u *Update) error {
	if err := m.stacks.Stop(ctx, Stack); err != nil {
		return err
	}
	if u.File != nil {
		if err := m.host.PutStartFile(ctx, dataDir, m.product.TuneFile(), u.File); err != nil {
			return err
		}
	}
	return m.runsAs(ctx, m.composeOf(form{u.Was, u.Earlier}, ""), false)
}

// runsAs has the stopped stack run as def says.
func (m *Module) runsAs(ctx context.Context, def []byte, answers bool) error {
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
	if err := m.stacks.Start(ctx, Stack); err != nil {
		return err
	}
	if !answers {
		return nil
	}
	return m.until(ctx, answerTime, func(ctx context.Context) error {
		if _, err := m.client().Domains(ctx); !errors.Is(err, ErrLocked) {
			if lostKey(err) { // it runs, and that is another's to repair
				return nil
			}
			return err
		}
		if _, since, err := m.stacks.Up(ctx, Stack); err != nil || since == 0 { // it cannot be asked until root opens the vault
			return errors.Join(err, errors.New("it does not run"))
		}
		return nil
	})
}

// tuneServer gives the server the settings its API takes, in whatever moment
// it answers, and starts it with them.
func (m *Module) tuneServer(ctx context.Context) error {
	err := m.until(ctx, tuneTime, func(ctx context.Context) error { return m.client().Tune(ctx) })
	if err != nil {
		return fmt.Errorf("the mail server did not take its other settings: %w", err)
	}
	// A server that is being ended starts again by itself, with them: that
	// this restart is not seen to end is no failure of the step.
	if _, err := m.restartWait(ctx); err != nil {
		m.log.Warn("mail: the restart with the new settings", "err", err)
	}
	return nil
}

// until tries do again and again for as long as limit, but not what another
// try would not change.
func (m *Module) until(ctx context.Context, limit time.Duration, do func(context.Context) error) error {
	own, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		err := do(own)
		if err == nil || lostKey(err) || errors.Is(err, ErrLocked) {
			return err
		}
		sleep(own, lookEvery)
		if own.Err() != nil {
			return err
		}
	}
}

// dataDir is the stack's folder in its user's home, as TrialDir is the copy's.
const dataDir = "stack"

// startFile reads the settings the server of the folder dir starts with, and
// answers them as they are and as they are to be; now is nil where there is
// nothing to change: no such file yet, or one that is not AutoPanel's to know.
func (m *Module) startFile(ctx context.Context, dir string) (was, now []byte, err error) {
	was, err = m.host.StartFile(ctx, dir, m.product.TuneFile())
	if err != nil || was == nil {
		return nil, nil, err
	}
	now, known := m.product.TuneStart(was)
	if !known {
		m.log.Warn("mail: the mail server's own file of settings is not one AutoPanel knows, and is left as it is", "file", m.product.TuneFile())
		return was, nil, nil
	}
	return was, now, nil
}

// tuneStart changes them, for a server that starts after it.
func (m *Module) tuneStart(ctx context.Context, dir string) error {
	was, now, err := m.startFile(ctx, dir)
	if err != nil || now == nil || bytes.Equal(was, now) {
		return err
	}
	return m.host.PutStartFile(ctx, dir, m.product.TuneFile(), now)
}

// memoryFindings is the host check of a server this AutoPanel gives more: a
// notice, and an alert once a step has ended without all of its settings.
func (m *Module) memoryFindings(f form, last Update) []Finding {
	now, earlier := m.product.Memory()
	switch {
	case f.earlier:
		return []Finding{{ID: "mail-memory", Detail: fmt.Sprintf("%d MiB → %d MiB", earlier>>20, now>>20)}}
	case last.Outcome == endPartly:
		return []Finding{{ID: "mail-memory-partly", Alert: true, Detail: last.Why}}
	}
	return nil
}
