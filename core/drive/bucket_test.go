package drive_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/drive/format"
)

// box is a vault in memory that can be locked, and can fail one name's put.
type box struct {
	mu     sync.Mutex
	m      map[string][]byte
	locked bool
	fails  string
}

func (b *box) Put(_ context.Context, name string, v []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.locked:
		return drive.ErrLocked
	case b.fails == name:
		return errors.New("the disk is full")
	}
	b.m[name] = bytes.Clone(v)
	return nil
}

func (b *box) Get(_ context.Context, name string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.locked {
		return nil, drive.ErrLocked
	}
	v, ok := b.m[name]
	if !ok {
		return nil, drive.ErrNoSecret
	}
	return bytes.Clone(v), nil
}

// prober is a Prober that records what it was given, and answers what it is
// told to; during runs while a bucket is being tried.
type prober struct {
	got    []drive.Settings
	err    error
	during func()
}

func (p *prober) Probe(_ context.Context, s drive.Settings) error {
	p.got = append(p.got, s)
	if p.during != nil {
		p.during()
	}
	return p.err
}

func (r *rig) buckets(sw drive.Switch, p drive.Prober) *drive.Buckets {
	return drive.NewBuckets(&box{m: map[string][]byte{}}, r.drives(), p, sw)
}

func aBucket() drive.Bucket {
	return drive.Bucket{Endpoint: "https://s3.example.com", Region: "auto", Name: "files", KeyID: "id"}
}

// TestABucketIsTriedAndKept: the settings with the drive's key are tried
// first and kept after; the key is made once and outlives every set; the
// generation rises at each; and what is refused leaves what was there.
func TestABucketIsTriedAndKept(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		p, v := &prober{}, &box{m: map[string][]byte{}}
		b := drive.NewBuckets(v, r.drives(), p, &lever{})
		_, err := b.Settings(r.ctx)
		r.is(err, drive.ErrNoBucket)

		// The first try fails: nothing is set, and the key it was tried with
		// is the one the next set takes.
		p.err = drive.ErrProbe
		_, err = b.Set(r.ctx, aBucket(), "secret-one")
		r.is(err, drive.ErrProbe)
		_, err = b.Settings(r.ctx)
		r.is(err, drive.ErrNoBucket)
		p.err = nil
		_, err = b.Set(r.ctx, aBucket(), "secret-one")
		r.must(err)
		first, err := b.Settings(r.ctx)
		r.must(err)
		if first.Bucket != aBucket() || first.Secret != "secret-one" || first.Generation != 1 || first.KeyGen != 1 || len(first.Key) != format.KeySize ||
			!bytes.Equal(first.Key, p.got[0].Key) || !bytes.Equal(first.Key, p.got[1].Key) || bytes.Equal(first.Key, make([]byte, format.KeySize)) {
			t.Fatalf("kept %+v; tried with %+v", first, p.got)
		}

		// A new key of the bucket's: the drive's own key stays.
		next := aBucket()
		next.KeyID = "id2"
		_, err = b.Set(r.ctx, next, "secret-two")
		r.must(err)
		second, err := b.Settings(r.ctx)
		r.must(err)
		if second.KeyID != "id2" || second.Secret != "secret-two" || second.Generation != 2 || !bytes.Equal(second.Key, first.Key) || second.KeyGen != 1 {
			t.Fatalf("after a new key: %+v", second)
		}
		// Refused: by the try, by the vault, and while it is locked.
		p.err = drive.ErrProbe
		_, err = b.Set(r.ctx, next, "secret-three")
		r.is(err, drive.ErrProbe)
		p.err, v.fails = nil, "drive/bucket"
		if _, err = b.Set(r.ctx, next, "secret-three"); err == nil {
			t.Fatal("a set the vault could not keep")
		}
		v.fails, v.locked = "", true
		tried := len(p.got)
		_, err = b.Set(r.ctx, next, "secret-three")
		r.is(err, drive.ErrLocked)
		if len(p.got) != tried {
			t.Error("a bucket was tried with the vault locked")
		}
		v.locked = false
		if now, err := b.Settings(r.ctx); err != nil || now.Secret != "secret-two" || now.Generation != 2 {
			t.Fatalf("after the refusals: %+v, %v", now, err)
		}
	})
}

