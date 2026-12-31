package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

// driveAsks is the drive's process as the core meets it: the real rules over
// a real store, the browser login's own checks, and the socket between.
type driveAsks struct {
	*appFixture
	drive *coredrive.Drive
	sw    driveSwitch
	keep  *coredrive.Buckets
	ask   hostdrive.Client
	log   *bytes.Buffer
	looks atomic.Int32 // how often the core was to look whether the process runs
}

func newDriveAsks(t *testing.T) *driveAsks { return newDriveAsksWith(t, coredrive.DefaultLimits()) }

func newDriveAsksWith(t *testing.T, limits coredrive.Limits) *driveAsks {
	t.Helper()
	f := newAppCore(t)
	d := &driveAsks{appFixture: f, drive: coredrive.New(f.st.Drives(), limits, driveSessionLive),
		sw: driveSwitch{&fakeSettings{m: map[string]string{}}}, log: &bytes.Buffer{}}
	if err := d.sw.Set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	d.keep = keptBucket(t, f.st, d.sw)
	sock := filepath.Join(t.TempDir(), "core.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = hostdrive.ServeCore(l, driveCore{drive: d.drive, sw: d.sw, keep: d.keep, api: f.m, log: slog.New(slog.NewTextHandler(d.log, nil)),
			turned: func(context.Context) { d.looks.Add(1) }})
		close(done)
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })
	d.ask = hostdrive.NewClient(sock)
	return d
}

// request is a change as the app host's own page sends it.
func (d *driveAsks) request(cookie, csrf string) hostdrive.Request {
	return hostdrive.Request{Method: "PUT", Authority: webHost, Client: "203.0.113.9", Session: cookie, CSRF: csrf, Origin: webOrigin, FetchSite: "same-origin", ID: "r1"}
}

func (d *driveAsks) begin(t *testing.T, name, cookie, file string) string {
	t.Helper()
	h := auth.SessionHash(cookie)
	ticket, err := d.drive.Begin(context.Background(), d.ids[name], h[:], coredrive.Upload{Name: file, Size: 3})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

// TestAnUploadAndADownloadAskedOfTheCore: the whole life of a file by the
// socket's questions, from the claim to a read of what was committed.
func TestAnUploadAndADownloadAskedOfTheCore(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	r := d.request(cookie, csrf)
	ticket := d.begin(t, "vera", cookie, "a.txt")
	c, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: ticket})
	if err != nil || st != hostdrive.OK || c.Size != 3 || c.Object == "" || len(c.Attempt) != 16 || c.Member != d.ids["vera"] || c.Generation != 1 || c.Chunk == 0 || c.Format != coredrive.Format {
		t.Fatalf("the claim: %+v, %q, %v", c, st, err)
	}
	if _, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: ticket}); err != nil || st != hostdrive.NoUpload {
		t.Errorf("a ticket used twice: %q, %v", st, err)
	}
	word := hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}
	if gen, st, err := d.ask.Renew(ctx, word); err != nil || st != hostdrive.OK || gen != 1 {
		t.Errorf("a renewal: %q, %v", st, err)
	}
	if _, st, err := d.ask.Renew(ctx, hostdrive.AttemptAsk{Content: c.Content, Attempt: []byte("another attempt!")}); err != nil || st != hostdrive.Stopped {
		t.Errorf("another sender's renewal: %q, %v", st, err)
	}
	key := bytes.Repeat([]byte{7}, coredrive.WrappedKey)
	if _, st, err := d.ask.Commit(ctx, hostdrive.CommitAsk{AttemptAsk: word, Key: key[1:], KeyGen: 1}); err != nil || st != hostdrive.Stopped {
		t.Errorf("a commit with no key of the right length: %q, %v", st, err)
	}
	var file hostdrive.File
	for range 2 { // said again after a lost answer: the same one
		f, st, err := d.ask.Commit(ctx, hostdrive.CommitAsk{AttemptAsk: word, Key: key, KeyGen: 1})
		if err != nil || st != hostdrive.OK || f.Name != "a.txt" || f.Size != 3 || file.ID != 0 && f != file {
			t.Fatalf("the commit: %+v, %q, %v", f, st, err)
		}
		file = f
	}
	if st, err := d.ask.Abort(ctx, word); err != nil || st != hostdrive.Stopped {
		t.Errorf("an abort of what is whole: %q, %v", st, err)
	}
	// A download is a link the browser follows: the cookie, and neither an
	// origin nor a second token.
	link := hostdrive.Request{Method: "GET", Authority: webHost, Client: "203.0.113.9", Session: cookie}
	for _, content := range []int64{0, c.Content} {
		s, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: link, File: file.ID, Content: content})
		if err != nil || st != hostdrive.OK || s.Name != "a.txt" || s.Content != c.Content || s.Object != c.Object || s.Size != 3 || !bytes.Equal(s.Key, key) || s.KeyGen != 1 || s.Member != d.ids["vera"] || s.Generation != 1 {
			t.Fatalf("the read of content %d: %+v, %q, %v", content, s, st, err)
		}
	}
	for name, change := range map[string]func(r *hostdrive.Request){
		"another host":      func(r *hostdrive.Request) { r.Authority = adminHost },
		"no host":           func(r *hostdrive.Request) { r.Authority = "" },
		"a host under it":   func(r *hostdrive.Request) { r.Authority = "x." + webHost },
		"a change's method": func(r *hostdrive.Request) { r.Method = "PUT" },
		"no method":         func(r *hostdrive.Request) { r.Method = "" },
	} {
		q := link
		change(&q)
		if s, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: q, File: file.ID}); err != nil || st != hostdrive.Forbidden || s.Key != nil {
			t.Errorf("a read by %s: %q, %v", name, st, err)
		}
	}
	for _, q := range []hostdrive.Request{{Method: "HEAD", Authority: webHost}, {Method: "GET", Authority: webHost + ":443"}} {
		q.Client, q.Session = link.Client, link.Session
		if _, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: q, File: file.ID}); err != nil || st != hostdrive.OK {
			t.Errorf("%s of %s: %q, %v", q.Method, q.Authority, st, err)
		}
	}
	if _, st, _ := d.ask.Read(ctx, hostdrive.ReadAsk{Request: link, File: file.ID, Content: c.Content + 1}); st != hostdrive.NotFound {
		t.Errorf("another content of the file: %q", st)
	}
	// Another member, an administrator among them, is told what they would be
	// told of no file at all.
	ada, _ := d.signIn(t, hostgate.HostApp, "ada")
	link.Session = ada
	for _, id := range []int64{file.ID, 1 << 40} {
		if s, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: link, File: id}); err != nil || st != hostdrive.NotFound || s.Key != nil || s.Name != "" {
			t.Errorf("another member's read of %d: %+v, %q, %v", id, s, st, err)
		}
	}
}

