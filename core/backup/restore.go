package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// How far a path of a restore came. It is written before the step it names is
// taken, so that a start of the core goes by it and by what is there.
const (
	NotBegun = ""        // it is as it was
	Aside    = "aside"   // what is there goes to what is kept
	Placing  = "placing" // the copy goes to its place
	Placed   = "placed"  // it is there
)

// The ends of a restore, beside Failed: nothing of the stack was changed.
const (
	Done  = "done"
	Back  = "back"  // the stack did not come up on the copy, and has its own data again
	Stuck = "stuck" // neither could be finished: everything is left as it is
	Left  = "left"  // it was stuck, and somebody said that the data is right as it is
)

// Path is one of a stack's data: a folder or a file, by its path from the home
// of the stack's user.
type Path struct {
	Path  string `json:"path"`
	Had   bool   `json:"had"` // something was there, once the stack was stopped
	State string `json:"state"`
}

// Restore is a stack put back from a copy.
type Restore struct {
	ID    string `json:"id"`
	Stack string `json:"stack"`
	// StackID is the stack's own: one made again under the name is another.
	// Definition is a hash of the one that the review went by.
	StackID    string `json:"-"`
	Definition string `json:"-"`
	Snapshot   string `json:"snapshot"`
	Files      int64  `json:"files"` // in the copy: by them goes the memory it may use
	Began      int64  `json:"began"`
	Ended      int64  `json:"ended"`
	Outcome    string `json:"outcome"`
	Why        string `json:"why,omitempty"`
	Down       string `json:"down,omitempty"` // it has its own data again, and did not come up on it: why
	// Ran are the services that are to be up again; written before the stop.
	Ran []string `json:"ran,omitempty"`
	// Was are those of them that are waited for: all but what had ended by itself.
	Was []string `json:"was,omitempty"`
	// OnStuck is one that began on a stack that was stuck: taken back, it is
	// stuck again, and what it went back to is not the stack's own.
	OnStuck bool   `json:"on_stuck,omitempty"`
	Stopped bool   `json:"stopped"` // they were stopped for it: from here on a start settles the paths
	Up      bool   `json:"up"`      // the stack was seen up on the copy
	Paths   []Path `json:"paths"`
	Kept    bool   `json:"kept"` // what it replaced is still there
}

// Where says which of a path's three places hold something.
type Where struct{ Staged, Live, Kept bool }

// Shelf moves a stack's data. Each move is a rename on one disk, below folders
// that are root's, and through no link.
type Shelf interface {
	// Fetch writes the copy's paths to the restore's own folder, gives them the
	// owners they have on this host, and has them on the disk before it answers.
	// Nothing of the stack is touched.
	Fetch(ctx context.Context, r Restore) error
	Look(ctx context.Context, r Restore, path string) (Where, error)
	// Keep moves what is in the path's place to what is kept.
	Keep(ctx context.Context, r Restore, path string) error
	// Place moves the fetched copy to the path's place.
	Place(ctx context.Context, r Restore, path string) error
	// Unplace takes what is in the path's place away, for good.
	Unplace(ctx context.Context, r Restore, path string) error
	// Return moves what is kept back to its place.
	Return(ctx context.Context, r Restore, path string) error
	// Drop removes the fetched copy, or what is left of it.
	Drop(ctx context.Context, r Restore) error
}

// RestoreStore keeps the restores. A row is written before what it tells of is
// done.
type RestoreStore interface {
	PutRestore(ctx context.Context, r Restore) error
	// Restores are the newest, the newest first, at most n of them.
	Restores(ctx context.Context, n int) ([]Restore, error)
	// OpenRestores are those without an end.
	OpenRestores(ctx context.Context) ([]Restore, error)
	// RestoresOf are all of the stack of that id, the newest first.
	RestoresOf(ctx context.Context, stackID string) ([]Restore, error)
}

// StuckIn reports whether a stack is stuck, by its restores, the newest first,
// and which of them says so: one that is stuck, or one that was cut after the
// stop and is not settled. It is a state of the stack, and only a restore that
// was done, or somebody's word, ends it: not one that failed, was taken back, or
// only fetches yet.
func StuckIn(restores []Restore) (Restore, bool) {
	for _, r := range restores {
		switch {
		case r.Outcome == Stuck, r.Ended == 0 && r.Stopped && !r.Up && r.Outcome == "":
			return r, true
		case r.Outcome == Done, r.Outcome == Left:
			return Restore{}, false
		}
	}
	return Restore{}, false
}

// Rows are both stores, as one.
type Rows interface {
	Store
	RestoreStore
}

// Restorer puts stacks back.
type Restorer struct {
	Store  RestoreStore
	Stacks Stacks
	Shelf  Shelf
	Now    func() time.Time
	Log    *slog.Logger
}

