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

// TestNothingStartsWhileTheProcessIsHeld: the keeper that has read "run" and
// not asked for it yet is waited for, so its start is before the stop; one
// woken while it is held reads nothing until the release, and then the latest.
func TestNothingStartsWhileTheProcessIsHeld(t *testing.T) {
	f := &following{}
	read, goOn := make(chan struct{}), make(chan struct{})
	var once, went sync.Once
	letGo := func() { went.Do(func() { close(goOn) }) }
	k := newKeeper(func(ctx context.Context) (bool, error) {
		on, err := f.want(ctx)
		once.Do(func() { close(read); <-goOn }) // the first look stops between the two
		return on, err
	}, f.apply, slog.New(slog.DiscardHandler))
	stops := errors.New("the unit does not stop")
	k.stop = func(ctx context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if stops != nil {
			return stops
		}
		if f.asked != 1 || !f.runs {
			t.Errorf("stopped before the start that was read: asked %d", f.asked)
		}
		f.runs = false
		return nil
	}
	f.set(true)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.run(ctx); close(done) }()
	defer func() { letGo(); stop(); <-done }() // also when the test fails before it lets go
	<-read

	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := k.halt(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held while a start is on its way: %v", err)
	}
	letGo()
	if _, err := k.halt(ctx); !errors.Is(err, stops) {
		t.Fatalf("a unit that does not stop: %v", err)
	}
	stops = nil
	release, err := k.halt(ctx) // and the one before holds nothing up
	if err != nil {
		t.Fatal(err)
	}
	k.turned(ctx)
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	if f.runs || f.asked != 1 {
		t.Errorf("while held: runs %v, asked %d times", f.runs, f.asked)
	}
	f.mu.Unlock()
	release()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		runs := f.runs
		f.mu.Unlock()
		if runs {
			return
		}
		if time.Now().After(end) {
			t.Fatal("not followed after the release")
		}
	}
}

// TestAKeeperHeldAsItsLifeEnds asks for nothing, and ends.
func TestAKeeperHeldAsItsLifeEnds(t *testing.T) {
	f := &following{on: true}
	k := newKeeper(f.want, f.apply, slog.New(slog.DiscardHandler))
	release, err := k.hold(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	k.follow(ctx)
	go func() { k.run(ctx); close(done) }()
	time.Sleep(10 * time.Millisecond)
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("it did not end")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != 0 {
		t.Errorf("asked %d times while it was held", f.asked)
	}
}