// TestAClaimCarriesEveryCheckOfAChange: each check broken alone refuses it,
// and the ticket is still good after: a request that was refused spent
// nothing.
func TestAClaimCarriesEveryCheckOfAChange(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	other, otherCSRF := d.signIn(t, hostgate.HostApp, "neo")
	admin, adminCSRF := d.signIn(t, hostgate.HostAdmin, "ada")
	good := d.request(cookie, csrf)
	ticket := d.begin(t, "vera", cookie, "a.txt")
	for name, c := range map[string]struct {
		change func(r *hostdrive.Request)
		want   hostdrive.Status
	}{
		"no session":              {func(r *hostdrive.Request) { r.Session = "" }, hostdrive.SignIn},
		"an admin host's session": {func(r *hostdrive.Request) { r.Session, r.CSRF = admin, adminCSRF }, hostdrive.SignIn},
		"no second token":         {func(r *hostdrive.Request) { r.CSRF = "" }, hostdrive.Forbidden},
		"another's second token":  {func(r *hostdrive.Request) { r.CSRF = otherCSRF }, hostdrive.Forbidden},
		"no origin":               {func(r *hostdrive.Request) { r.Origin = "" }, hostdrive.Forbidden},
		"another site's origin":   {func(r *hostdrive.Request) { r.Origin = "https://evil.example.net" }, hostdrive.Forbidden},
		"a cross-site fetch":      {func(r *hostdrive.Request) { r.FetchSite = "cross-site" }, hostdrive.Forbidden},
		"another host":            {func(r *hostdrive.Request) { r.Authority = adminHost }, hostdrive.Forbidden},
		"another method":          {func(r *hostdrive.Request) { r.Method = "POST" }, hostdrive.Forbidden},
		"another member":          {func(r *hostdrive.Request) { r.Session, r.CSRF = other, otherCSRF }, hostdrive.NoUpload},
	} {
		r := good
		c.change(&r)
		if got, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: ticket}); err != nil || st != c.want || got.Object != "" {
			t.Errorf("%s: %+v, %q, %v; want %q", name, got, st, err, c.want)
		}
	}
	if _, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: good, Ticket: ticket}); err != nil || st != hostdrive.OK {
		t.Fatalf("the ticket after the refusals: %q, %v", st, err)
	}
}

