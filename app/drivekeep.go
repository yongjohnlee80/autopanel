package app

import (
	"context"
	"log/slog"
	"time"
)

// keeper makes the host follow a setting: it reads what is wanted and asks
// for it, one at a time and always the latest. What fails is tried again
// until it is done, outside the life of the request that changed the setting.
type keeper struct {
	want  func(ctx context.Context) (bool, error)
	apply func(ctx context.Context, on bool) error
	log   *slog.Logger
	wake  chan struct{}
	first time.Duration // before a second try, and doubled after each
	most  time.Duration
}

func newKeeper(want func(context.Context) (bool, error), apply func(context.Context, bool) error, log *slog.Logger) *keeper {
	return &keeper{want: want, apply: apply, log: log, wake: make(chan struct{}, 1), first: time.Second, most: time.Minute}
}

// turned says that the setting may have changed. It never waits.
func (k *keeper) turned(context.Context) {
	select {
	case k.wake <- struct{}{}:
	default: // one look is owed already, and it reads the latest
	}
}

// run follows the setting until ctx ends, from the first look on.
func (k *keeper) run(ctx context.Context) {
	wait := k.first
	t := time.NewTimer(0) // one for the keeper's life: it runs as long as the core
	defer t.Stop()
	for {
		t.Stop()
		on, err := k.want(ctx)
		if err == nil {
			err = k.apply(ctx, on)
		}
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
