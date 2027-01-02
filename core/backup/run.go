package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

const (
	holdWait  = 10 * time.Minute // for an apply or a deploy that runs
	stopLimit = 30 * time.Minute // how long a stack may be down for its copy, unless set
	startWait = 5 * time.Minute
)

// Runner makes the runs. One at a time: its caller sees to that.
type Runner struct {
	Store      Store
	Stacks     Stacks
	Repository Repository
	Mail       string        // the mail stack's name: AutoPanel's store is copied while it is stopped
	StopLimit  time.Duration // 0: thirty minutes
	Now        func() time.Time
	NewID      func() string
	Log        *slog.Logger
}

// Run copies every stack, and AutoPanel itself; or one stack alone. It answers
// how the run ended; an error is one that kept it from beginning or from being
// recorded.
func (r *Runner) Run(ctx context.Context, only string) (Run, error) {
	// What an earlier one left is put right first. What stays down stays told of
	// by its row, and keeps no stack from its copy.
	if err := r.Settle(ctx); err != nil {
		r.Log.Error("backup: an earlier run is not settled", "err", err)
	}
	run := Run{ID: r.NewID(), Stack: only, Began: r.Now().Unix()}
	if err := r.Store.AddRun(ctx, run); err != nil {
		return run, err
	}
	parts, err := r.parts(ctx, run)
	run.Ended, run.Outcome = r.Now().Unix(), Whole
	good := 0
	for _, p := range parts {
		switch p.Outcome {
		case Whole:
			good++
		case Gone:
		default:
			run.Outcome, run.Why = Partial, join(run.Why, p.Stack+": "+p.Why)
		}
	}
	whole := len(parts) > 0 && parts[len(parts)-1].Stack == Host && parts[len(parts)-1].Outcome == Whole
	if only != "" {
		whole = good == 1
	}
	switch {
	case ctx.Err() != nil:
		run.Outcome = Interrupted
	case err != nil || !whole: // without AutoPanel's own copy it is no generation
		run.Outcome = Failed
	}
	if err != nil {
		run.Why = join(run.Why, err.Error())
	}
	// How it ended is written though ctx has.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	return run, r.Store.EndRun(end, run)
}