// TestTheBucketIsNotLeftWhileItHoldsContents: with a content in any state
// only the key changes; with none, another place is taken with the drive off
// alone; and an upload begun while the new place is tried is found.
func TestTheBucketIsNotLeftWhileItHoldsContents(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		p, sw := &prober{}, &lever{}
		b := r.buckets(sw, p)
		_, err := b.Set(r.ctx, aBucket(), "s")
		r.must(err)
		moved := map[string]func(*drive.Bucket){
			"the endpoint":   func(b *drive.Bucket) { b.Endpoint = "https://s3.example.net" },
			"the region":     func(b *drive.Bucket) { b.Region = "eu" },
			"the bucket":     func(b *drive.Bucket) { b.Name = "others" },
			"the path style": func(b *drive.Bucket) { b.PathStyle = true },
		}
		refused := func(state string, want error) {
			t.Helper()
			for name, change := range moved {
				next, tried := aBucket(), len(p.got)
				change(&next)
				if _, err := b.Set(r.ctx, next, "s"); !errors.Is(err, want) {
					t.Errorf("%s, %s changed: %v, want %v", state, name, err, want)
				}
				if len(p.got) != tried {
					t.Errorf("%s, %s: tried all the same", state, name)
				}
			}
			next := aBucket()
			next.KeyID = "rotated"
			if _, err := b.Set(r.ctx, next, "s2"); err != nil {
				t.Errorf("%s: a new key: %v", state, err)
			}
			if _, err := b.Set(r.ctx, aBucket(), "s"); err != nil {
				t.Errorf("%s: the key back: %v", state, err)
			}
		}
		sw.on = true
		refused("the drive on", drive.ErrBucketOn)
		sw.on = false

		ticket, err := r.begin("ann", drive.Upload{Name: "a", Size: 4})
		r.must(err)
		refused("pending", drive.ErrBucketInUse)
		c, err := r.d.Claim(r.ctx, ticket, r.who("ann"), r.session("ann"))
		r.must(err)
		refused("sending", drive.ErrBucketInUse)
		f, err := r.commit(c)
		r.must(err)
		refused("whole", drive.ErrBucketInUse)
		r.must2(r.commit(r.sent("ann", drive.Upload{File: f.ID, Size: 5})))
		refused("kept and whole", drive.ErrBucketInUse)
		r.must(r.d.Trash(r.ctx, r.who("ann"), f.ID))
		r.must(r.d.Purge(r.ctx, r.who("ann"), f.ID, false))
		refused("dead", drive.ErrBucketInUse)

		// Gone, each after its grace: then the place changes, and is tried.
		r.pass(r.limits().Grace * 3)
		for id := c.Content; id <= c.Content+1; id++ {
			r.must(r.d.Gone(r.ctx, id))
		}
		p.during = func() { // begun as the drive was being turned off
			p.during = nil
			r.must2(r.begin("ann", drive.Upload{Name: "late", Size: 1}))
		}
		next := aBucket()
		next.Name = "others"
		_, err = b.Set(r.ctx, next, "s")
		r.is(err, drive.ErrBucketInUse)
		r.pass(r.limits().Ticket * 2)
		r.must2(r.d.Expire(r.ctx))
		r.pass(r.limits().Grace * 3)
		r.must(r.d.Gone(r.ctx, c.Content+2))
		_, err = b.Set(r.ctx, next, "s")
		r.must(err)
		if s, err := b.Settings(r.ctx); err != nil || s.Name != "others" {
			t.Fatalf("the other bucket: %+v, %v", s, err)
		}
	})
}