// TestADriveTurnedOffAnswersNoTransfer: neither a claim, a renewal, a commit
// nor a read; and an upload is still given up, which frees its reservation.
func TestADriveTurnedOffAnswersNoTransfer(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	r := d.request(cookie, csrf)
	waiting := d.begin(t, "vera", cookie, "b.txt")
	c, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: d.begin(t, "vera", cookie, "a.txt")})
	if err != nil || st != hostdrive.OK {
		t.Fatalf("the claim: %q, %v", st, err)
	}
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	word := hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}
	if _, st, _ := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: waiting}); st != hostdrive.Unavailable {
		t.Errorf("a claim: %q", st)
	}
	if _, st, _ := d.ask.Renew(ctx, word); st != hostdrive.Unavailable {
		t.Errorf("a renewal: %q", st)
	}
	if _, st, _ := d.ask.Commit(ctx, hostdrive.CommitAsk{AttemptAsk: word, Key: make([]byte, coredrive.WrappedKey), KeyGen: 1}); st != hostdrive.Unavailable {
		t.Errorf("a commit: %q", st)
	}
	r.Method = "GET"
	if _, st, _ := d.ask.Read(ctx, hostdrive.ReadAsk{Request: r, File: 1}); st != hostdrive.Unavailable {
		t.Errorf("a read: %q", st)
	}
	if st, err := d.ask.Abort(ctx, word); err != nil || st != hostdrive.OK {
		t.Errorf("an abort: %q, %v", st, err)
	}
	if kept, _, err := d.drive.Figures(ctx, d.ids["vera"]); err != nil || kept.Reserved != 3 { // the upload that was never claimed
		t.Errorf("reserved after the abort: %+v, %v", kept, err)
	}
}

// TestAFailureOfTheCoresIsSaidNowhere: the store gone, the process hears
// that the core can't answer; the reason is in the core's log, and no ticket,
// cookie or token is.
func TestAFailureOfTheCoresIsSaidNowhere(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	r := d.request(cookie, csrf)
	if err := d.st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: "a-ticket-to-keep"}); err != nil || st != hostdrive.Unavailable {
		t.Errorf("a claim: %q, %v", st, err)
	}
	if st, err := d.ask.Abort(ctx, hostdrive.AttemptAsk{Content: 1, Attempt: []byte("x")}); err != nil || st != hostdrive.Unavailable {
		t.Errorf("an abort: %q, %v", st, err)
	}
	time.Sleep(10 * time.Millisecond)
	for _, secret := range []string{cookie, csrf, "a-ticket-to-keep"} {
		if bytes.Contains(d.log.Bytes(), []byte(secret)) {
			t.Errorf("the log holds a secret:\n%s", d.log)
		}
	}
	if d.log.Len() == 0 {
		t.Error("the failure is logged nowhere")
	}
}

// TestNoCoreIsNoAnswer: a socket nobody listens on is an error of its own,
// apart from every refusal.
func TestNoCoreIsNoAnswer(t *testing.T) {
	none := hostdrive.NewClient(filepath.Join(t.TempDir(), "none.sock"))
	if _, st, err := none.Renew(context.Background(), hostdrive.AttemptAsk{}); !errors.Is(err, hostdrive.ErrCoreDown) || st != "" {
		t.Fatalf("%q, %v", st, err)
	}
}

