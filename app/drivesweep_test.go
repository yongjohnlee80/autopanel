package app

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
)

// sweeper is a process whose dead contents' grace is as given, and whose
// bucket the test can make refuse one object.
func sweeper(t *testing.T, grace time.Duration) (*process, *refusing) {
	t.Helper()
	limits := coredrive.DefaultLimits()
	limits.Chunk, limits.Grace = chunk, grace
	if grace < time.Hour {
		limits.Lease = 0 // the grace is counted from the lease's end too
	}
	r := &refusing{}
	times := quick()
	times.Lease = 20 * time.Second // a sweep is not about the lease, which a slow machine lost
	return newProcessWith(t, limits, times, func(s storage.Store) storage.Store { r.Store = s; return r }), r
}

type refusing struct {
	storage.Store
	mu       sync.Mutex
	object   string // whose removal is refused
	lies     string // whose removal is answered as done, and is not
	noLength bool   // no object is measured
	noList   bool   // the list of uploads fails
	noAbort  bool
	keepsOld bool // a removal only hides
}

func (r *refusing) set(f func()) { r.mu.Lock(); defer r.mu.Unlock(); f() }

func (r *refusing) Remove(ctx context.Context, object string) error {
	r.mu.Lock()
	no, lie, old := r.object == object, r.lies == object, r.keepsOld
	r.mu.Unlock()
	if old {
		return storage.ErrKeepsOld
	}
	if lie {
		return nil
	}
	if no {
		return errors.New("AccessDenied: it is locked")
	}
	return r.Store.Remove(ctx, object)
}

func (r *refusing) Length(ctx context.Context, object string) (int64, error) {
	r.mu.Lock()
	no := r.noLength
	r.mu.Unlock()
	if no {
		return 0, errors.New("a gateway's own answer")
	}
	return r.Store.Length(ctx, object)
}

func (r *refusing) Unfinished(ctx context.Context, after string) ([]storage.Unfinished, string, error) {
	r.mu.Lock()
	no := r.noList
	r.mu.Unlock()
	if no {
		return nil, "", errors.New("SlowDown")
	}
	return r.Store.Unfinished(ctx, after)
}

func (r *refusing) AbortUpload(ctx context.Context, object, upload string) error {
	r.mu.Lock()
	no := r.noAbort
	r.mu.Unlock()
	if no {
		return errors.New("InternalError")
	}
	return r.Store.AbortUpload(ctx, object, upload)
}

// objects and uploads are what the bucket holds, by name.
func (p *process) objects() []string {
	o, _, err := p.bucket.Objects(context.Background(), "")
	if err != nil {
		p.t.Fatal(err)
	}
	return o
}

func (p *process) uploads() (names []string) {
	u, _, err := p.bucket.Unfinished(context.Background(), "")
	if err != nil {
		p.t.Fatal(err)
	}
	for _, n := range u {
		names = append(names, n.Object)
	}
	return names
}

// dead makes a file, checks that its object is there, and purges it.
func (p *process) dead(m member, name string) (object string) {
	p.t.Helper()
	before := p.objects()
	id := p.kept(m, name, noise(5*chunk))
	for _, o := range p.objects() {
		if !slices.Contains(before, o) {
			object = o
		}
	}
	if object == "" {
		p.t.Fatal("the file made no object")
	}
	ctx := context.Background()
	if err := p.drive.Trash(ctx, p.ids[m.name], id); err != nil {
		p.t.Fatal(err)
	}
	if err := p.drive.Purge(ctx, p.ids[m.name], id, false); err != nil {
		p.t.Fatal(err)
	}
	if !slices.Contains(p.objects(), object) {
		p.t.Fatal("the core removed an object")
	}
	return object
}

func (p *process) owing() bool {
	p.t.Helper()
	is, err := p.drive.Owing(context.Background())
	if err != nil {
		p.t.Fatal(err)
	}
	return is
}

func (p *process) sweep(want bool) {
	p.t.Helper()
	if err := p.srv.Sweep(context.Background()); (err == nil) != want {
		p.t.Fatalf("the sweep: %v", err)
	}
}

func (p *process) begun(object string) storage.Upload {
	p.t.Helper()
	u, err := p.bucket.Begin(context.Background(), object)
	if err == nil {
		err = u.Part(context.Background(), 1, []byte("part"))
	}
	if err != nil {
		p.t.Fatal(err)
	}
	return u
}

