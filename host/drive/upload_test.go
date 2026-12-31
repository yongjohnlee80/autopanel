package drive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
)

// late is a core that accepts a renewal when the test lets it: every one that
// is asked says so and waits for answer to close.
type late struct {
	Asker
	asked  chan struct{} // holds more than any test asks
	answer chan struct{}
	says   Status // OK when it is not set
}

func newLate() *late {
	return &late{asked: make(chan struct{}, 16), answer: make(chan struct{})}
}

func (l *late) Renew(context.Context, AttemptAsk) (int64, Status, error) {
	l.asked <- struct{}{}
	<-l.answer
	if l.says != "" {
		return 0, l.says, nil
	}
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

// TestACallCarriesItsLease: each request a call to the bucket makes is looked
// at by Reach as it leaves (While), so the context of the call must say when
// the lease ended after the call had begun.
func TestACallCarriesItsLease(t *testing.T) {
	u := leasedSender(nil, time.Minute)
	err := u.call(time.Minute, func(ctx context.Context) error {
		if err := still(ctx); err != nil {
			t.Errorf("a lease that stands: %v", err)
		}
		u.lapse()
		return still(ctx)
	})
	if !errors.Is(err, errLease) {
		t.Errorf("the lease ended during the call, and a request of it would leave: %v", err)
	}
}

// ending is a core that answers an upload's end as it is told.
type ending struct {
	Asker
	st  Status
	err error
}

func (e *ending) Abort(context.Context, AttemptAsk) (Status, error) { return e.st, e.err }

// removals is a bucket that says what was removed.
type removals struct {
	storage.Store
	objects []string
}

func (r *removals) Remove(_ context.Context, object string) error {
	r.objects = append(r.objects, object)
	return nil
}

// TestAFailedUploadsObjectWaitsForTheCoresWord: it is removed when the core
// says that the content is dead, and left when it says anything else or
// nothing, for it may be a file's.
func TestAFailedUploadsObjectWaitsForTheCoresWord(t *testing.T) {
	for name, c := range map[string]struct {
		st   Status
		err  error
		gone bool
	}{"dead": {st: OK, gone: true}, "stopped": {st: Stopped}, "can't answer": {st: Unavailable}, "no answer": {err: ErrCoreDown}} {
		bucket := &removals{}
		u := leasedSender(&ending{st: c.st, err: c.err}, time.Minute)
		u.s.base = context.Background()
		u.v = &vault{store: bucket}
		u.c.Object = "o"
		u.s.giveUp(u, nil)
		if gone := len(bucket.objects) == 1 && bucket.objects[0] == "o"; gone != c.gone || len(bucket.objects) > 1 {
			t.Errorf("%s: removed %q", name, bucket.objects)
		}
	}
}

// closing is a core that counts the last words of an upload: what is
// committed, and what is given up.
type closing struct {
	*late
	commits, aborts int
}

func (c *closing) Commit(context.Context, CommitAsk) (File, Status, error) {
	c.commits++
	return File{ID: 7}, OK, nil
}

func (c *closing) Abort(context.Context, AttemptAsk) (Status, error) { c.aborts++; return OK, nil }

// TestTheCommitWaitsForTheRenewalThatIsOut, and none is asked for after it. An
// upload that the renewal ended, or whose lease was over by then, is not
// committed: it is given up, and is in no doubt. The refusal is known to the
// commit by itself, though the lease still stands and keep has not run on.
func TestTheCommitWaitsForTheRenewalThatIsOut(t *testing.T) {
	for name, ends := range map[string]error{"accepted": nil, "too late": errLease, "refused": errOver} {
		t.Run(name, func(t *testing.T) {
			core := &closing{late: newLate()}
			if ends == errOver {
				core.says = Stopped
			}
			u := leasedSender(core, time.Minute)
			u.s.base, u.v = context.Background(), &vault{store: memory.New()}
			renewed, settled := make(chan error, 1), make(chan error, 1)
			go func() { _, err := u.renew(); renewed <- err }()
			soon(t, "the question", core.asked)
			go func() { _, _, err := u.settle(nil, nil); settled <- err }()
			select {
			case <-settled:
				t.Fatal("it was settled while a renewal was out")
			case <-time.After(50 * time.Millisecond):
			}
			if ends == errLease {
				u.lapse()
			}
			close(core.answer)
			if err := soon(t, "the renewal's end", renewed); !errors.Is(err, ends) {
				t.Errorf("the renewal: %v, want %v", err, ends)
			}
			err := soon(t, "the upload's", settled)
			want := [2]int{1, 0}
			if ends != nil {
				want = [2]int{0, 1}
			}
			if got := [2]int{core.commits, core.aborts}; got != want || !errors.Is(err, ends) {
				t.Errorf("%v: commits and aborts %v, want %v", err, got, want)
			}
			if ok, _ := u.renew(); ok || len(core.asked) != 0 {
				t.Error("it was renewed after its commit was asked for")
			}
		})
	}
}
