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
	// A start of the core waits for no stack's lock longer than this, and for no
	// stack before it has started the others.
	settleHold  = time.Minute
	settleStart = 30 * time.Second
	dropWait    = 2 * time.Minute
)

// Runner makes the runs. One at a time: its caller sees to that.
type Runner struct {
	Store      Store
	Stacks     Stacks
	Repository Repository
	Mail       string // the mail stack's name: AutoPanel's store is copied while it is stopped
	// Stuck reports whether the stack's data is a restore's that could neither be
	// finished nor taken back: it is not copied, and not started. Nil for never.
	Stuck     func(ctx context.Context, name string) (bool, error)
	StopLimit time.Duration // 0: thirty minutes
	Now       func() time.Time
	NewID     func() string
	Log       *slog.Logger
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
		// When it is the place that fails, no stack after this one is stopped for
		// a copy that cannot be sent either.
		if p.Outcome == Failed {
			if err := r.Repository.Answers(ctx); err != nil && ctx.Err() == nil {
				return out, fmt.Errorf("the place of the copies does not answer, and the run ends with it: %w", err)
			}
		}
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
	if stuck, err := r.stuck(ctx, name); err != nil || stuck {
		return r.ended(ctx, p, errors.Join(err, errStuckData)), false
	}
	defer func() {
		if ctx.Err() != nil { // the next run does it: the core's stop does not wait for it
			return
		}
		drop, cancel := context.WithTimeout(ctx, dropWait)
		defer cancel()
		if err := r.Repository.DropLive(drop, name); err != nil {
			r.Log.Warn("backup: a live copy was not removed; the next run does it", "stack", name, "err", err)
		}
	}()
	// What did not get through while it runs would not while it is down either.
	if err := r.Repository.Live(ctx, name, run.ID); err != nil {
		return r.ended(ctx, p, fmt.Errorf("the copy made while it runs failed, and it was not stopped for another: %w", err)), false
	}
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
		p.Was, err = r.was(ctx, p.Stack, ran)
		if err == nil {
			err = r.Store.PutPart(ctx, p)
		}
		if err != nil {
			p.Ran, p.Was = nil, nil // nothing was stopped
			return p, false, err
		}
		began := r.Now()
		defer func() {
			up, cancel := context.WithTimeout(context.WithoutCancel(ctx), startWait)
			defer cancel()
			r.up(up, &p, p.Ran, p.Was)
			p.Down = int64(r.Now().Sub(began) / time.Second)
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

// was are the services of ran that are up now, and those that an earlier backup
// stopped and that have not come up since: the row that says so is this one's
// from now on.
func (r *Runner) was(ctx context.Context, stack string, ran []string) ([]string, error) {
	seen, err := r.Stacks.Seen(ctx, stack, ran)
	if err != nil {
		return nil, err
	}
	_, open, err := r.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range open {
		if p.Stack == stack && len(p.Ran) > 0 && !p.Started {
			for _, s := range p.Was {
				seen[s] = "active"
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(ran), func(s string) bool { return seen[s] != "active" }), nil
}

// up starts ran, and notes on p whether was is up again.
func (r *Runner) up(ctx context.Context, p *Part, ran, was []string) {
	err := r.Stacks.Start(ctx, p.Stack, ran)
	if err == nil {
		err = r.Stacks.Await(ctx, p.Stack, was)
	}
	p.note(err)
}

func (p *Part) note(err error) {
	if p.Started, p.Left = err == nil, ""; err != nil {
		p.Left = err.Error()
	}
}

// Settle is for a start of the core: a run that did not end was interrupted,
// and what it had stopped is started again: every stack first, and then they
// are waited for, so that none is kept down by another. What does not come up
// stays told of by its row, and the next Settle tries it again.
func (r *Runner) Settle(ctx context.Context) error {
	runs, parts, err := r.Store.Open(ctx)
	if err != nil || len(runs)+len(parts) == 0 {
		return err
	}
	// A copy that outlived the core reads a stack that is about to start.
	errs := []error{r.Repository.End(ctx)}
	type started struct {
		Part
		was []string
	}
	var wait []started
	for _, p := range parts {
		if p.Outcome == "" {
			p.Outcome = Interrupted
		}
		if len(p.Ran) > 0 && !p.Started {
			was, err := r.again(ctx, p)
			if err == nil {
				wait = append(wait, started{p, was})
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", p.Stack, err))
			p.note(err)
		}
		errs = append(errs, r.Store.PutPart(ctx, p))
	}
	up, cancel := context.WithTimeout(ctx, startWait) // for all of them together
	defer cancel()
	for _, w := range wait {
		err := r.Stacks.Await(up, w.Stack, w.was)
		if w.note(err); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", w.Stack, err))
		}
		errs = append(errs, r.Store.PutPart(ctx, w.Part))
	}
	for _, run := range runs {
		run.Ended, run.Outcome = r.Now().Unix(), Interrupted
		errs = append(errs, r.Store.EndRun(ctx, run))
	}
	return errors.Join(errs...)
}

var errStuckData = errors.New("a restore of it could be neither finished nor taken back: its data is not copied, and it is not started, until that is settled")

func (r *Runner) stuck(ctx context.Context, name string) (bool, error) {
	if r.Stuck == nil {
		return false, nil
	}
	return r.Stuck(ctx, name)
}

// again has what p names started, and answers which of it is to be waited for.
// What a person stopped since, or a later apply took away, stays so.
func (r *Runner) again(ctx context.Context, p Part) (was []string, err error) {
	if stuck, err := r.stuck(ctx, p.Stack); err != nil || stuck {
		return nil, errors.Join(err, errStuckData)
	}
	hold, cancel := context.WithTimeout(ctx, settleHold)
	release, err := r.Stacks.Hold(hold, p.Stack)
	cancel()
	if err != nil {
		return nil, err
	}
	defer release()
	now, there, err := r.Stacks.Wanted(ctx, p.Stack)
	if err != nil || !there {
		return nil, err
	}
	start, cancel := context.WithTimeout(ctx, settleStart)
	defer cancel()
	return both(p.Was, now), r.Stacks.Start(start, p.Stack, both(p.Ran, now))
}

// both are a's that are also in b.
func both(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return !slices.Contains(b, s) })
}
