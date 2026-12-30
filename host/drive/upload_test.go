package drive

import (
	"context"
	"errors"
	"testing"
	"time"
)

// late is a core whose accepted renewal comes when the test lets it.
type late struct {
	Asker
	asked, answer chan struct{}
	n             int
}

func (l *late) Renew(context.Context, AttemptAsk) (int64, Status, error) {
	l.n++
	if l.asked != nil {
		l.asked <- struct{}{}
		<-l.answer
	}
	return 1, OK, nil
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

// TestALeaseThatIsOverStaysOver: a renewal is not asked for once the lease is
// over; one that was asked for in time and accepted too late brings nothing
// back, though its own time would reach further; and the control, answered in
// time, moves the lease on.
func TestALeaseThatIsOverStaysOver(t *testing.T) {
	core := &late{}
	u := leasedSender(core, -time.Second)
	if ok, err := u.renew(); ok || !errors.Is(err, errLease) || core.n != 0 {
		t.Errorf("asked after its end: %v, %v, the core was asked %d times", ok, err, core.n)
	}

	for name, over := range map[string]bool{"answered in time": false, "answered too late": true} {
		core := &late{asked: make(chan struct{}), answer: make(chan struct{})}
		left := time.Minute
		if over {
			left = 50 * time.Millisecond
		}
		u := leasedSender(core, left)
		was := u.until
		got := make(chan error, 1)
		go func() {
			ok, err := u.renew()
			if ok != (err == nil) {
				err = errors.New("neither accepted nor refused")
			}
			got <- err
		}()
		<-core.asked
		if over {
			time.Sleep(80 * time.Millisecond)
		}
		core.answer <- struct{}{}
		err := <-got
		if over && (!errors.Is(err, errLease) || !u.until.Equal(was) || !errors.Is(u.alive(), errLease)) {
			t.Errorf("%s: %v, the lease moved: %v, alive: %v", name, err, !u.until.Equal(was), u.alive())
		}
		if !over && (err != nil || !u.until.After(was) || u.alive() != nil) {
			t.Errorf("%s: %v, the lease moved: %v, alive: %v", name, err, !u.until.Equal(was), u.alive())
		}
	}
	// Two at once, the first answered after the lease: the second is not asked.
	core = &late{asked: make(chan struct{}), answer: make(chan struct{})}
	u = leasedSender(core, 50*time.Millisecond)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := u.renew(); first <- err }()
	<-core.asked
	go func() { _, err := u.renew(); second <- err }()
	time.Sleep(80 * time.Millisecond)
	core.answer <- struct{}{}
	if a, b := <-first, <-second; !errors.Is(a, errLease) || !errors.Is(b, errLease) || core.n != 1 {
		t.Errorf("two at once: %v, %v, asked %d times", a, b, core.n)
	}
}

// TestTheLeasesTimerLooksAgain: it was set for an earlier end; the lease has
// moved on, so nothing ends; and at the end itself the upload does.
func TestTheLeasesTimerLooksAgain(t *testing.T) {
	u := leasedSender(nil, 60*time.Millisecond)
	u.timer = time.AfterFunc(time.Hour, u.expire)
	defer u.timer.Stop()
	u.expire() // as one that had been queued already
	if u.ctx.Err() != nil {
		t.Fatal("it ended an upload whose lease stands")
	}
	select {
	case <-u.ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the lease was over and nothing ended")
	}
	if !errors.Is(context.Cause(u.ctx), errLease) {
		t.Errorf("it ended by %v", context.Cause(u.ctx))
	}
}
