package app

import (
	"context"
	"log/slog"
	"time"
)

// keeper makes the host follow a setting: it reads what is wanted and asks
// for it, one at a time and always the latest. What fails is tried again
// until it is done, outside the life of the request that changed the setting.
// A nil keeper is a host with nothing to keep.
type keeper struct {
	want  func(ctx context.Context) (bool, error)
	apply func(ctx context.Context, on bool) error
	stop  func(ctx context.Context) error // stops it and waits until it has
	log   *slog.Logger
	wake  chan struct{}
	first time.Duration // before a second try, and doubled after each
	most  time.Duration
	doing chan struct{} // holds one: whoever reads what is wanted and asks for it, or keeps that from happening
}

func newKeeper(want func(context.Context) (bool, error), apply func(context.Context, bool) error, log *slog.Logger) *keeper {
	return &keeper{want: want, apply: apply, log: log, wake: make(chan struct{}, 1), doing: make(chan struct{}, 1), first: time.Second, most: time.Minute}
}

// turned says that the setting may have changed. It never waits.
func (k *keeper) turned(context.Context) {
	if k == nil {
		return
	}
	select {
	case k.wake <- struct{}{}:
	default: // one look is owed already, and it reads the latest
	}
}

// hold keeps the host as it is until release: an ask under way is waited for,
// and nothing is read or asked for after it. The setting is followed again
// from the first look after the release, which the caller asks for (turned).
func (k *keeper) hold(ctx context.Context) (release func(), err error) {
	select {
	case k.doing <- struct{}{}:
		return func() { <-k.doing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// halt stops the process and keeps it stopped until release: what was read
// before it can start nothing after it.
func (k *keeper) halt(ctx context.Context) (release func(), err error) {
	if k == nil {
		return func() {}, nil
	}
	if release, err = k.hold(ctx); err != nil {
		return nil, err
	}
	if err = k.stop(ctx); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// look reads what is wanted and asks for it, as one act: a hold is before it
// or after it, and never between the two.
func (k *keeper) look(ctx context.Context) (on bool, err error) {
	release, err := k.hold(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	if on, err = k.want(ctx); err == nil {
		err = k.apply(ctx, on)
	}
	return on, err
}

// follow runs the keeper until ctx ends.
func (k *keeper) follow(ctx context.Context) {
	if k != nil {
		go k.run(ctx)
	}
}

// run follows the setting until ctx ends, from the first look on.
func (k *keeper) run(ctx context.Context) {
	wait := k.first
	t := time.NewTimer(0) // one for the keeper's life: it runs as long as the core
	defer t.Stop()
	for {
		t.Stop()
		on, err := k.look(ctx)
		var again <-chan time.Time
		if err != nil && ctx.Err() == nil {
			k.log.Warn("drive: its process does not follow the switch yet", "on", on, "again_in", wait, "err", err)
			t.Reset(wait)
			again, wait = t.C, min(2*wait, k.most)
		} else {
			wait = k.first
		}
		select {
		case <-ctx.Done():
			return
		case <-k.wake:
		case <-again:
		}
	}
}
