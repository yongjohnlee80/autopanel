package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// following is a setting and a host that can refuse.
type following struct {
	mu       sync.Mutex
	on, runs bool
	refuses  int // the asks still to be refused
	asked    int
	during   func() // runs inside the next ask
}

func (f *following) want(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on, nil
}

func (f *following) apply(_ context.Context, on bool) error {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.refuses > 0 {
		f.refuses--
		return errors.New("the job was not taken")
	}
	f.runs = on
	return nil
}

func (f *following) set(on bool) { f.mu.Lock(); f.on = on; f.mu.Unlock() }

// TestTheProcessFollowsTheSwitch: on and off, each by itself after the
// request that turned it is over and the host refused; and a turn that comes
// while an older one is being asked for is the one that stays.
func TestTheProcessFollowsTheSwitch(t *testing.T) {
	f := &following{}
	k := newKeeper(f.want, f.apply, slog.New(slog.DiscardHandler))
	k.first, k.most = 5*time.Millisecond, 20*time.Millisecond
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	becomes := func(what string, on bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			f.mu.Lock()
			is := f.runs == on && f.refuses == 0
			f.mu.Unlock()
			if is {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: the process never followed", what)
			}
		}
	}
	over, cancel := context.WithCancel(context.Background())
	cancel()
	for _, on := range []bool{true, false} {
		f.mu.Lock()
		f.on, f.refuses = on, 3
		f.mu.Unlock()
		k.turned(over) // the request was gone as the setting was written
		becomes("refused three times", on)
	}
	f.mu.Lock()
	f.on, f.during = true, func() { f.set(false); k.turned(over) }
	f.mu.Unlock()
	k.turned(over)
	time.Sleep(20 * time.Millisecond)
	becomes("turned back meanwhile", false)
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs || f.asked > 20 {
		t.Errorf("after all of it: runs %v, asked %d times", f.runs, f.asked)
	}
}