// TestTheSettingsOfABucket: what is taken, what is refused, and that no
// refusal repeats the secret.
func TestTheSettingsOfABucket(t *testing.T) {
	r := rigs(t, drive.DefaultLimits())["sqlite"]
	const secret = "S3cr3t-value"
	set := func(change func(*drive.Bucket), secret string) (drive.Bucket, error) {
		b := aBucket()
		change(&b)
		return r.buckets(&lever{}, &prober{}).Set(r.ctx, b, secret)
	}
	for in, want := range map[string]string{
		"https://S3.Example.com/":  "https://s3.example.com",
		"https://s3.example.com:9": "https://s3.example.com:9",
		"http://127.0.0.1:3900":    "http://127.0.0.1:3900",
		"http://[::1]:3900":        "http://[::1]:3900",
		"https://192.0.2.7":        "https://192.0.2.7",
	} {
		got, err := set(func(b *drive.Bucket) { b.Endpoint, b.PathStyle = in, true }, secret)
		if err != nil || got.Endpoint != want {
			t.Errorf("%s: kept as %q, %v; want %q", in, got.Endpoint, err, want)
		}
	}
	for _, in := range []string{"", "s3.example.com", "ftp://s3.example.com", "http://s3.example.com", "http://localhost:3900", "http://192.0.2.7", "http://10.0.0.7",
		"https://user:pass@s3.example.com", "https://s3.example.com/bucket", "https://s3.example.com?x=1", "https://", "https://s3.example.com#x"} {
		if _, err := set(func(b *drive.Bucket) { b.Endpoint, b.PathStyle = in, true }, secret); !errors.Is(err, drive.ErrBadBucket) {
			t.Errorf("the endpoint %q: %v", in, err)
		}
	}
	for name, change := range map[string]func(*drive.Bucket){
		"an address without path style": func(b *drive.Bucket) { b.Endpoint = "https://192.0.2.7" },
		"no region":                     func(b *drive.Bucket) { b.Region = "" },
		"no bucket":                     func(b *drive.Bucket) { b.Name = "" },
		"a bucket with a path":          func(b *drive.Bucket) { b.Name = "a/b" },
		"a bucket that is a host":       func(b *drive.Bucket) { b.Name = "evil.example.net:1" },
		"no key":                        func(b *drive.Bucket) { b.KeyID = "" },
		"a key of two lines":            func(b *drive.Bucket) { b.KeyID = "a\nb" },
		"a long region":                 func(b *drive.Bucket) { b.Region = strings.Repeat("r", 256) },
	} {
		if _, err := set(change, secret); !errors.Is(err, drive.ErrBadBucket) || strings.Contains(fmt.Sprint(err), secret) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, s := range []string{"", secret + " ", secret + "\n"} {
		if _, err := set(func(*drive.Bucket) {}, s); !errors.Is(err, drive.ErrBadBucket) || strings.Contains(fmt.Sprint(err), secret) {
			t.Errorf("a secret of the wrong form: %v", err)
		}
	}
}

// TestNoVerbShowsTheSecret: drive.bucket.get and drive.bucket.set answer
// where the bucket is, and neither the secret nor the drive's key.
func TestNoVerbShowsTheSecret(t *testing.T) {
	r := rigs(t, drive.DefaultLimits())["sqlite"]
	m := drive.NewModule(r.d, callers{}, &lever{})
	if _, err := call[map[string]any](t, m, "adm", "drive.bucket.get", nil); !errors.Is(err, drive.ErrNoBucket) {
		t.Fatalf("drive.bucket.get with none: %v", err)
	}
	m.SetBuckets(r.buckets(&lever{}, &prober{}))
	ask := params{"endpoint": "https://s3.example.com", "region": "auto", "bucket": "files", "key_id": "id", "secret": "S3cr3t-value"}
	set, err := call[map[string]any](t, m, "adm", "drive.bucket.set", ask)
	r.must(err)
	got, err := call[map[string]any](t, m, "adm", "drive.bucket.get", nil)
	r.must(err)
	for _, a := range []map[string]any{set, got} {
		if owed, said := a["owed"]; said { // the reading alone says what it is owed
			delete(a, "owed")
			if _, said := set["owed"]; owed != 0.0 || said {
				t.Errorf("owed: %v", owed)
			}
		}
		if len(a) != 5 || a["bucket"] != "files" || a["key_id"] != "id" || a["endpoint"] != "https://s3.example.com" || strings.Contains(fmt.Sprint(a), "S3cr3t") {
			t.Errorf("answered %v", a)
		}
	}
}

// gapped is a store and a vault whose test runs something between a set's
// last look and its write.
type gapped struct {
	drive.Store
	looks int
	then  func()
}

func (g *gapped) AnyContent(ctx context.Context) (bool, error) {
	held, err := g.Store.AnyContent(ctx)
	if g.looks++; g.looks == 2 {
		g.then()
	}
	return held, err
}

// TestNothingBeginsBetweenTheLookAndTheWrite: after a set's last look found
// the bucket empty, the drive is turned on and an upload is asked for, by the
// module's own verbs. Both wait until the new bucket is kept; and a begin
// that has looked at the switch and not yet its row is waited for in turn.
func TestNothingBeginsBetweenTheLookAndTheWrite(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw := &lever{}
		st := &gapped{Store: r.drives()}
		b := drive.NewBuckets(&box{m: map[string][]byte{}}, st, &prober{}, sw)
		m := drive.NewModule(r.d, callers{"ann": {ID: r.who("ann"), Session: r.session("ann")}, "adm": {ID: r.admin("adm")}}, sw)
		m.SetBuckets(b)
		_, err := b.Set(r.ctx, aBucket(), "s")
		r.must(err)
		began := make(chan string, 1)
		st.then = func() {
			go func() {
				if _, err := call[drive.State](t, m, "adm", "drive.set", params{"on": true}); err != nil {
					began <- err.Error()
					return
				}
				if _, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", params{"name": "f", "size": 1}); err != nil {
					began <- err.Error()
					return
				}
				s, err := b.Settings(r.ctx)
				began <- fmt.Sprint(s.Name, " ", err)
			}()
			select {
			case got := <-began:
				t.Errorf("between the look and the write: %s", got)
				began <- got
			case <-time.After(300 * time.Millisecond):
			}
		}
		next := aBucket()
		next.Name = "others"
		_, err = b.Set(r.ctx, next, "s")
		r.must(err)
		if st.looks != 2 {
			t.Fatalf("the contents were looked for %d times, want before the try and after it", st.looks)
		}
		if got := <-began; got != "others <nil>" {
			t.Errorf("the upload began over %q", got)
		}
	})
}