// TestASweepRemovesWhatIsDead: a purged file's object and a dead upload's
// parts go, each made for real and there before. What is alive stays: a file,
// an old content of one, an upload being sent, a young try, and what is not
// the drive's. Inside the grace the core remembers them; an object no content
// has is said and left.
func TestASweepRemovesWhatIsDead(t *testing.T) {
	p, _ := sweeper(t, time.Hour)
	ctx, vera := context.Background(), p.member("vera")
	file := p.kept(vera, "kept.txt", noise(10))
	if a := p.send(vera, coredrive.Upload{Name: "kept.txt", File: file}, noise(20)); a.status != 200 {
		t.Fatalf("a newer content: %d %s", a.status, a.body)
	}
	stays := p.objects()
	gone := p.dead(vera, "gone.txt")
	slow := &slowBody{first: noise(3 * chunk), sent: make(chan struct{}), more: make(chan struct{})}
	r := p.put(ctx, vera, p.ticket(vera, coredrive.Upload{Name: "sent", Size: 5 * chunk}), slow, 5*chunk)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if res, err := p.client.Do(r); err == nil {
			_ = res.Body.Close()
		}
	}()
	defer func() { close(slow.more); <-ended }()
	<-slow.sent
	p.until("the upload that is sent", func() bool { return len(p.uploads()) == 1 }, func() string { return p.logs.String() })
	sending := p.uploads()[0]

	nobodys := strings.Repeat("2a", 26)
	strange := nobodys[:51] + "z" // 32 bytes never end so
	old, young, odd := "try-"+rand.Text(), "try-"+rand.Text(), "try-"+rand.Text()
	p.bucket.Clock(func() time.Time { return time.Now().Add(-2 * time.Hour) })
	p.begun(old)
	p.begun("backup.tar") // another program's, however old
	p.bucket.Clock(func() time.Time { return time.Now().Add(2 * time.Hour) })
	p.begun(odd) // no clock says that
	p.bucket.Clock(time.Now)
	p.begun(young)
	p.begun(gone)
	p.begun(gone) // an object can have several
	p.begun(nobodys)
	p.begun(strange)
	for _, o := range []string{nobodys, "notes.txt"} {
		if err := p.bucket.Put(ctx, o, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	p.sweep(true)

	want := []string{sending, young, odd, strange, "backup.tar"}
	got := p.uploads()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("unfinished after it: %q\nwant %q", got, want)
	}
	want, got = append(stays, nobodys, "notes.txt"), p.objects()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("objects after it: %q\nwant %q", got, want)
	}
	if !p.owing() {
		t.Error("the row went before its grace was over")
	}
	if s := p.logs.String(); !strings.Contains(s, `objects that no content has; they are left" objects=1 `) || !strings.Contains(s, nobodys) || !strings.Contains(s, odd) {
		t.Errorf("it did not say what it left:\n%s", s)
	}
}

// TestEveryUploadOfANameIsAborted: an object's uploads can go on over the
// pages of the bucket's list.
func TestEveryUploadOfANameIsAborted(t *testing.T) {
	limits := coredrive.DefaultLimits()
	limits.Chunk = chunk
	p := newProcessWith(t, limits, quick(), func(s storage.Store) storage.Store { return s.(*memory.Store).Pages(2) })
	dead := p.dead(p.member("vera"), "f")
	for range 5 {
		p.begun(dead)
	}
	if n := len(p.uploads()); n != 5 {
		t.Fatalf("%d uploads were begun", n)
	}
	p.sweep(true)
	if u := p.uploads(); len(u) != 0 {
		t.Errorf("one sweep left %d of them", len(u))
	}
}