// TestTheProcessIsGivenTheSettings: the bucket, its secret and the drive's
// key while the drive is on and the vault open; nothing otherwise, and no
// claim or read either: the ticket is still good after.
func TestTheProcessIsGivenTheSettings(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	s, st, err := d.ask.Settings(ctx)
	want, _ := d.keep.Settings(ctx)
	if err != nil || st != hostdrive.OK || s.Endpoint != "https://s3.example.com" || s.Bucket != "files" || s.Region != "auto" || s.KeyID != "id" || s.PathStyle ||
		s.Secret != "S3cr3t-value" || s.Generation != 1 || s.KeyGen != 1 || !bytes.Equal(s.Key, want.Key) || len(s.Key) != 32 {
		t.Fatalf("the settings: %q, %v", st, err)
	}
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	if s, st, err := d.ask.Settings(ctx); err != nil || st != hostdrive.Unavailable || s.Secret != "" || s.Key != nil {
		t.Errorf("with the drive off: %q, %v", st, err)
	}
	if err := d.sw.Set(ctx, true); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	ask := hostdrive.ClaimAsk{Request: d.request(cookie, csrf), Ticket: d.begin(t, "vera", cookie, "a.txt")}
	locked := driveCore{drive: d.drive, sw: d.sw, api: d.m, log: slog.New(slog.NewTextHandler(d.log, nil)),
		keep: coredrive.NewBuckets(driveVault{st: d.st, vault: &keyslot.Vault{}}, d.st.Drives(), anyBucket{}, d.sw)}
	if s, st := locked.Settings(ctx); st != hostdrive.Unavailable || s.Secret != "" || s.Key != nil {
		t.Errorf("with the vault locked: %q", st)
	}
	if _, st := locked.Claim(ctx, ask); st != hostdrive.Unavailable {
		t.Errorf("a claim with the vault locked: %q", st)
	}
	if d.log.Len() != 0 {
		t.Errorf("a locked vault is logged at every question:\n%s", d.log)
	}
	if _, st, err := d.ask.Claim(ctx, ask); err != nil || st != hostdrive.OK {
		t.Errorf("the ticket once the vault is open: %q, %v", st, err)
	}
}

// TestWhoTheApplicationHostTurnsAway: a member who must change a passphrase
// first, and an address the host does not admit, move no byte either way.
func TestWhoTheApplicationHostTurnsAway(t *testing.T) {
	d, ctx := newDriveAsks(t), context.Background()
	u, err := d.st.Users().AddUser(ctx, "newt", auth.RoleMember, nil, "v", true)
	if err != nil || !u.MustChange {
		t.Fatalf("a member who must change: %+v, %v", u, err)
	}
	d.ids["newt"] = u.ID
	turnedAway := func(who, cookie, csrf string, want hostdrive.Status) {
		t.Helper()
		r := d.request(cookie, csrf)
		if _, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: r, Ticket: "none"}); err != nil || st != want {
			t.Errorf("%s: a claim: %q, %v; want %q", who, st, err, want)
		}
		r.Method = "GET"
		read := hostdrive.NotFound
		if want == hostdrive.Forbidden {
			read = want
		}
		if _, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: r, File: 1}); err != nil || st != read {
			t.Errorf("%s: a read: %q, %v; want %q", who, st, err, read)
		}
	}
	newt, ncsrf := d.signIn(t, hostgate.HostApp, "newt")
	turnedAway("one who must change", newt, ncsrf, hostdrive.Forbidden)
	vera, vcsrf := d.signIn(t, hostgate.HostApp, "vera")
	turnedAway("one who need not", vera, vcsrf, hostdrive.NoUpload)
	d.m.mu.Lock()
	d.m.app.Allow = []string{"198.51.100.0/24"} // not the requests' address
	d.m.mu.Unlock()
	turnedAway("an address not admitted", vera, vcsrf, hostdrive.Forbidden)
}

// TestNoBucketIsKeptWithoutATry: a core that can't run the drive's program
// (it is not root here) keeps none, and says why.
func TestNoBucketIsKeptWithoutATry(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("as root the try is made for real")
	}
	f, ctx := newAppCore(t), context.Background()
	b := coredrive.NewBuckets(driveVault{st: f.st, vault: openVault(t)}, f.st.Drives(), driveProbe{slog.New(slog.DiscardHandler)}, driveSwitch{f.m.st})
	_, err := b.Set(ctx, coredrive.Bucket{Endpoint: "https://s3.example.com", Region: "auto", Name: "files", KeyID: "id"}, "S3cr3t-value")
	if !errors.Is(err, coredrive.ErrProbe) || strings.Contains(err.Error(), "S3cr3t") {
		t.Fatalf("a bucket was kept: %v", err)
	}
	if _, err := b.Settings(ctx); !errors.Is(err, coredrive.ErrNoBucket) {
		t.Fatalf("the settings: %v", err)
	}
}

const davHost = "files.example.com"