// Run puts the stack back by r, which says what, from where and which paths. An
// error is one that kept it from being written down.
func (p *Restorer) Run(ctx context.Context, r Restore) (Restore, error) {
	r.Began, r.Paths = p.Now().Unix(), slices.Clone(r.Paths) // the caller's stay as they are
	if err := p.Store.PutRestore(ctx, r); err != nil {
		return r, err
	}
	err := p.Shelf.Fetch(ctx, r) // the long part, and the stack runs
	if err == nil {
		err = p.swap(ctx, &r)
	}
	return p.end(ctx, r, err)
}

// swap stops the stack, puts the copy in place, and starts it; and takes it all
// back when it does not come up.
func (p *Restorer) swap(ctx context.Context, r *Restore) error {
	wait, cancel := context.WithTimeout(ctx, holdWait)
	release, err := p.Stacks.Hold(wait, r.Stack)
	cancel()
	if err != nil {
		return fmt.Errorf("something else was being done to it: %w", err)
	}
	defer release()
	ran, there, err := p.Stacks.Wanted(ctx, r.Stack)
	if err != nil {
		return err
	}
	if !there {
		return ErrNoStack
	}
	// The fetch may have taken hours, and the stack was everybody's meanwhile.
	if id, now, err := p.Stacks.Identity(ctx, r.Stack); err != nil {
		return err
	} else if id != r.StackID || now != r.Definition {
		return ErrChanged
	}
	seen, err := p.Stacks.Seen(ctx, r.Stack, ran)
	if err != nil {
		return err
	}
	r.Was = slices.DeleteFunc(slices.Clone(ran), func(s string) bool { return seen[s] == "inactive" })
	all, err := p.Store.RestoresOf(ctx, r.StackID)
	if err != nil {
		return err
	}
	if before, stuck := StuckIn(all); stuck { // all of it is down, and says nothing of what should be up
		if r.OnStuck, r.Was = true, both(before.Was, ran); len(r.Was) == 0 {
			r.Was = ran
		}
	}
	r.Ran, r.Stopped = ran, true
	if err := p.Store.PutRestore(ctx, *r); err != nil {
		r.Stopped = false // nothing was
		return err
	}
	// From here on what was begun is brought to an end though ctx has.
	own, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
	defer cancel()
	err = p.place(ctx, own, r)
	if err == nil {
		r.Up, r.Outcome = true, Done
		if err = p.Store.PutRestore(own, *r); err == nil {
			return nil
		}
		r.Up, r.Outcome = false, ""
	}
	return p.settled(own, r, p.back(own, r, err))
}

// settled writes how the stack was left, while it is still held: what was
// fetched is dropped after that, which may take minutes, and the stack is not
// stuck meanwhile.
func (p *Restorer) settled(ctx context.Context, r *Restore, err error) error {
	r.Why = err.Error()
	if werr := p.Store.PutRestore(ctx, *r); werr != nil {
		p.Log.Error("backup: how a restore ended is not kept yet", "stack", r.Stack, "restore", r.ID, "err", werr)
	}
	return err
}

// place has the copy in every path's place, and the stack up on it. ctx is asked
// before each path; what is begun is done under own.
func (p *Restorer) place(ctx, own context.Context, r *Restore) error {
	// Parked first: a host that loses its power in the middle would else start
	// the stack on half of each.
	if err := errors.Join(p.Stacks.Park(own, r.Stack), p.Stacks.Stop(own, r.Stack, r.Ran)); err != nil {
		return err
	}
	for i := range r.Paths { // now, for until here the stack could make one
		w, err := p.Shelf.Look(own, *r, r.Paths[i].Path)
		if err != nil {
			return err
		}
		if !w.Staged {
			return fmt.Errorf("the copy of %s is not there", r.Paths[i].Path)
		}
		r.Paths[i].Had = w.Live
	}
	if err := p.Store.PutRestore(own, *r); err != nil {
		return err
	}
	for i := range r.Paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.Paths[i].Had {
			r.Kept = true // said before it is so, as the step is
			if err := p.to(own, r, i, Aside); err != nil {
				return err
			}
			if err := p.Shelf.Keep(own, *r, r.Paths[i].Path); err != nil {
				return err
			}
		}
		if err := p.to(own, r, i, Placing); err != nil {
			return err
		}
		if err := p.Shelf.Place(own, *r, r.Paths[i].Path); err != nil {
			return err
		}
		if err := p.to(own, r, i, Placed); err != nil {
			return err
		}
	}
	up, cancel := context.WithTimeout(own, startWait)
	defer cancel()
	return p.up(up, r)
}

// up has the stack up on what is whole again, and a boot start it.
func (p *Restorer) up(ctx context.Context, r *Restore) error {
	if err := p.Stacks.Unpark(ctx, r.Stack); err != nil {
		return err
	}
	if err := p.Stacks.Start(ctx, r.Stack, r.Ran); err != nil {
		return err
	}
	return p.Stacks.Await(ctx, r.Stack, r.Was)
}