// TestADeadContentIsForgottenOnTheBucketsWord: after the grace, in the sweep
// that sees no upload of its name and hears that there is no object; and not
// in one that just aborted an upload, whose list was cut short, or that could
// not remove it. One that is refused keeps back no other.
func TestADeadContentIsForgottenOnTheBucketsWord(t *testing.T) {
	for name, c := range map[string]struct {
		before func(p *process, r *refusing, object string)
		after  func(p *process, r *refusing)
		fine   bool // the first sweep fails at nothing
	}{
		"nothing in the way":    {fine: true},
		"an upload of its name": {before: func(p *process, _ *refusing, o string) { p.begun(o) }, fine: true},
		"an abort refused": {before: func(p *process, r *refusing, o string) { p.begun(o); r.set(func() { r.noAbort = true }) },
			after: func(_ *process, r *refusing) { r.set(func() { r.noAbort = false }) }},
		"no list": {before: func(_ *process, r *refusing, _ string) { r.set(func() { r.noList = true }) },
			after: func(_ *process, r *refusing) { r.set(func() { r.noList = false }) }},
		"whose it is not said": {before: func(p *process, _ *refusing, o string) {
			p.begun(o)
			p.line.mu.Lock()
			p.line.unsaid = true
			p.line.mu.Unlock()
		}, after: func(p *process, _ *refusing) { p.line.mu.Lock(); p.line.unsaid = false; p.line.mu.Unlock() }},
		"a removal refused": {before: func(_ *process, r *refusing, o string) { r.set(func() { r.object = o }) },
			after: func(_ *process, r *refusing) { r.set(func() { r.object = "" }) }},
		"a removal that is not one": {before: func(_ *process, r *refusing, o string) { r.set(func() { r.lies = o }) },
			after: func(_ *process, r *refusing) { r.set(func() { r.lies = "" }) }},
		"no measure": {before: func(_ *process, r *refusing, _ string) { r.set(func() { r.noLength = true }) },
			after: func(_ *process, r *refusing) { r.set(func() { r.noLength = false }) }},
	} {
		t.Run(name, func(t *testing.T) {
			p, r := sweeper(t, 0)
			vera := p.member("vera")
			first := p.dead(vera, "first")
			other := p.dead(vera, "other") // by ID after the one in question
			if c.before != nil {
				c.before(p, r, first)
			}
			p.sweep(c.fine)
			if slices.Contains(p.objects(), other) {
				t.Error("one content held up another")
			}
			if waits := c.before != nil; p.owing() != waits {
				t.Fatalf("a row is left: %v, want %v\n%s", !waits, waits, p.logs)
			}
			if c.after != nil {
				c.after(p, r)
			}
			p.sweep(true)
			if c.before != nil && c.after != nil {
				p.sweep(true) // the first after the fault may be the one that aborts
			}
			if p.owing() || len(p.objects()) != 0 || len(p.uploads()) != 0 {
				t.Errorf("left: rows %v, objects %q, uploads %q\n%s", p.owing(), p.objects(), p.uploads(), p.logs)
			}
		})
	}
}

// TestAWriteThatLandsLateIsRemoved: the bucket had taken the finish of an
// upload whose sender is dead by now. The sweep in between finds nothing and
// forgets nothing; the one after the write lands removes it.
func TestAWriteThatLandsLateIsRemoved(t *testing.T) {
	p, _ := sweeper(t, 2*time.Second)
	vera := p.member("vera")
	arrived, release := p.bucket.Hold()
	ctx, gone := context.WithCancel(context.Background())
	defer gone()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if res, err := p.client.Do(p.put(ctx, vera, p.ticket(vera, coredrive.Upload{Name: "f", Size: 10}), strings.NewReader("0123456789"), 10)); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-arrived
	p.stop() // the sender is gone, and gave the upload up
	<-ended
	p.until("a dead content", p.owing, func() string { return p.logs.String() })
	next := p.again()
	next.sweep(true)
	if len(p.objects()) != 0 || !p.owing() {
		t.Fatalf("before the write landed: objects %q, a row %v", p.objects(), p.owing())
	}
	release()
	p.until("the late write", func() bool { return len(p.objects()) == 1 }, func() string { return "no object" })
	p.until("the last of it", func() bool { time.Sleep(200 * time.Millisecond); next.sweep(true); return !p.owing() }, func() string { return next.logs.String() })
	if len(p.objects()) != 0 {
		t.Errorf("the row went and the object stays: %q", p.objects())
	}
}

