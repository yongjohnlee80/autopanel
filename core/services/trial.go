package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// A TRIAL — another definition of a stack, run beside the one that is applied
// and instead of it, for the stack's owner to look at before it is used: the
// same user and the same options, on a copy of the stack's data and on a
// network that has no way out. It is not in the stack's record, a boot does
// not start it, and it is tried once: when it ends it is not started again.
//
// Decision: docs/decisions/mail.md#the-mail-server-moves-by-a-reviewed-step

var errNoTrial = errors.New("services: only a stack AutoPanel owns is tried beside itself")

// trialName is what a trial's units, containers and network are named for. No
// stack has it: a stack's name holds no underscore.
func trialName(name string) string { return name + "_trial" }

// trialUnits are compose's units as a trial: dir, in the stack user's home, is
// where its data is, in place of the stack's own folder.
func trialUnits(name string, compose []byte, dir string) ([]UnitFile, error) {
	st, fs := Parse(compose, nil)
	for _, f := range fs {
		if f.Severity == Refused {
			return nil, with(ErrRefused, f.Detail)
		}
	}
	us, generated := units(trialName(name), st, nil)
	if len(generated) > 0 {
		return nil, fmt.Errorf("%w: its services have generated environments", ErrRefused)
	}
	for i := range us {
		b := us[i].Body
		switch us[i].Kind {
		case KindNetwork:
			b += "Internal=true\n" // the last section is [Network]
		case KindContainer:
			b = strings.ReplaceAll(withoutInstall(b), "Volume=%h/stack/", "Volume=%h/"+dir+"/")
			b = strings.Replace(b, "\nRestart=always\n", "\nRestart=no\n", 1)
		default:
			return nil, fmt.Errorf("%w: a named volume is not copied", ErrRefused)
		}
		us[i].Body = b
	}
	return us, nil
}

// TrialStart starts compose as a trial of the stack name, which must be
// stopped: they publish the same ports.
func (m *Module) TrialStart(ctx context.Context, name string, compose []byte, dir string) error {
	if m.guard == nil || !m.guard.Owns(name) {
		return errNoTrial
	}
	defer m.lock(name)()
	us, err := trialUnits(name, compose, dir)
	if err != nil {
		return err
	}
	if err := m.host.Install(ctx, Unit{Name: name, Files: unitFiles(us, nil)}); err != nil {
		return fmt.Errorf("services: writing the units of a trial of %s: %w", name, err)
	}
	return m.host.Restart(ctx, name, containersOf(us))
}

// TrialRuns reports whether a trial's every container runs; failed, that one
// of them has ended badly or could not be started. Neither is one that is
// still to start, or that has ended well: systemd says the same of both.
func (m *Module) TrialRuns(ctx context.Context, name string, compose []byte, dir string) (up, failed bool, err error) {
	us, err := trialUnits(name, compose, dir)
	if err != nil {
		return false, false, err
	}
	names := containersOf(us)
	rs, err := m.host.Running(ctx, name, names)
	if err != nil {
		return false, false, err
	}
	up = true
	for _, n := range names {
		a := rs[n].Active
		up = up && a == "active"
		failed = failed || a == "failed"
	}
	return up, failed, nil
}

// TrialStop ends a trial and forgets its units. One that was never started,
// or is gone, is no error.
func (m *Module) TrialStop(ctx context.Context, name string, compose []byte, dir string) error {
	if m.guard == nil || !m.guard.Owns(name) {
		return errNoTrial
	}
	defer m.lock(name)()
	us, err := trialUnits(name, compose, dir)
	if err != nil {
		return err
	}
	if err := m.host.Stop(ctx, name, containersOf(us)); err != nil {
		return err
	}
	paths := make([]string, len(us))
	for i, u := range us {
		paths[i] = u.Path
	}
	return m.host.DeleteUnits(ctx, name, paths)
}

func containersOf(us []UnitFile) []string {
	var out []string
	for _, u := range us {
		if u.Kind == KindContainer {
			out = append(out, u.systemdName())
		}
	}
	return out
}

// Stop is services.stop of a whole stack, for its owner: it stays stopped
// across a boot, until Start.
func (m *Module) Stop(ctx context.Context, name string) error {
	_, err := m.stop(asOwner(ctx), Ref{Name: name})
	return err
}

// Start is services.start of a whole stack, for its owner.
func (m *Module) Start(ctx context.Context, name string) error {
	_, err := m.start(asOwner(ctx), Ref{Name: name})
	return err
}

// Stopped reports whether any service of a stack is kept stopped, for its
// owner: one that was ended, and is started again, is not.
func (m *Module) Stopped(ctx context.Context, name string) (bool, error) {
	svc, err := m.known(ctx, name)
	return len(svc.Stopped) > 0, err
}

// Reserve runs hold under the stack's lock, and only when no deploy of it is
// under way: hold writes down that the owner holds the stack. A deploy is then
// either admitted before, and hold is not run, or asks Held and is refused. So
// an owner that has reserved a stack meets no deploy in it.
func (m *Module) Reserve(ctx context.Context, name string, hold func() error) error {
	defer m.lock(name)()
	svc, err := m.known(ctx, name)
	if err != nil {
		return err
	}
	if err := m.free(svc); err != nil {
		return err
	}
	return hold()
}

// PullImage has the stack's user hold ref, which names its image by digest.
func (m *Module) PullImage(ctx context.Context, name, ref string) error {
	repo, pick := ImageRef(ref)
	if !strings.HasPrefix(pick, "@") {
		return fmt.Errorf("%w: an image is pulled ahead by its digest alone", ErrRefused)
	}
	if has, err := m.host.HasImage(ctx, name, repo+pick); err != nil || has {
		return err
	}
	_, err := m.pullImage(ctx, name, ref)
	return err
}
