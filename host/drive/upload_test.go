package drive

import (
	"context"
	"errors"
	"testing"
	"time"
)

// late is a core that accepts a renewal when the test lets it: every one that
// is asked says so and waits for answer to close.
type late struct {
	Asker
	asked  chan struct{} // holds more than any test asks
	answer chan struct{}
}

func newLate() *late {
	return &late{asked: make(chan struct{}, 16), answer: make(chan struct{})}
}

func (l *late) Renew(context.Context, AttemptAsk) (int64, Status, error) {
	l.asked <- struct{}{}
	<-l.answer
	return 1, OK, nil
}

// soon is what comes of c, or a failure of the test: no wait here is without
// an end.
func soon[T any](t *testing.T, what string, c <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never came", what)
	}
	return v
}

// leasedSender is a sender with left of its lease, whose timer never runs:
// what a process that was stopped, or a busy one, finds.
func leasedSender(core Asker, left time.Duration) *sender {
	times := DefaultTimes()
	s := &Server{core: core, times: times}
	u := &sender{s: s}
	u.ctx, u.end = context.WithCancelCause(context.Background())
	u.timer = time.NewTimer(time.Hour)
	u.until = time.Now().Add(left)
	return u
}

// lapse puts the lease's end in the past, as a process that was stopped finds
// it, and answers the end it had.
func (u *sender) lapse() (was time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	was, u.until = u.until, time.Now().Add(-time.Second)
	return was
}

func (u *sender) ends() time.Time { u.mu.Lock(); defer u.mu.Unlock(); return u.until }

// TestALeaseThatIsOverStaysOver: a renewal is not asked for once the lease is
// over; one that was asked for in time and accepted too late brings nothing
// back, though its own time would reach further; and the control, answered in
// time, moves the lease on.
func TestALeaseThatIsOverStaysOver(t *testing.T) {
	renewed := func(u *sender) <-chan error {
		got := make(chan error, 1)
		go func() {
			ok, err := u.renew()
			if ok != (err == nil) {
				err = errors.New("neither accepted nor refused")
			}
			got <- err
		}()
		return got
	}

	core := newLate()
	close(core.answer)
	u := leasedSender(core, time.Minute)
	u.lapse()
	if err := soon(t, "the refusal", renewed(u)); !errors.Is(err, errLease) || len(core.asked) != 0 {
		t.Errorf("asked for after its end: %v, the core was asked %d times", err, len(core.asked))
	}

	for name, over := range map[string]bool{"answered in time": false, "answered too late": true} {
		core := newLate()
		u := leasedSender(core, time.Minute)
		before := u.ends()
		got := renewed(u)
		soon(t, "the question", core.asked)
		if over {
			u.lapse()
			before = u.ends()
		}
		close(core.answer)
		err, now := soon(t, "the renewal's end", got), u.ends()
		if over && (!errors.Is(err, errLease) || !now.Equal(before) || !errors.Is(u.alive(), errLease)) {
			t.Errorf("%s: %v, the lease moved: %v, alive: %v", name, err, !now.Equal(before), u.alive())
		}
		if !over && (err != nil || !now.After(before) || u.alive() != nil) {
			t.Errorf("%s: %v, the lease moved: %v, alive: %v", name, err, now.After(before), u.alive())
		}
	}

	// Two at once: the first is answered after the lease, and the second,
	// which waited for its turn, is not asked at all.
	core = newLate()
	u = leasedSender(core, time.Minute)
	first := renewed(u)
	soon(t, "the first question", core.asked)
	second := renewed(u)
	u.lapse()
	close(core.answer)
	if a, b := soon(t, "the first's end", first), soon(t, "the second's end", second); !errors.Is(a, errLease) || !errors.Is(b, errLease) || len(core.asked) != 0 {
		t.Errorf("two at once: %v, %v, and the core was asked %d times more", a, b, len(core.asked))
	}
}

// TestTheLeasesTimerLooksAgain: it was set for an earlier end; the lease has
// moved on, so nothing ends; and at the end itself the upload does.
func TestTheLeasesTimerLooksAgain(t *testing.T) {
	u := leasedSender(nil, time.Minute)
	u.timer = time.AfterFunc(time.Hour, u.expire)
	defer u.timer.Stop()
	u.expire() // as one that had been queued already
	if u.ctx.Err() != nil {
		t.Fatal("it ended an upload whose lease stands")
	}
	u.lapse()
	u.expire()
	soon(t, "the upload's end", u.ctx.Done())
	if !errors.Is(context.Cause(u.ctx), errLease) {
		t.Errorf("it ended by %v", context.Cause(u.ctx))
	}
}
