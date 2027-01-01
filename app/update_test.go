package app

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail"
	relnotice "github.com/yongjohnlee80/autopanel/internal/notice" // the package's own notice is a severity (checks.go)
)

// noNotice keeps every core a test starts away from the project's host.
func init() { noticeBase = "http://127.0.0.1:1/" }

// keptSettings is a store of settings in memory. audited are the keys a
// person set, kept the ones AutoPanel noted down.
type keptSettings struct {
	mu            sync.Mutex
	m             map[string]string
	audited, kept []string
	fail          error
}

func (k *keptSettings) Setting(_ context.Context, key string) (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[key]
	return v, ok, nil
}

func (k *keptSettings) PutSetting(_ context.Context, key, v string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[key], k.audited = v, append(k.audited, key)
	return nil
}

func (k *keptSettings) Keep(_ context.Context, notes ...[2]string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil {
		return k.fail
	}
	for _, n := range notes {
		k.m[n[0]], k.kept = n[1], append(k.kept, n[0])
	}
	return nil
}

// site is a release's page, and what was asked of it.
type site struct {
	mu       sync.Mutex
	raw, sig []byte
	status   int
	asked    []*http.Request
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, r)
	switch {
	case s.status != 0:
		w.WriteHeader(s.status)
	case r.URL.Path == "/"+relnotice.File:
		_, _ = w.Write(s.raw)
	case r.URL.Path == "/"+relnotice.SigFile:
		_, _ = w.Write(s.sig)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *site) asks() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.asked) }

type updateBench struct {
	*updates
	st    *keptSettings
	site  *site
	key   ed25519.PrivateKey
	clock time.Time
}

func newUpdateBench(t *testing.T, running string) *updateBench {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &updateBench{st: &keptSettings{m: map[string]string{}}, site: &site{}, key: key, clock: time.Unix(1_800_000_000, 0)}
	srv := httptest.NewServer(b.site)
	t.Cleanup(srv.Close)
	b.updates = &updates{st: b.st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), keys: []ed25519.PublicKey{pub},
		base: srv.URL + "/", client: srv.Client(), now: func() time.Time { return b.clock }}
	b.restart(t)
	was := Version
	Version = running
	t.Cleanup(func() { Version = was })
	return b
}

// restart reads what the store holds, as a core's start does.
func (b *updateBench) restart(t *testing.T) {
	t.Helper()
	u, err := loadUpdates(context.Background(), &updates{st: b.st, log: b.log, keys: b.keys, base: b.base, client: b.client, now: b.now})
	if err != nil {
		t.Fatal(err)
	}
	b.updates = u
}

// publish puts a release's notice on the site.
func (b *updateBench) publish(t *testing.T, version string, at int64, titles ...string) {
	t.Helper()
	n := relnotice.Notice{Version: version, Published: at}
	for _, title := range titles {
		n.News = append(n.News, relnotice.Item{Kind: "release", Title: title, At: at})
	}
	raw, err := relnotice.Encode(n)
	if err != nil {
		t.Fatal(err)
	}
	b.site.mu.Lock()
	defer b.site.mu.Unlock()
	b.site.raw, b.site.sig, b.site.status = raw, relnotice.Sign(raw, b.key), 0
}