// TestADriveTurnedOffIsStillSwept: the process is wanted while the bucket is
// owed a delete, is given the bucket and no transfer, and is not wanted once
// the last one is gone, which the core is told to look at.
func TestADriveTurnedOffIsStillSwept(t *testing.T) {
	p, _ := sweeper(t, 0)
	ctx, vera := context.Background(), p.member("vera")
	file := p.kept(vera, "stays", noise(10))
	wanted := func(want bool, when string) {
		t.Helper()
		if is, err := driveWanted(ctx, p.sw, p.drive); err != nil || is != want {
			t.Errorf("%s: wanted %v, %v", when, is, err)
		}
	}
	wanted(true, "on")
	turn := func(on bool) {
		t.Helper()
		if err := p.sw.Set(ctx, on); err != nil {
			t.Fatal(err)
		}
	}
	turn(false)
	wanted(false, "off, nothing dead")
	if _, st, err := p.ask.Settings(ctx); err != nil || st != hostdrive.Unavailable {
		t.Errorf("the settings with nothing owed: %q, %v", st, err)
	}
	if _, st, err := p.ask.Owed(ctx, hostdrive.OwedAsk{Begin: true}); err != nil || st != hostdrive.Unavailable {
		t.Errorf("what is owed, when nothing is: %q, %v", st, err)
	}
	turn(true)
	p.dead(vera, "a")
	p.dead(vera, "b")
	turn(false)
	wanted(true, "off, two dead")
	if _, st, err := p.ask.Settings(ctx); err != nil || st != hostdrive.OK {
		t.Errorf("the settings to sweep with: %q, %v", st, err)
	}
	if a := p.do(p.get(vera, file)); a.status != 503 {
		t.Errorf("a download with the drive off: %d", a.status)
	}
	p.looks.Store(0)
	p.sweep(true)
	wanted(false, "off, all swept")
	if n := p.looks.Load(); n != 1 {
		t.Errorf("the core looked %d times, want once, after the last", n)
	}
	if o := p.objects(); len(o) != 1 {
		t.Errorf("the file that stays, and nothing else: %q", o)
	}
	turn(true)
	if a := p.do(p.get(vera, file)); a.status != 200 {
		t.Errorf("a download when it is on again: %d %s", a.status, a.body)
	}
}

// TestALookAfterWhatCanLeaveADeleteOwed: the core's pass, and an upload given
// up by a process that was told to stop.
func TestALookAfterWhatCanLeaveADeleteOwed(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	looks := 0
	if _, err := (tidied{d.drive, func(context.Context) { looks++ }}).Tidy(ctx); err != nil || looks != 1 {
		t.Errorf("after the pass: %d looks, %v", looks, err)
	}
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	c, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: d.request(cookie, csrf), Ticket: d.begin(t, "vera", cookie, "a")})
	if err != nil || st != hostdrive.OK {
		t.Fatal(st, err)
	}
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	if st, err := d.ask.Abort(ctx, hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}); err != nil || st != hostdrive.OK {
		t.Fatal(st, err)
	}
	if n := d.looks.Load(); n != 1 {
		t.Errorf("after the upload was given up: %d looks", n)
	}
}

// TestTheProcessSweepsByItself: at its start, again after one that failed, and
// what died in between; and an upload whose sender is long gone is ended by
// the sweep's own first question.
func TestTheProcessSweepsByItself(t *testing.T) {
	limits := coredrive.DefaultLimits()
	limits.Chunk, limits.Grace, limits.Lease = chunk, 0, 0
	times := quick()
	times.Sweep, times.Retry = 40*time.Millisecond, 10*time.Millisecond
	p := newProcessWith(t, limits, times, nil)
	vera := p.member("vera")
	p.bucket.Down(errors.New("no route"))
	p.until("a sweep that failed", func() bool { return strings.Contains(p.logs.String(), "a part of the sweep failed") || !p.owing() }, func() string { return p.logs.String() })
	p.bucket.Down(nil)
	cookie := vera.cookie
	c, st, err := p.ask.Claim(context.Background(), hostdrive.ClaimAsk{Request: p.request(cookie, vera.csrf), Ticket: p.ticket(vera, coredrive.Upload{Name: "left", Size: 9})})
	if err != nil || st != hostdrive.OK {
		t.Fatal(st, err)
	}
	p.begun(c.Object)
	p.until("the parts of a sender that is gone", func() bool { return len(p.uploads()) == 0 && !p.owing() }, func() string { return p.logs.String() })
	p.holdsReserved("vera", 0)
}
