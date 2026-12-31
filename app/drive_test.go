package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// storeCallers finds a call's user in the store, as the auth module does.
type storeCallers struct{ st *store.Store }

func (c storeCallers) Caller(ctx context.Context) (auth.User, error) {
	id, _ := strconv.ParseInt(strings.TrimPrefix(module.Principal(ctx), "user:"), 10, 64)
	u, err := c.st.Users().UserByID(ctx, id)
	if err != nil || u.DisabledAt != 0 {
		return auth.User{}, auth.ErrExpired
	}
	return u, nil
}

// Confirm answers as the auth module does: "again" is a user who must wait.
func (c storeCallers) Confirm(_ context.Context, _ auth.User, passphrase string) error {
	switch passphrase {
	case "right":
		return nil
	case "again":
		return auth.ErrThrottled
	}
	return auth.ErrBadLogin
}

// TestADevicesPassphraseIsAskedInTheDrivesWords: what the auth module answers
// is an error the drive declares, so a page can tell a wrong passphrase.
func TestADevicesPassphraseIsAskedInTheDrivesWords(t *testing.T) {
	f := newDriveCore(t)
	p := drivePeople{storeCallers{f.st}}
	ctx := module.WithPrincipal(context.Background(), "user:"+strconv.FormatInt(f.ids["vera"], 10))
	for pass, want := range map[string]error{"right": nil, "wrong": coredrive.ErrPassphrase, "": coredrive.ErrPassphrase, "again": coredrive.ErrWait} {
		if err := p.Confirm(ctx, pass); err != want {
			t.Errorf("%q: %v, want %v", pass, err, want)
		}
	}
	if err := p.Confirm(module.WithPrincipal(context.Background(), "user:999999"), "right"); err == nil {
		t.Error("nobody's passphrase was right")
	}
}

// anyBucket is a Prober that finds every bucket good.
type anyBucket struct{}

func (anyBucket) Probe(context.Context, coredrive.Settings) error { return nil }

// keptBucket is a bucket set in a real store, under a vault that is open.
func keptBucket(t *testing.T, st *store.Store, sw coredrive.Switch) *coredrive.Buckets {
	t.Helper()
	b := coredrive.NewBuckets(driveVault{st: st, vault: openVault(t)}, st.Drives(), anyBucket{}, sw)
	if _, err := b.Set(context.Background(), coredrive.Bucket{Endpoint: "https://s3.example.com", Region: "auto", Name: "files", KeyID: "id"}, "S3cr3t-value"); err != nil {
		t.Fatal(err)
	}
	return b
}

func openVault(t *testing.T) *keyslot.Vault {
	t.Helper()
	mk, err := keyslot.NewMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	v := &keyslot.Vault{}
	if err := v.Unlock(mk); err != nil {
		t.Fatal(err)
	}
	return v
}