// TestADeviceSignsInOnItsOwnHost: with its member's name and its secret, on
// the devices' host alone, from an address that may use it; and every
// refusal of the credentials is the same.
func TestADeviceSignsInOnItsOwnHost(t *testing.T) {
	d := newDriveAsks(t)
	ctx := context.Background()
	v, user, secret, err := d.drive.AddDevice(ctx, d.ids["vera"], coredrive.NewDevice{Name: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	ask := hostdrive.DeviceAsk{Method: "PROPFIND", Authority: davHost, Client: "203.0.113.9", User: user, Secret: secret, ID: "r1"}
	is := func(what string, q hostdrive.DeviceAsk, want hostdrive.Status) {
		t.Helper()
		got, st, err := d.ask.Device(ctx, q)
		if err != nil || st != want || (st == hostdrive.OK) != (got == hostdrive.Device{ID: v.ID, Member: d.ids["vera"]}) || st != hostdrive.OK && got != (hostdrive.Device{}) {
			t.Errorf("%s: %+v, %q, %v; want %q", what, got, st, err, want)
		}
	}
	is("no devices' host", ask, hostdrive.Unavailable)
	set := func(allow ...string) {
		t.Helper()
		if _, err := d.m.appSet(ctx, AppSettings{Host: webHost, AdminHost: adminHost, AdminAllow: []string{"198.51.100.0/24"}, DavHost: davHost, DavAllow: allow}); err != nil {
			t.Fatal(err)
		}
	}
	set()
	is("a device", ask, hostdrive.OK)
	with := func(change func(*hostdrive.DeviceAsk)) hostdrive.DeviceAsk { q := ask; change(&q); return q }
	is("with a port", with(func(q *hostdrive.DeviceAsk) { q.Authority = davHost + ":443" }), hostdrive.OK)
	is("on the application's host", with(func(q *hostdrive.DeviceAsk) { q.Authority = webHost }), hostdrive.Forbidden)
	is("on another host", with(func(q *hostdrive.DeviceAsk) { q.Authority = "other.example.com" }), hostdrive.Forbidden)
	is("a wrong secret", with(func(q *hostdrive.DeviceAsk) { q.Secret = "aaaa" + secret[4:] + "x" }), hostdrive.SignIn)
	is("another member's name", with(func(q *hostdrive.DeviceAsk) { q.User = "ada" }), hostdrive.SignIn)
	is("nobody's name", with(func(q *hostdrive.DeviceAsk) { q.User = "nobody" }), hostdrive.SignIn)
	// A session opens nothing here, and a device's secret nothing there.
	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	r := d.request(cookie, csrf)
	r.Authority = davHost
	if _, st, err := d.ask.Read(ctx, hostdrive.ReadAsk{Request: r, File: 1}); err != nil || st != hostdrive.Forbidden {
		t.Errorf("a session on the devices' host: %q, %v", st, err)
	}
	set("192.0.2.0/24")
	is("an address that may not", ask, hostdrive.Forbidden)
	is("one that may", with(func(q *hostdrive.DeviceAsk) { q.Client = "192.0.2.7" }), hostdrive.OK)
	set()
	if err := d.drive.RevokeDevice(ctx, d.ids["vera"], v.ID); err != nil {
		t.Fatal(err)
	}
	is("a revoked device", ask, hostdrive.SignIn)
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	is("the drive off", ask, hostdrive.Unavailable)
}

// TestWhatADevicesQuestionsAreAnswered: a page of long names is cut to what a
// line holds and goes on; what went to the trash or was revoked between two
// questions is not there, or asks to sign in; and a drive that is off answers
// neither.
func TestWhatADevicesQuestionsAreAnswered(t *testing.T) {
	d := newDriveAsks(t)
	ctx := context.Background()
	if _, err := d.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	vera := d.ids["vera"]
	v, user, secret, err := d.drive.AddDevice(ctx, vera, coredrive.NewDevice{Name: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	who := hostdrive.DeviceAsk{Method: "PROPFIND", Authority: davHost, Client: "203.0.113.9", User: user, Secret: secret, ID: "r1"}
	want := map[string]bool{}
	for i := range 90 {
		name := strconv.Itoa(100+i) + strings.Repeat("&", 250)
		if _, err := d.drive.AddFolder(ctx, vera, 0, name); err != nil {
			t.Fatal(err)
		}
		want[name] = true
	}
	pages, after := 0, ""
	for {
		l, st, err := d.ask.Look(ctx, hostdrive.LookAsk{Device: who, Path: []string{"My files"}, List: true, After: after})
		if err != nil || st != hostdrive.OK || !l.Room || len(l.Nodes) == 0 {
			t.Fatalf("page %d: %d nodes, %q, %v", pages, len(l.Nodes), st, err)
		}
		pages++
		for _, n := range l.Nodes {
			if !want[n.Name] {
				t.Fatalf("%q twice, or never made", n.Name[:3])
			}
			delete(want, n.Name)
		}
		if after = l.Next; after == "" {
			break
		}
	}
	if len(want) != 0 || pages < 2 {
		t.Errorf("%d folders on no page, of %d pages", len(want), pages)
	}

	cookie, csrf := d.signIn(t, hostgate.HostApp, "vera")
	c, st, err := d.ask.Claim(ctx, hostdrive.ClaimAsk{Request: d.request(cookie, csrf), Ticket: d.begin(t, "vera", cookie, "a.txt")})
	if err != nil || st != hostdrive.OK {
		t.Fatal(st, err)
	}
	f, st, err := d.ask.Commit(ctx, hostdrive.CommitAsk{AttemptAsk: hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}, Key: make([]byte, coredrive.WrappedKey), KeyGen: 1})
	if err != nil || st != hostdrive.OK {
		t.Fatal(st, err)
	}
	get := func(what string, q hostdrive.GetAsk, want hostdrive.Status) hostdrive.Source {
		t.Helper()
		s, st, err := d.ask.Get(ctx, q)
		if err != nil || st != want || (st == hostdrive.OK) != (s.File == f.ID) {
			t.Errorf("%s: %+v, %q, %v; want %q", what, s, st, err, want)
		}
		return s
	}
	first := get("the file by its path", hostdrive.GetAsk{Device: who, Path: []string{"My files", "a.txt"}}, hostdrive.OK)
	if first.Name != "a.txt" || first.Member != vera || first.Changed == 0 || first.Generation == 0 {
		t.Errorf("the file: %+v", first)
	}
	again := hostdrive.GetAsk{Device: who, File: f.ID, Content: first.Content}
	get("again, by its number", again, hostdrive.OK)
	get("another content of it", hostdrive.GetAsk{Device: who, File: f.ID, Content: first.Content + 1}, hostdrive.NotFound)
	get("a folder", hostdrive.GetAsk{Device: who, Path: []string{"My files"}}, hostdrive.NotFound)
	stranger := who
	stranger.User = "ada"
	get("another member's name", hostdrive.GetAsk{Device: stranger, File: f.ID}, hostdrive.SignIn)
	if err := d.drive.Trash(ctx, vera, f.ID); err != nil {
		t.Fatal(err)
	}
	get("in the trash meanwhile", again, hostdrive.NotFound)
	if l, st, err := d.ask.Look(ctx, hostdrive.LookAsk{Device: who, Path: []string{"My files", "a.txt"}}); err != nil || st != hostdrive.NotFound || l.Name != "" {
		t.Errorf("its path: %+v, %q, %v", l, st, err)
	}
	if err := d.drive.RevokeDevice(ctx, vera, v.ID); err != nil {
		t.Fatal(err)
	}
	get("a revoked device", again, hostdrive.SignIn)
	if _, st, err := d.ask.Look(ctx, hostdrive.LookAsk{Device: who}); err != nil || st != hostdrive.SignIn {
		t.Errorf("a revoked device's look: %q, %v", st, err)
	}
	c2 := driveCore{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for err, want := range map[error]hostdrive.Status{coredrive.ErrNotMember: hostdrive.SignIn, coredrive.ErrTrashed: hostdrive.NotFound, coredrive.ErrNotFound: hostdrive.NotFound,
		errors.New("the store is gone"): hostdrive.Unavailable} {
		if st := c2.deviceStatus("look", err); st != want {
			t.Errorf("%v is answered %q, want %q", err, st, want)
		}
	}
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	get("the drive off", again, hostdrive.Unavailable)
}

// TestWhatADevicesUploadIsAnswered: the questions of an upload to a path, as
// the core answers them when it can't go on.
func TestWhatADevicesUploadIsAnswered(t *testing.T) {
	d := newDriveAsks(t)
	ctx := context.Background()
	if _, err := d.m.appSet(ctx, AppSettings{Host: webHost, DavHost: davHost}); err != nil {
		t.Fatal(err)
	}
	_, user, secret, err := d.drive.AddDevice(ctx, d.ids["vera"], coredrive.NewDevice{Name: "laptop", Write: true})
	if err != nil {
		t.Fatal(err)
	}
	who := hostdrive.DeviceAsk{Method: "PUT", Authority: davHost, Client: "203.0.113.9", User: user, Secret: secret, ID: "r1"}
	stranger := who
	stranger.Secret = "none"
	path := []string{"My files", "x"}
	put := func(what string, q hostdrive.PutAsk, want hostdrive.Status) hostdrive.Claimed {
		t.Helper()
		c, st, err := d.ask.Put(ctx, q)
		if err != nil || st != want || (st == hostdrive.OK) != (c.Content != 0) {
			t.Errorf("%s: %+v, %q, %v; want %q", what, c, st, err, want)
		}
		return c
	}
	change := func(what string, q hostdrive.ChangeAsk, want hostdrive.Status) {
		t.Helper()
		if _, st, err := d.ask.Change(ctx, q); err != nil || st != want {
			t.Errorf("%s: %q, %v; want %q", what, st, err, want)
		}
	}
	put("a stranger", hostdrive.PutAsk{Device: stranger, Path: path, Size: 1}, hostdrive.SignIn)
	put("too large", hostdrive.PutAsk{Device: who, Path: path, Size: 6 << 30}, hostdrive.TooLarge)
	put("no folder", hostdrive.PutAsk{Device: who, Path: []string{"My files", "none", "x"}, Size: 1}, hostdrive.NoParent)
	change("a stranger's", hostdrive.ChangeAsk{Device: stranger, Do: hostdrive.ChangeMake, Path: path}, hostdrive.SignIn)
	change("what is none", hostdrive.ChangeAsk{Device: who, Do: "copy", Path: path}, hostdrive.Unavailable)
	other := hostdrive.Conditions{Either: []hostdrive.Marks{{Of: hostdrive.OfOther, Path: []string{"My files", "y"}, Any: true}, {Of: hostdrive.OfTo, NoneAny: true}}}
	change("by another path", hostdrive.ChangeAsk{Device: who, Do: hostdrive.ChangeMove, Path: path, To: []string{"My files", "z"}, If: other}, hostdrive.NotFound)

	c := put("an upload", hostdrive.PutAsk{Device: who, Path: path, Size: -1}, hostdrive.OK)
	word := hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}
	if room, st, err := d.ask.Grow(ctx, hostdrive.GrowAsk{AttemptAsk: word, Size: c.Size + 1}); err != nil || st != hostdrive.OK || room <= c.Size {
		t.Errorf("room: %d, %q, %v", room, st, err)
	}
	if _, st, _ := d.ask.Grow(ctx, hostdrive.GrowAsk{AttemptAsk: hostdrive.AttemptAsk{Content: c.Content, Attempt: make([]byte, 16)}, Size: 1}); st != hostdrive.Stopped {
		t.Errorf("another sender's room: %q", st)
	}
	commit := func(end hostdrive.PutEnd) (hostdrive.File, hostdrive.Status) {
		t.Helper()
		f, st, err := d.ask.Commit(ctx, hostdrive.CommitAsk{AttemptAsk: word, Key: make([]byte, coredrive.WrappedKey), KeyGen: 1, At: &end})
		if err != nil {
			t.Fatal(err)
		}
		return f, st
	}
	if err := d.sw.Set(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := d.ask.Grow(ctx, hostdrive.GrowAsk{AttemptAsk: word, Size: 1}); st != hostdrive.Unavailable {
		t.Errorf("room with the drive off: %q", st)
	}
	put("the drive off", hostdrive.PutAsk{Device: who, Path: path, Size: 1}, hostdrive.Unavailable)
	if err := d.sw.Set(ctx, true); err != nil {
		t.Fatal(err)
	}
	if f, st := commit(hostdrive.PutEnd{Path: path, Size: 3}); st != hostdrive.OK || !f.Made || f.Size != 3 || f.Name != "x" {
		t.Errorf("the commit: %+v, %q", f, st)
	}
	c = put("over it", hostdrive.PutAsk{Device: who, Path: path, Size: 1}, hostdrive.OK)
	word = hostdrive.AttemptAsk{Content: c.Content, Attempt: c.Attempt}
	if _, st := commit(hostdrive.PutEnd{Path: path, Size: 1, If: hostdrive.Conditions{Must: []hostdrive.Marks{{NoneAny: true}}}}); st != hostdrive.Unmet {
		t.Errorf("a commit whose condition does not hold: %q", st)
	}
}