func join(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func (r *Runner) parts(ctx context.Context, run Run) ([]Part, error) {
	if err := r.Repository.Ready(ctx); err != nil {
		return nil, err
	}
	names, err := r.Stacks.Names(ctx)
	if err != nil {
		return nil, err
	}
	if run.Stack != "" {
		if !slices.Contains(names, run.Stack) {
			return nil, ErrNoStack
		}
		p, _ := r.stack(ctx, run, run.Stack)
		return []Part{p}, ctx.Err()
	}
	slices.SortStableFunc(names, func(a, b string) int { // the mail stack last
		switch {
		case a == r.Mail && b != r.Mail:
			return 1
		case b == r.Mail && a != r.Mail:
			return -1
		}
		return 0
	})
	var out []Part
	stored := false
	for _, n := range names {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		p, took := r.stack(ctx, run, n)
		stored = stored || took
		out = append(out, p)
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	return append(out, r.host(ctx, run.ID, out, stored)), nil
}

// host copies AutoPanel itself. Its store was copied with mail stopped, or is
// copied now.
func (r *Runner) host(ctx context.Context, run string, parts []Part, stored bool) Part {
	p := Part{Run: run, Stack: Host}
	err := r.Store.PutPart(ctx, p)
	if err == nil && !stored {
		err = r.Repository.Snapshot(ctx)
	}
	if err == nil {
		p.Copy, err = r.Repository.KeepHost(ctx, run, parts)
	}
	return r.ended(ctx, p, err)
}

// ended writes how a part ended. What could not be written is a failure of it.
func (r *Runner) ended(ctx context.Context, p Part, err error) Part {
	if p.Outcome == "" {
		p.Outcome = Whole
	}
	if err != nil {
		p.Outcome, p.Why = Failed, err.Error()
		if ctx.Err() != nil {
			p.Outcome = Interrupted
		}
	}
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if werr := r.Store.PutPart(end, p); werr != nil {
		p.Outcome, p.Why = Failed, join(p.Why, werr.Error())
	}
	return p
}

// stack copies one stack: while it runs, then stopped. took reports whether
// AutoPanel's store was copied meanwhile.
func (r *Runner) stack(ctx context.Context, run Run, name string) (p Part, took bool) {
	p = Part{Run: run.ID, Stack: name}
	if err := r.Store.PutPart(ctx, p); err != nil {
		return r.ended(ctx, p, err), false
	}
	// The live copy is for speed alone: without it the stop is longer, and the
	// kept copy as good.
	if err := r.Repository.Live(ctx, name, run.ID); err != nil && ctx.Err() == nil {
		r.Log.Warn("backup: the copy made while it runs failed; the stop will be longer", "stack", name, "err", err)
	}
	defer func() {
		if err := r.Repository.DropLive(context.WithoutCancel(ctx), name); err != nil {
			r.Log.Warn("backup: a live copy was not removed; the next run does it", "stack", name, "err", err)
		}
	}()
	wait, cancel := context.WithTimeout(ctx, holdWait)
	release, err := r.Stacks.Hold(wait, name)
	cancel()
	if err != nil {
		return r.ended(ctx, p, fmt.Errorf("something else was being done to it: %w", err)), false
	}
	defer release()
	ran, there, err := r.Stacks.Wanted(ctx, name)
	if err != nil {
		return r.ended(ctx, p, err), false
	}
	if !there {
		p.Outcome = Gone
		return r.ended(ctx, p, nil), false
	}
	p, took, err = r.stopped(ctx, p, run, ran)
	return r.ended(ctx, p, err), took
}

// stopped is the part of a run in which the stack is down. Whatever happens in
// it, ran is started at its end: that is told by the row before the stop, for
// the next start of the core, and done here with a time of its own.
func (r *Runner) stopped(ctx context.Context, in Part, run Run, ran []string) (p Part, took bool, err error) {
	p = in // the one that is answered: what is noted at the end is noted on it
	if p.Ran = ran; len(ran) > 0 {
		if err := r.Store.PutPart(ctx, p); err != nil {
			p.Ran = nil // nothing was stopped
			return p, false, err
		}
		began := r.Now()
		defer func() {
			up, cancel := context.WithTimeout(context.WithoutCancel(ctx), startWait)
			defer cancel()
			serr := r.Stacks.Start(up, p.Stack, ran)
			p.Started, p.Down = serr == nil, int64(r.Now().Sub(began)/time.Second)
			if serr != nil {
				err = errors.Join(err, fmt.Errorf("its services did not start again: %w", serr))
			}
		}()
		if err := r.Stacks.Stop(ctx, p.Stack, ran); err != nil {
			return p, false, err
		}
	}
	limit := r.StopLimit
	if limit <= 0 {
		limit = stopLimit
	}
	down, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if p.Stack == r.Mail {
		if err := r.Repository.Snapshot(down); err != nil {
			r.Log.Warn("backup: AutoPanel's store is copied at the run's end, and not with mail stopped", "err", err)
		} else {
			took = true
		}
	}
	p.Copy, err = r.Repository.Keep(down, p.Stack, run)
	if err != nil && down.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("its copy was given up after %s, so that it is not down any longer: %w", limit, err)
	}
	return p, took, err
}

// Settle is for a start of the core: a run that did not end was interrupted,
// and what it had stopped is started again. What does not start stays told of
// by its row, and the next Settle tries it again.
func (r *Runner) Settle(ctx context.Context) error {
	runs, parts, err := r.Store.Open(ctx)
	if err != nil || len(runs)+len(parts) == 0 {
		return err
	}
	// A copy that outlived the core reads a stack that is about to start.
	errs := []error{r.Repository.End(ctx)}
	for _, p := range parts {
		if err := r.again(ctx, p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Stack, err))
		}
	}
	for _, run := range runs {
		run.Ended, run.Outcome = r.Now().Unix(), Interrupted
		errs = append(errs, r.Store.EndRun(ctx, run))
	}
	return errors.Join(errs...)
}

func (r *Runner) again(ctx context.Context, p Part) error {
	if p.Outcome == "" {
		p.Outcome = Interrupted
	}
	if len(p.Ran) > 0 && !p.Started {
		release, err := r.Stacks.Hold(ctx, p.Stack)
		if err != nil {
			return err
		}
		defer release()
		// What a person stopped since, or a later apply took away, stays so.
		now, there, err := r.Stacks.Wanted(ctx, p.Stack)
		if err != nil {
			return err
		}
		if there {
			ran := slices.DeleteFunc(slices.Clone(p.Ran), func(s string) bool { return !slices.Contains(now, s) })
			up, cancel := context.WithTimeout(ctx, startWait)
			defer cancel()
			if err := r.Stacks.Start(up, p.Stack, ran); err != nil {
				return errors.Join(err, r.Store.PutPart(ctx, p))
			}
		}
		p.Started = true
	}
	return r.Store.PutPart(ctx, p)
}