// newDriveCore is the app fixture with the drive's verbs served over its
// store, as the core wires them.
func newDriveCore(t *testing.T) *appFixture {
	t.Helper()
	f := newAppCore(t)
	d := coredrive.New(f.st.Drives(), coredrive.DefaultLimits(), driveSessionLive)
	mod := coredrive.NewModule(d, drivePeople{storeCallers{f.st}}, driveSwitch{f.m.st})
	mod.SetBuckets(keptBucket(t, f.st, driveSwitch{f.m.st}))
	if err := f.m.serve(f.verbs, f.m, mod); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestTheDriveOnTheApplicationsHosts: off until an administrator turns it
// on, from the admin host; then a member's own verbs answer on the app host,
// by the member's session, whatever the role; and its administration is
// never reached from the app host, nor by a role that is not the admin's.
func TestTheDriveOnTheApplicationsHosts(t *testing.T) {
	f := newDriveCore(t)
	vera, vcsrf := f.signIn(t, hostgate.HostApp, "vera")
	app := func(cookie, csrf, verb, param string) hostgate.APIAnswer {
		return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostApp, Authority: webHost, Session: cookie, CSRF: csrf, Origin: webOrigin,
			FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
	}
	admin := func(cookie, csrf, verb, param string) hostgate.APIAnswer {
		return f.ask(t, hostgate.APIAsk{Verb: verb, Host: hostgate.HostAdmin, Authority: adminHost, Session: cookie, CSRF: csrf, Origin: "https://" + adminHost,
			FetchSite: "same-origin", Method: "POST", Param: []byte(param)})
	}
	// Off: no member's verb answers.
	for verb, param := range map[string]string{"drive.list": `{}`, "drive.quota": ``, "drive.folder.add": `{"name":"Docs"}`} {
		if a := app(vera, vcsrf, verb, param); a.Error == nil || a.Error.Name != "drive.off" {
			t.Fatalf("%s with the drive off: %+v, %s", verb, a.Error, a.Result)
		}
	}
	// The app host serves none of its administration, to an administrator either.
	ada, acsrf := f.signIn(t, hostgate.HostApp, "ada")
	for _, verb := range []string{"drive.set", "drive.get", "drive.usage", "drive.quota.set", "drive.remove"} {
		if a := app(ada, acsrf, verb, `{"on":true}`); kindOf(a) != hostgate.APINotFound {
			t.Errorf("%s from the app host: %+v", verb, a.Error)
		}
	}
	// On the admin host: the operator is refused by the role, the admin is not.
	neo, ncsrf := f.signIn(t, hostgate.HostAdmin, "neo")
	if a := admin(neo, ncsrf, "drive.set", `{"on":true}`); kindOf(a) != hostgate.APIForbidden {
		t.Fatalf("an operator turning the drive on: %+v", a.Error)
	}
	boss, bcsrf := f.signIn(t, hostgate.HostAdmin, "ada")
	if a := admin(boss, bcsrf, "drive.get", ``); a.Error != nil || string(a.Result) != `{"on":false}` {
		t.Fatalf("drive.get: %+v, %s", a.Error, a.Result)
	}
	if a := admin(boss, bcsrf, "drive.set", `{"on":true}`); a.Error != nil || string(a.Result) != `{"on":true}` {
		t.Fatalf("drive.set: %+v, %s", a.Error, a.Result)
	}
	// On: a viewer has a drive like anyone, and changes it.
	a := app(vera, vcsrf, "drive.folder.add", `{"name":"Tax returns"}`)
	var made struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if a.Error != nil || json.Unmarshal(a.Result, &made) != nil || made.ID == 0 || made.Name != "Tax returns" || made.Kind != "folder" {
		t.Fatalf("drive.folder.add: %+v, %s", a.Error, a.Result)
	}
	a = app(vera, vcsrf, "drive.list", `{}`)
	var l coredrive.Listing
	if a.Error != nil || json.Unmarshal(a.Result, &l) != nil || len(l.Nodes) != 1 || l.Nodes[0].Name != "Tax returns" || !l.Nodes[0].Mine {
		t.Fatalf("drive.list: %+v, %s", a.Error, a.Result)
	}
	// Another member's folder is "no such file", by its number or by a guess.
	for _, id := range []int64{made.ID, 424242} {
		if a := app(ada, acsrf, "drive.list", `{"folder":`+strconv.FormatInt(id, 10)+`}`); a.Error == nil || a.Error.Name != "drive.not_found" || a.Error.Message != "no such file" {
			t.Fatalf("an administrator listing folder %d of a member's: %+v", id, a.Error)
		}
	}
	// The administrator sees each drive's size, and no name.
	a = admin(boss, bcsrf, "drive.usage", ``)
	if a.Error != nil || !strings.Contains(string(a.Result), `"member":"vera"`) || strings.Contains(string(a.Result), "Tax") {
		t.Fatalf("drive.usage: %+v, %s", a.Error, a.Result)
	}
	// Nothing a member's verb was given is in the audit log.
	for _, e := range f.aud.all() {
		if strings.Contains(e, "Tax") {
			t.Fatalf("the audit log holds a folder's name: %q", e)
		}
	}
	// Off again: the folder is kept, and unreachable.
	if a := admin(boss, bcsrf, "drive.set", `{"on":false}`); a.Error != nil {
		t.Fatal(a.Error)
	}
	if a := app(vera, vcsrf, "drive.list", `{}`); a.Error == nil || a.Error.Name != "drive.off" {
		t.Fatalf("drive.list with the drive off again: %+v", a.Error)
	}
}

// TestWhoCallsTheDrive: a user signed in from a browser, with the session's
// hash as the store keeps it, or on the console, with none; never a token.
func TestWhoCallsTheDrive(t *testing.T) {
	f := newDriveCore(t)
	ctx := context.Background()
	p := drivePeople{storeCallers{f.st}}
	cookie, _ := f.signIn(t, hostgate.HostApp, "vera")
	principal := "user:" + strconv.FormatInt(f.ids["vera"], 10)
	c, err := p.Caller(auth.WithSession(module.WithPrincipal(ctx, principal), auth.SessionCall{Host: hostgate.HostApp, Cookie: cookie}))
	if err != nil || c.ID != f.ids["vera"] || len(c.Session) != 32 {
		t.Fatalf("a session's caller: %+v, %v", c, err)
	}
	s, err := f.st.Sessions().Session(ctx, [32]byte(c.Session))
	if err != nil || s.UserID != f.ids["vera"] {
		t.Fatalf("the caller's session is not the store's: %+v, %v", s, err)
	}
	if c, err := p.Caller(module.WithPrincipal(ctx, principal)); err != nil || c.ID != f.ids["vera"] || c.Session != nil {
		t.Fatalf("the console's caller: %+v, %v", c, err)
	}
	for _, who := range []string{"token:1", "token:" + strconv.FormatInt(f.ids["vera"], 10)} {
		if _, err := p.Caller(module.WithPrincipal(ctx, who)); err != coredrive.ErrNotMember {
			t.Fatalf("a token calling the drive: %v", err)
		}
	}
	if _, err := p.Caller(module.WithPrincipal(ctx, "user:999999")); err == nil {
		t.Fatal("nobody called the drive")
	}
	// The session an upload belongs to: one of the application host, not over.
	now := time.Unix(1_800_000_000, 0)
	fresh := coredrive.Session{User: 1, Host: auth.HostApp, Created: now.Unix() - 60, Seen: now.Unix() - 60}
	for what, c := range map[string]struct {
		s    coredrive.Session
		want bool
	}{
		"a fresh session of the app host": {fresh, true},
		"one of the admin host":           {coredrive.Session{Host: auth.HostAdmin, Created: fresh.Created, Seen: fresh.Seen}, false},
		"one left idle":                   {coredrive.Session{Host: auth.HostApp, Created: now.Unix() - 3600, Seen: now.Unix() - 1801}, false},
		"one past its life":               {coredrive.Session{Host: auth.HostApp, Created: now.Unix() - 13*3600, Seen: now.Unix()}, false},
	} {
		if got := driveSessionLive(c.s, now); got != c.want {
			t.Errorf("%s: live %v, want %v", what, got, c.want)
		}
	}
}

// TestTheDrivesSecretsAreSealed: what the drive keeps comes back under the
// same master key alone, and a locked vault keeps and answers nothing.
func TestTheDrivesSecretsAreSealed(t *testing.T) {
	st, ctx := newAppCore(t).st, context.Background()
	v := driveVault{st: st, vault: openVault(t)}
	if _, err := v.Get(ctx, "drive/x"); !errors.Is(err, coredrive.ErrNoSecret) {
		t.Errorf("a secret that is not there: %v", err)
	}
	if err := v.Put(ctx, "drive/x", []byte("S3cr3t-value")); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Get(ctx, "drive/x"); err != nil || string(got) != "S3cr3t-value" {
		t.Errorf("it came back as %q, %v", got, err)
	}
	if got, err := (driveVault{st: st, vault: openVault(t)}).Get(ctx, "drive/x"); err == nil {
		t.Errorf("another master key opened it: %q", got)
	}
	locked := driveVault{st: st, vault: &keyslot.Vault{}}
	if err := locked.Put(ctx, "drive/x", []byte("y")); !errors.Is(err, coredrive.ErrLocked) {
		t.Errorf("a locked vault kept a secret: %v", err)
	}
	if _, err := locked.Get(ctx, "drive/x"); !errors.Is(err, coredrive.ErrLocked) {
		t.Errorf("a locked vault answered: %v", err)
	}
}