func (p *Restorer) to(ctx context.Context, r *Restore, i int, state string) error {
	was := r.Paths[i].State
	r.Paths[i].State = state
	err := p.Store.PutRestore(ctx, *r)
	if err != nil {
		r.Paths[i].State = was
	}
	return err
}

// errStuck is what cannot be told apart, and is left as it is.
var errStuck = errors.New("what is there does not fit what was noted, and nothing more was moved")

// back has the stack on its own data again. why is what it is taken back for.
func (p *Restorer) back(ctx context.Context, r *Restore, why error) error {
	stuck := func(err error) error {
		r.Outcome = Stuck
		return errors.Join(why, fmt.Errorf("its own data could not be put back: %w", err))
	}
	// It may have been started since. With nothing moved yet there is nothing
	// that a service must be kept from.
	begun := slices.ContainsFunc(r.Paths, func(p Path) bool { return p.State != NotBegun })
	if err := errors.Join(p.Stacks.Park(ctx, r.Stack), p.Stacks.Stop(ctx, r.Stack, r.Ran)); err != nil && (begun || r.OnStuck) {
		return stuck(err)
	}
	for i := len(r.Paths) - 1; i >= 0; i-- {
		if err := p.backOne(ctx, r, i); err != nil {
			return stuck(fmt.Errorf("%s: %w", r.Paths[i].Path, err))
		}
	}
	r.Kept = false
	if r.OnStuck {
		r.Outcome = Stuck
		return errors.Join(why, errors.New("it was stuck before, and is again: what is there is neither its own data nor a copy's, whole"))
	}
	r.Outcome = Back
	up, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	if err := p.up(up, r); err != nil { // its data is whole: it may be started
		r.Down = err.Error()
		return errors.Join(why, fmt.Errorf("it is on its own data again, and did not come up: %w", err))
	}
	return why
}

func (p *Restorer) backOne(ctx context.Context, r *Restore, i int) error {
	path, state, had := r.Paths[i].Path, r.Paths[i].State, r.Paths[i].Had
	if state == NotBegun {
		return nil
	}
	w, err := p.Shelf.Look(ctx, *r, path)
	if err != nil {
		return err
	}
	if state != Aside {
		switch {
		case !w.Live: // the copy did not get there, or was taken away already
		case had && w.Kept, !had && !w.Staged: // what is there is the copy
			if err := p.Shelf.Unplace(ctx, *r, path); err != nil {
				return err
			}
		default:
			return errStuck
		}
		if !had {
			return p.to(ctx, r, i, NotBegun)
		}
		if err := p.to(ctx, r, i, Aside); err != nil {
			return err
		}
		w.Live = false
	}
	switch { // one rename: it is in the one place or in the other
	case w.Kept && !w.Live:
		if err := p.Shelf.Return(ctx, *r, path); err != nil {
			return err
		}
	case w.Live && !w.Kept:
	default:
		return errStuck
	}
	return p.to(ctx, r, i, NotBegun)
}

// end writes how it ended, and removes the fetched copy.
func (p *Restorer) end(ctx context.Context, r Restore, err error) (Restore, error) {
	own, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	if derr := p.Shelf.Drop(own, r); derr != nil {
		p.Log.Warn("backup: what was fetched for a restore is left", "stack", r.Stack, "restore", r.ID, "err", derr)
	}
	r.Ended = p.Now().Unix()
	if r.Outcome == "" {
		r.Outcome = map[bool]string{true: Done, false: Failed}[err == nil]
	}
	if err != nil {
		r.Why = err.Error()
	}
	return r, p.Store.PutRestore(own, r)
}

var errCut = errors.New("the core stopped in the middle of it")

// Settle is for a start of the core: a restore that did not end goes back,
// unless the stack was seen up on the copy. One that is stuck stays so, and is
// told.
func (p *Restorer) Settle(ctx context.Context) error {
	open, err := p.Store.OpenRestores(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range open {
		err := errCut
		if r.Up || r.Outcome != "" { // all but its end was written
			err = nil
		} else if r.Stopped {
			release, herr := p.Stacks.Hold(ctx, r.Stack)
			if herr != nil {
				errs = append(errs, herr)
				continue
			}
			err = p.settled(ctx, &r, p.back(ctx, &r, errCut))
			release()
		}
		if r, werr := p.end(ctx, r, err); werr != nil || r.Outcome == Stuck {
			errs = append(errs, fmt.Errorf("%s: %s", r.Stack, r.Why), werr)
		}
	}
	return errors.Join(errs...)
}

// pathsOf are the paths of a stack's data, each not begun.
func pathsOf(data []string) (out []Path) {
	for _, d := range slices.Sorted(slices.Values(data)) {
		out = append(out, Path{Path: d})
	}
	return out
}