func (b *updateBench) mustCheck(t *testing.T) Update {
	t.Helper()
	got, err := b.check(context.Background(), struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestANewerReleaseIsSaidAndKeptOverARestart(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	ctx := context.Background()
	if got, err := b.get(ctx, struct{}{}); err != nil || got != (Update{Running: "v0.2.20", Check: true}) {
		t.Fatalf("before any check: %+v, %v", got, err)
	}
	if n, _ := b.news(ctx, struct{}{}); n.Held || n.Items == nil {
		t.Fatalf("the news before any check: %+v", n)
	}
	b.publish(t, "v0.2.21", 100, "it is out")
	want := Update{Running: "v0.2.20", Newest: "v0.2.21", Newer: true, Published: 100, CheckedAt: b.clock.Unix(), Check: true}
	if got := b.mustCheck(t); got != want {
		t.Fatalf("got %+v; want %+v", got, want)
	}
	for _, r := range b.site.asked {
		if r.UserAgent() != "autopanel" || r.URL.RawQuery != "" || strings.Contains(r.URL.String(), "0.2.20") {
			t.Errorf("the request says something of the host: %s, %v", r.URL, r.Header)
		}
	}
	b.restart(t)
	if got, _ := b.get(ctx, struct{}{}); got != want {
		t.Errorf("after a restart: %+v; want %+v", got, want)
	}
	if n, _ := b.news(ctx, struct{}{}); !n.Held || len(n.Items) != 1 || n.Items[0].Title != "it is out" {
		t.Errorf("the news: %+v", n)
	}
	if len(b.st.audited) != 0 {
		t.Errorf("the check wrote %v to the audit log", b.st.audited)
	}
	Version = "v0.2.21"
	if got, _ := b.get(ctx, struct{}{}); got.Newer || got.Newest != "v0.2.21" {
		t.Errorf("once upgraded: %+v", got)
	}
}

// What is not believed changes nothing that is held, and is said.
func TestANoticeThatIsNotBelievedChangesNothing(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	b.publish(t, "v0.2.21", 100, "it is out")
	held := b.mustCheck(t)
	_, stranger, _ := ed25519.GenerateKey(nil)
	for name, c := range map[string]struct {
		do   func()
		why  string
		seen bool // the host answered
	}{
		"signed by a stranger": {func() { b.publish(t, "v0.2.22", 200); b.site.sig = relnotice.Sign(b.site.raw, stranger) }, noticeUnsigned, true},
		"altered": {func() {
			b.publish(t, "v0.2.22", 200)
			b.site.raw = []byte(strings.Replace(string(b.site.raw), "22", "23", 1))
		}, noticeUnsigned, true},
		"no notice":   {func() { b.site.status = http.StatusNotFound }, noticeNone, true},
		"a failure":   {func() { b.site.status = http.StatusBadGateway }, noticeUnreachable, false},
		"no shape":    {func() { b.site.raw = []byte("{}"); b.site.sig = relnotice.Sign(b.site.raw, b.key); b.site.status = 0 }, noticeMalformed, true},
		"without end": {func() { b.publish(t, "v0.2.22", 200); b.site.raw = make([]byte, relnotice.MaxBytes+1) }, noticeMalformed, true},
		"an older":    {func() { b.publish(t, "v0.2.19", 50) }, "", true},
	} {
		c.do()
		b.clock = b.clock.Add(time.Minute)
		want := held
		want.Error = c.why
		if c.seen {
			want.CheckedAt = b.clock.Unix()
		}
		got := b.mustCheck(t)
		if got != want {
			t.Errorf("%s: %+v; want %+v", name, got, want)
		}
		held.CheckedAt = got.CheckedAt
	}
	b.publish(t, "v0.2.22", 200)
	if got := b.mustCheck(t); got.Newest != "v0.2.22" || got.Error != "" {
		t.Errorf("a good one afterwards: %+v", got)
	}
}

func TestANoticeEditedInTheStoreIsNotBelieved(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	b.publish(t, "v0.2.21", 100, "it is out")
	b.mustCheck(t)
	for _, edited := range []string{"{", "{}", `{"raw":"e30=","sig":"eA=="}`} {
		b.st.m[noticeSetting] = edited
		b.restart(t)
		if got, _ := b.get(context.Background(), struct{}{}); got.Newest != "" || got.Newer || !b.due() {
			t.Errorf("%s: %+v, due %v", edited, got, b.due())
		}
	}
}

func TestOffNothingLeavesTheHost(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.publish(t, "v0.2.21", 100)
	if got, err := b.set(ctx, UpdateSet{Check: false}); err != nil || got.Check {
		t.Fatalf("off: %+v, %v", got, err)
	}
	if _, err := b.check(ctx, struct{}{}); !errors.Is(err, errUpdateOff) {
		t.Errorf("asked while off: %v", err)
	}
	b.restart(t)
	done := make(chan struct{})
	go func() { b.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	if n := b.site.asks(); n != 0 {
		t.Fatalf("%d requests while off", n)
	}
	// On again: the loop asks at once.
	if _, err := b.set(ctx, UpdateSet{Check: true}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got, _ := b.get(ctx, struct{}{}); got.Newer {
			break
		}
		if time.Now().After(end) {
			t.Fatal("turned on, it did not ask")
		}
	}
	cancel()
	<-done
	if len(b.st.audited) != 2 {
		t.Errorf("audited %v; want the two changes of the setting", b.st.audited)
	}
}

// slowFirst holds the first request until it is let go or given up, and
// counts every one.
type slowFirst struct {
	http.RoundTripper
	n           atomic.Int32
	out         atomic.Int32 // requests that have not come back
	asked, free chan struct{}
}

func (s *slowFirst) RoundTrip(r *http.Request) (*http.Response, error) {
	s.out.Add(1)
	defer s.out.Add(-1)
	if s.n.Add(1) == 1 {
		close(s.asked)
		select {
		case <-s.free:
		case <-r.Context().Done():
			time.Sleep(20 * time.Millisecond) // it takes a moment to be given up
			return nil, r.Context().Err()
		}
	}
	return s.RoundTripper.RoundTrip(r)
}

// TestTurnedOffUnderAFetch: a fetch that began while the check was on asks for
// nothing more once turning it off has answered, and says nothing of the
// notice.
func TestTurnedOffUnderAFetch(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	ctx := context.Background()
	b.publish(t, "v0.2.21", 100)
	slow := &slowFirst{RoundTripper: http.DefaultTransport, asked: make(chan struct{}), free: make(chan struct{})}
	b.client = &http.Client{Transport: slow}
	ended := make(chan error, 1)
	go func() { _, err := b.check(ctx, struct{}{}); ended <- err }()
	<-slow.asked
	off := make(chan error, 1)
	go func() {
		got, err := b.set(ctx, UpdateSet{Check: false})
		if n := slow.out.Load(); err == nil && n != 0 {
			err = fmt.Errorf("it answered with %d requests on their way", n)
		}
		if err == nil && (got.Check || got.Error != "" || got.CheckedAt != 0) {
			err = fmt.Errorf("it answered %+v", got)
		}
		off <- err
	}()
	select {
	case err := <-off:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("turning it off waits for an answer that does not come")
	}
	n := slow.n.Load()
	close(slow.free)
	if err := <-ended; !errors.Is(err, errUpdateOff) {
		t.Errorf("the check that ran: %v; want it refused as off", err)
	}
	time.Sleep(30 * time.Millisecond)
	if n != 1 || slow.n.Load() != 1 {
		t.Errorf("%d requests when it was off, %d at the end; want the one that had begun", n, slow.n.Load())
	}
}

func TestTheCheckIsDueOnceADay(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	if !b.due() {
		t.Error("never checked, and not due")
	}
	b.publish(t, "v0.2.21", 100)
	b.mustCheck(t)
	b.restart(t)
	at := b.clock
	for after, want := range map[time.Duration]bool{0: false, 23 * time.Hour: false, 24 * time.Hour: true, -time.Hour: true} {
		b.clock = at.Add(after)
		if b.due() != want {
			t.Errorf("%v after an answer: due = %v", after, !want)
		}
	}
	// Nobody answered: it is still due, and is tried at the next look.
	b.clock = at.Add(25 * time.Hour)
	b.site.status = http.StatusServiceUnavailable
	b.mustCheck(t)
	if !b.due() {
		t.Error("a check nobody answered counted as one")
	}
}

func TestACallerWhoLeavesSaysNothingOfTheNotice(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.fetch(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("fetch = %v", err)
	}
	if got, _ := b.get(context.Background(), struct{}{}); got.Error != "" || got.CheckedAt != 0 {
		t.Errorf("it left %+v", got)
	}
}

func TestANoticeTheStoreCouldNotKeepIsNotHeld(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	b.publish(t, "v0.2.21", 100)
	b.st.fail = errors.New("the disk is full")
	if _, err := b.check(context.Background(), struct{}{}); !errors.Is(err, b.st.fail) {
		t.Fatalf("check = %v", err)
	}
	if got, _ := b.get(context.Background(), struct{}{}); got.Newest != "" || got.CheckedAt != 0 {
		t.Errorf("it is held all the same: %+v", got)
	}
}

func TestWithNoKeyNothingIsAsked(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	b.updates.keys = nil
	if got := b.mustCheck(t); got.Error != noticeNoKey || b.site.asks() != 0 {
		t.Errorf("%+v after %d requests", got, b.site.asks())
	}
}

func TestARedirectIsFollowedOnlyToGitHubsHosts(t *testing.T) {
	for to, want := range map[string]bool{
		"https://github.com/x": true, "https://release-assets.githubusercontent.com/x?y": true,
		"http://github.com/x": false, "https://github.com.example.org/x": false, "https://example.org/x": false,
		"https://github.com:8443/x": false, "https://raw.githubusercontent.com/x": false,
	} {
		u, _ := url.Parse(to)
		if mayFetch(u, noticeHosts) != want {
			t.Errorf("%s: want %v", to, want)
		}
	}
	away := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	defer away.Close()
	b := newUpdateBench(t, "v0.2.20")
	from := httptest.NewServer(http.RedirectHandler(away.URL, http.StatusFound))
	defer from.Close()
	b.updates.base, b.updates.client = from.URL+"/", noticeClient(noticeHosts)
	if got := b.mustCheck(t); got.Error != noticeUnreachable {
		t.Errorf("a redirect elsewhere: %+v", got)
	}
}

// TestTheMailServerStandsInTheAnswer: and what cannot be read of it takes
// nothing from what is known of a release.
func TestTheMailServerStandsInTheAnswer(t *testing.T) {
	b := newUpdateBench(t, "v0.2.20")
	ctx := context.Background()
	said := func() string {
		t.Helper()
		u, err := b.get(ctx, struct{}{})
		if err != nil || u.Running != "v0.2.20" || !u.Check {
			t.Fatalf("%+v, %v", u, err)
		}
		raw, err := json.Marshal(u.Mail)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, tc := range []struct {
		stands *mail.Standing
		err    error
		want   string
	}{
		{nil, nil, "null"},
		{&mail.Standing{Unread: true}, errors.New("the store is away"), `{"runs":"","pinned":"","offer":"","unread":true}`},
		{&mail.Standing{Runs: "v1", Pinned: "v2", Offer: "version"}, nil, `{"runs":"v1","pinned":"v2","offer":"version"}`},
	} {
		b.updates.mail = func(context.Context) (*mail.Standing, error) { return tc.stands, tc.err }
		if got := said(); got != tc.want {
			t.Errorf("%+v, %v: %s; want %s", tc.stands, tc.err, got, tc.want)
		}
	}
}