// slowSwitch is a switch whose next look waits after it has read.
type slowSwitch struct {
	lever
	looked, go_ chan struct{}
	once        sync.Once
}

func (s *slowSwitch) On(ctx context.Context) (bool, error) {
	on, err := s.lever.On(ctx)
	s.once.Do(func() { close(s.looked); <-s.go_ })
	return on, err
}

// TestABeginThatLookedIsWaitedFor: it saw the drive on and has no row yet.
// Turning the drive off waits for it, so the set after that finds its row.
func TestABeginThatLookedIsWaitedFor(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw := &slowSwitch{looked: make(chan struct{}), go_: make(chan struct{})}
		sw.on = true
		b := drive.NewBuckets(&box{m: map[string][]byte{}}, r.drives(), &prober{}, &sw.lever)
		m := drive.NewModule(r.d, callers{"ann": {ID: r.who("ann"), Session: r.session("ann")}, "adm": {ID: r.admin("adm")}}, sw)
		m.SetBuckets(b)
		_, err := b.Set(r.ctx, aBucket(), "s")
		r.must(err)
		began, off := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", params{"name": "f", "size": 1})
			began <- err
		}()
		<-sw.looked
		go func() { _, err := call[drive.State](t, m, "adm", "drive.set", params{"on": false}); off <- err }()
		select {
		case <-off:
			t.Error("the drive went off under a begin that had seen it on")
			off <- nil
		case <-time.After(300 * time.Millisecond):
		}
		close(sw.go_)
		r.must(<-began)
		r.must(<-off)
		next := aBucket()
		next.Name = "others"
		_, err = b.Set(r.ctx, next, "s")
		r.is(err, drive.ErrBucketInUse)
	})
}

// TestTheHostIsToldOfATurn: after the switch is written, on and off alike,
// and not when it was not: with no bucket, or a setting that can't be kept.
func TestTheHostIsToldOfATurn(t *testing.T) {
	r := rigs(t, drive.DefaultLimits())["sqlite"]
	sw := &lever{}
	m := drive.NewModule(r.d, callers{}, sw)
	var told []bool
	m.SetTurned(func(context.Context) { told = append(told, sw.on) })
	if _, err := call[drive.State](t, m, "adm", "drive.set", params{"on": true}); !errors.Is(err, drive.ErrNoBucket) {
		t.Fatal(err)
	}
	b := r.buckets(sw, &prober{})
	m.SetBuckets(b)
	r.must2(b.Set(r.ctx, aBucket(), "s"))
	for _, on := range []bool{true, false} {
		r.must2(call[drive.State](t, m, "adm", "drive.set", params{"on": on}))
	}
	sw.err = errors.New("the disk is full")
	if _, err := call[drive.State](t, m, "adm", "drive.set", params{"on": false}); err == nil {
		t.Error("a setting that was not kept")
	}
	if len(told) != 2 || !told[0] || told[1] {
		t.Errorf("the host was told %v, want on and then off", told)
	}
}

// TestABucketOfSomethingElseIsRefused before it is tried, and while that
// cannot be known.
func TestABucketOfSomethingElseIsRefused(t *testing.T) {
	ctx := context.Background()
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		p := &prober{}
		b := r.buckets(&lever{}, p)
		var failed error
		b.SetTaken(func(_ context.Context, b drive.Bucket) (bool, error) { return b.Name == "copies", failed })
		next := aBucket()
		next.Name = "copies"
		if _, err := b.Set(ctx, next, "secret"); !errors.Is(err, drive.ErrBadBucket) || len(p.got) != 0 {
			t.Errorf("the backups' bucket: %v, tried %d times", err, len(p.got))
		}
		if _, err := b.Set(ctx, aBucket(), "secret"); err != nil {
			t.Errorf("another: %v", err)
		}
		failed = errors.New("the store is away")
		if _, err := b.Set(ctx, aBucket(), "secret"); !errors.Is(err, failed) {
			t.Errorf("when it is not known: %v", err)
		}
	})
}
