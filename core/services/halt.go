package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// HALTS — a stack stopped for a moment by AutoPanel itself, for the copy of a
// backup, and started again. It isn't a person's stop: it is not remembered,
// so a boot in the middle brings the stack up, and what a person stopped is
// neither stopped again nor started.
//
// Decision: docs/decisions/backups.md

// Halts is what a backup asks of the stacks.
type Halts struct{ m *Module }

// Halts is m's.
func (m *Module) Halts() Halts { return Halts{m} }

// Names are the stacks that an apply has finished for, by name.
func (h Halts) Names(ctx context.Context) ([]string, error) {
	all, err := h.m.store.All(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range all {
		if !s.Legacy && s.State != Removing && len(s.Applied.Units) > 0 {
			out = append(out, s.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Hold keeps an apply, a deploy and a person's stop or start from the stack
// until release. What is going on is waited for, no longer than ctx: an apply,
// a deploy, the mail server's move. A deploy that waits for a person does not
// hold it up, for it may wait for days.
func (h Halts) Hold(ctx context.Context, name string) (release func(), err error) {
	for {
		release, err := h.m.lockWithin(ctx, name)
		if err != nil {
			return nil, err
		}
		switch err := h.going(ctx, name); {
		case err == nil:
			return release, nil
		case !errors.Is(err, errGoing):
			release()
			return nil, err
		}
		release()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %s", errGoing, name)
		case <-time.After(h.m.pace.look):
		}
	}
}

var errGoing = errors.New("services: something is being done to the stack")

// going is errGoing while something holds the stack beside the lock.
func (h Halts) going(ctx context.Context, name string) error {
	if h.m.held(ctx, name) != nil {
		return errGoing
	}
	s, err := h.m.store.Get(ctx, name)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil // Wanted says so
	case err != nil:
		return err
	case s.Deploying != nil && s.Deploying.Why == "":
		return errGoing
	}
	return nil
}

// lockWithin is lock, given up when ctx ends.
func (m *Module) lockWithin(ctx context.Context, name string) (release func(), err error) {
	got := make(chan func(), 1)
	go func() { got <- m.lock(name) }()
	select {
	case release := <-got:
		return release, nil
	case <-ctx.Done():
		go func() { (<-got)() }() // had when nobody waits for it any more
		return nil, fmt.Errorf("%w: %s", errGoing, name)
	}
}

// Wanted are the stack's services less those a person stopped, up or not at
// this moment; false for a stack that is there no more.
func (h Halts) Wanted(ctx context.Context, name string) (out []string, there bool, err error) {
	s, err := h.m.store.Get(ctx, name)
	if errors.Is(err, ErrNotFound) || err == nil && s.State == Removing {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, u := range s.Applied.Units {
		if u.Kind == KindContainer && !slices.Contains(s.Stopped, u.Service) {
			out = append(out, u.Service)
		}
	}
	return out, true, nil
}

// Stop stops them, and answers once they are down.
func (h Halts) Stop(ctx context.Context, name string, names []string) error {
	units, err := h.units(ctx, name, names)
	if err != nil || len(units) == 0 {
		return err
	}
	return h.m.host.Stop(ctx, name, units)
}

// Identity is the stack's own id, which no other stack ever has, and a hash of
// the definition that is applied with it: its files, its units, and its data.
// Both are "" for a stack that is not there.
func (h Halts) Identity(ctx context.Context, name string) (id, definition string, err error) {
	s, err := h.m.store.Get(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return s.ID, s.Definition(), nil
}

// Definition is a hash of the stack's id and of the definition that is applied.
func (s Service) Definition() string {
	b, _ := json.Marshal(struct { // plain values: it never fails
		ID    string
		Files string
		Units []UnitFile
		Data  []string
	}{s.ID, s.Applied.Manifest.SHA256, s.Applied.Units, s.Applied.Data})
	return hash(b)
}

// Park keeps a boot of the host from starting the stack, until Unpark. It is not
// what a person stopped: that stays as it is remembered.
func (h Halts) Park(ctx context.Context, name string) error { return h.write(ctx, name, true) }

// Unpark has a boot start again what a person did not stop.
func (h Halts) Unpark(ctx context.Context, name string) error { return h.write(ctx, name, false) }

func (h Halts) write(ctx context.Context, name string, parked bool) error {
	s, err := h.m.store.Get(ctx, name)
	if err != nil {
		return err
	}
	stopped := s.Stopped
	if parked {
		stopped = containers(s.Applied.Units)
	}
	return h.m.host.Install(ctx, Unit{Name: name, Files: unitFiles(s.Applied.Units, stopped)})
}

// containers are the services of units.
func containers(units []UnitFile) (out []string) {
	for _, u := range units {
		if u.Kind == KindContainer {
			out = append(out, u.Service)
		}
	}
	return out
}

// Seen is each service's state: "active" when it is up and nothing of it is
// still to be done, and otherwise what systemd calls it.
func (h Halts) Seen(ctx context.Context, name string, names []string) (map[string]string, error) {
	s, err := h.m.store.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	units, err := h.units(ctx, name, names)
	if err != nil {
		return nil, err
	}
	run, err := h.m.host.Running(ctx, name, units)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, u := range s.Applied.Units {
		if r, is := run[u.systemdName()]; is && u.Kind == KindContainer && slices.Contains(names, u.Service) {
			if out[u.Service] = r.Active; r.Queued {
				out[u.Service] = "activating"
			}
		}
	}
	return out, nil
}

// Start has them started, and does not wait for them.
func (h Halts) Start(ctx context.Context, name string, names []string) error {
	units, err := h.units(ctx, name, names)
	if err != nil || len(units) == 0 {
		return err
	}
	return h.m.host.Start(ctx, name, units)
}

// Await answers once every one is up: seen so twice, a look apart, for one that
// ends at once is up for a moment.
func (h Halts) Await(ctx context.Context, name string, names []string) error {
	units, err := h.units(ctx, name, names)
	if err != nil || len(units) == 0 {
		return err
	}
	for seen := 0; ; {
		run, err := h.m.host.Running(ctx, name, units)
		if err != nil {
			return err
		}
		down := slices.DeleteFunc(slices.Clone(units), func(u string) bool { return run[u].Active == "active" && !run[u].Queued })
		if seen++; len(down) > 0 {
			seen = 0
		}
		if seen == 2 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("services: not up again: %v", down)
		case <-time.After(h.m.pace.look):
		}
	}
}

func (h Halts) units(ctx context.Context, name string, names []string) ([]string, error) {
	if len(names) == 0 { // systemdNames takes none for every one
		return nil, nil
	}
	s, err := h.m.store.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return systemdNames(s.Applied.Units, names), nil
}
