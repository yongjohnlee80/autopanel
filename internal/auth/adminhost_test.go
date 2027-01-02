package auth_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/auth/totp"

	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/auth/authtest"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

// person is a user of a fixture, with the seed of their second factor.
type person struct {
	id        int64
	principal string
	pass      string
	seed      []byte
}

func (f fixture) person(t *testing.T, name, pass string) *person {
	t.Helper()
	u, err := f.store.User(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return &person{id: u.ID, principal: "user:" + strconv.FormatInt(u.ID, 10), pass: pass}
}

func (f fixture) user(t *testing.T, p *person) auth.User {
	t.Helper()
	u, err := f.store.UserByID(context.Background(), p.id)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (f fixture) begin(t *testing.T, sc *auth.SessionCall, p *person) error {
	t.Helper()
	var e auth.Enrol
	if err := f.callIn(t, sc, p.principal, "auth.totp.begin", auth.PassAsk{Passphrase: p.pass}, &e); err != nil {
		return err
	}
	var err error
	p.seed, err = totp.Decode(strings.ReplaceAll(e.Secret, " ", ""))
	return err
}

// code is the next code of a person's app: a minute on, so none was used.
func (f fixture) code(p *person) string {
	*f.clock = f.clock.Add(time.Minute)
	return totp.Code(p.seed, *f.clock)
}

// codeNow is the code that a person's app shows now.
func (f fixture) codeNow(p *person) string { return totp.Code(p.seed, *f.clock) }

func (f fixture) enrol(t *testing.T, sc *auth.SessionCall, p *person) auth.Recovery {
	t.Helper()
	var r auth.Recovery
	if err := errors.Join(f.begin(t, sc, p), f.callIn(t, sc, p.principal, "auth.totp.confirm", auth.CodeAsk{Code: f.code(p)}, &r)); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f fixture) onAdmin(user, pass, code string) (auth.User, error) {
	return f.m.BrowserLogin(context.Background(), auth.Login{User: user, Passphrase: pass, Code: code}, auth.HostAdmin, "203.0.113.9")
}

var fromApp = &auth.SessionCall{Host: auth.HostApp, Cookie: "a page's"}

// TestTheAdminHostTakesATerminalsFactorAlone: every way in but one fails as a
// wrong passphrase does: the same answer, the next attempt waits, and the audit
// log has a failure. A right passphrase is not given away by any of the three.
func TestTheAdminHostTakesATerminalsFactorAlone(t *testing.T) {
	f, _, _ := withSessions(t)
	add := func(name string, role auth.Role) *person {
		t.Helper()
		if err := f.call(t, "user:1", "auth.user.add", auth.UserAsk{Name: name, Role: role, Passphrase: anaFirst}, nil); err != nil {
			t.Fatal(err)
		}
		return f.person(t, name, anaFirst)
	}
	ops, old, mo, vera := add("ops", auth.RoleOperator), add("old", auth.RoleOperator), add("mo", auth.RoleMember), add("vera", auth.RoleViewer)
	add("bare", auth.RoleOperator)
	f.enrol(t, nil, ops)
	f.enrol(t, nil, old)
	f.store.Older(old.id)
	f.enrol(t, fromApp, mo)
	if err := f.call(t, "user:1", "auth.user.role", auth.UserAsk{Name: "mo", Role: auth.RoleOperator, Passphrase: anaFirst}, nil); err != nil {
		t.Fatal(err)
	}
	f.enrol(t, nil, vera)

	for _, c := range []struct {
		what, name, pass, why string
		of                    *person
	}{
		{"no such user", "nobody", anaFirst, "no such user", nil},
		{"a wrong passphrase", "ops", "not the passphrase", "passphrase", ops},
		{"no second factor", "bare", anaFirst, "on the admin host: no second factor", nil},
		{"a factor enrolled from a page, by a member since promoted", "mo", anaFirst, "on the admin host: the second factor was not enrolled at a terminal", mo},
		{"a factor from before its place was kept", "old", anaFirst, "on the admin host: the second factor was not enrolled at a terminal", old},
		{"a viewer", "vera", anaFirst, "on the admin host: the role", vera},
	} {
		code := ""
		if c.of != nil {
			code = f.code(c.of)
		}
		if _, err := f.onAdmin(c.name, c.pass, code); !errors.Is(err, auth.ErrBadLogin) {
			t.Errorf("%s: %v; want the one bad login", c.what, err)
		}
		if got := f.aud.entries[len(f.aud.entries)-1]; got != "auth.login user "+c.name+" failed: "+c.why {
			t.Errorf("%s is on record as %q", c.what, got)
		}
		if _, err := f.onAdmin(c.name, c.pass, code); !errors.Is(err, auth.ErrThrottled) {
			t.Errorf("%s, and again at once: %v; want the wait", c.what, err)
		}
		*f.clock = f.clock.Add(time.Hour)
	}
	if _, err := f.onAdmin("ops", anaFirst, "000000"); !errors.Is(err, auth.ErrBadLogin) {
		t.Errorf("a wrong code: %v", err)
	}
	*f.clock = f.clock.Add(time.Hour)
	if u, err := f.onAdmin("ops", anaFirst, f.code(ops)); err != nil || u.VerifiedGen() != 1 {
		t.Errorf("an operator with a terminal's factor: %+v, %v", u, err)
	}
	// The app host asks nothing of the kind.
	for name, p := range map[string]*person{"bare": nil, "mo": mo, "vera": vera} {
		code := ""
		if p != nil {
			code = f.code(p)
		}
		if _, err := f.browser(name, anaFirst, code); err != nil {
			t.Errorf("%s on the app host: %v", name, err)
		}
	}
}

// TestWhereAFactorIsEnrolled: at a terminal by anyone, from a page by those the
// admin host never takes.
func TestWhereAFactorIsEnrolled(t *testing.T) {
	f, _, _ := withSessions(t)
	root, ana := f.person(t, "root", rootPass), f.person(t, "ana", anaFirst)
	if err := f.call(t, "user:1", "auth.user.add", auth.UserAsk{Name: "mo", Role: auth.RoleMember, Passphrase: anaFirst}, nil); err != nil {
		t.Fatal(err)
	}
	mo := f.person(t, "mo", anaFirst)
	for _, p := range []*person{root, ana} {
		for _, host := range []string{auth.HostApp, auth.HostAdmin} {
			sc := &auth.SessionCall{Host: host, Cookie: "a page's"}
			if err := f.begin(t, sc, p); !errors.Is(err, auth.ErrTOTPHere) {
				t.Errorf("%s begins on the %s host: %v", p.principal, host, err)
			}
			if err := f.begin(t, nil, p); err != nil {
				t.Fatal(err)
			}
			if err := f.callIn(t, sc, p.principal, "auth.totp.confirm", auth.CodeAsk{Code: f.code(p)}, nil); !errors.Is(err, auth.ErrTOTPHere) {
				t.Errorf("%s begins at a terminal and confirms on the %s host: %v", p.principal, host, err)
			}
		}
		if u := f.user(t, p); u.TOTP {
			t.Fatalf("%s has a factor", u.Name)
		}
		f.enrol(t, nil, p)
		if u := f.user(t, p); !u.TOTP || u.TOTPBy != auth.TOTPTerminal || u.TOTPGen != 1 {
			t.Errorf("enrolled at a terminal: %+v", u)
		}
	}
	f.enrol(t, fromApp, mo)
	if u := f.user(t, mo); !u.TOTP || u.TOTPBy != auth.TOTPApp || u.TOTPGen != 1 {
		t.Errorf("a member enrolled from a page: %+v", u)
	}
	var me auth.Whoami
	if err := f.call(t, mo.principal, "auth.whoami", nil, &me); err != nil || me.TOTPBy != auth.TOTPApp {
		t.Errorf("whoami says it was enrolled by %q, %v", me.TOTPBy, err)
	}
}

// TestVouchingForAFactor: at a terminal, with a code of the app that is spent
// there; then the admin host takes it, and no session from before passes.
func TestVouchingForAFactor(t *testing.T) {
	f, _, _ := withSessions(t)
	ana := f.person(t, "ana", anaFirst)
	attest := func(sc *auth.SessionCall, principal, code string) error {
		return f.callIn(t, sc, principal, "auth.totp.attest", auth.AttestAsk{Code: code}, nil)
	}
	if err := attest(nil, ana.principal, "123456"); !errors.Is(err, auth.ErrNoTOTP) {
		t.Fatalf("with no factor: %v", err)
	}
	rec := f.enrol(t, nil, ana)
	f.store.Older(ana.id)
	var tok auth.NewToken
	if err := f.call(t, ana.principal, "auth.token.create", auth.TokenAsk{Name: "x", Passphrase: anaFirst}, &tok); err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		sc              *auth.SessionCall
		principal, code string
		want            error
	}{
		"from a page of the app host":   {fromApp, ana.principal, f.code(ana), auth.ErrForbidden},
		"from a page of the admin host": {&auth.SessionCall{Host: auth.HostAdmin}, ana.principal, f.code(ana), auth.ErrForbidden},
		"by a token":                    {nil, "token:" + strconv.FormatInt(tok.ID, 10), f.code(ana), auth.ErrForbidden},
		"with a wrong code":             {nil, ana.principal, "000000", auth.ErrBadCode},
		"with a recovery code":          {nil, ana.principal, rec.Recovery[0], auth.ErrBadCode},
	} {
		if err := attest(c.sc, c.principal, c.code); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	if u := f.user(t, ana); u.TOTPBy != "" || u.TOTPGen != 1 {
		t.Fatalf("after those that were refused: %+v", u)
	}
	code := f.code(ana)
	if err := attest(nil, ana.principal, " "+code+" "); err != nil {
		t.Fatal(err)
	}
	u := f.user(t, ana)
	if u.TOTPBy != auth.TOTPTerminal || u.TOTPGen != 2 {
		t.Fatalf("vouched for: %+v", u)
	}
	for gen, want := range map[int64]bool{0: false, 1: false, 2: true, 3: false} {
		if got := (auth.Session{Host: auth.HostAdmin, TOTPGen: gen}).Admits(u); got != want {
			t.Errorf("a session of generation %d is admitted: %v", gen, got)
		}
	}
	if _, err := f.onAdmin("ana", anaFirst, code); !errors.Is(err, auth.ErrBadLogin) {
		t.Errorf("the code that vouched, used to sign in: %v", err)
	}
	*f.clock = f.clock.Add(time.Minute)
	if u, err := f.onAdmin("ana", anaFirst, f.code(ana)); err != nil || u.VerifiedGen() != 2 {
		t.Errorf("signing in after it: %+v, %v", u, err)
	}
}

// meets is a store in which something else happens just before a write that
// follows a verification.
type meets struct {
	*authtest.Store
	before func()
}

func (m *meets) now() {
	if b := m.before; b != nil {
		m.before = nil
		b()
	}
}

func (m *meets) ConfirmTOTP(ctx context.Context, v *keyslot.Vault, id, gen int64, by string, step int64, seed []byte, rec [][]byte) (bool, error) {
	m.now()
	return m.Store.ConfirmTOTP(ctx, v, id, gen, by, step, seed, rec)
}

func (m *meets) SpendStep(ctx context.Context, id, gen, step int64) (bool, error) {
	m.now()
	return m.Store.SpendStep(ctx, id, gen, step)
}

func (m *meets) DropTOTP(ctx context.Context, id, gen int64) (bool, error) {
	m.now()
	return m.Store.DropTOTP(ctx, id, gen)
}

// TestAFactorThatChangesBeforeTheWrite: what was verified is what is written,
// or nothing is. A new code then goes through.
func TestAFactorThatChangesBeforeTheWrite(t *testing.T) {
	f, _, _ := withSessions(t)
	if err := f.call(t, "user:1", "auth.user.add", auth.UserAsk{Name: "mo", Role: auth.RoleMember, Passphrase: anaFirst}, nil); err != nil {
		t.Fatal(err)
	}
	mo := f.person(t, "mo", anaFirst)
	held := &meets{Store: f.store}
	m, err := auth.New(held, f.store.Kept, f.aud, f.vault, nil, cheap)
	if err != nil {
		t.Fatal(err)
	}
	auth.SetClock(m, func() time.Time { return *f.clock })
	plain := f
	f.m = m

	// Two enrolments: the second is begun from a page while the first, at the
	// terminal, is between its code and its write.
	first, second := *mo, *mo
	if err := f.begin(t, nil, &first); err != nil {
		t.Fatal(err)
	}
	code := f.code(&first)
	held.before = func() {
		if err := plain.begin(t, fromApp, &second); err != nil {
			t.Error(err)
		}
	}
	if err := f.call(t, mo.principal, "auth.totp.confirm", auth.CodeAsk{Code: code}, nil); !errors.Is(err, auth.ErrTOTPChanged) {
		t.Fatalf("an enrolment confirmed over another begun since: %v", err)
	}
	if u := f.user(t, mo); u.TOTP || u.TOTPBy != "" || u.TOTPGen != 0 {
		t.Fatalf("it left %+v", u)
	}
	if err := f.callIn(t, fromApp, mo.principal, "auth.totp.confirm", auth.CodeAsk{Code: f.code(&second)}, nil); err != nil {
		t.Fatal(err)
	}
	if u := f.user(t, mo); !u.TOTP || u.TOTPBy != auth.TOTPApp {
		t.Fatalf("the one that stands: %+v", u)
	}
	if _, err := f.browser("mo", anaFirst, f.code(&first)); !errors.Is(err, auth.ErrBadLogin) {
		t.Fatalf("a code of the enrolment that was refused: %v", err)
	}
	*f.clock = f.clock.Add(time.Hour)
	if _, err := f.browser("mo", anaFirst, f.code(&second)); err != nil {
		t.Fatalf("a code of the one that stands: %v", err)
	}

	// Vouched for elsewhere between a code and its write: nothing more changes.
	ctx := context.Background()
	elsewhere := func() {
		if ok, err := f.store.AttestTOTP(ctx, mo.id, f.user(t, mo).TOTPGen); !ok || err != nil {
			t.Error(ok, err)
		}
	}
	for _, c := range []struct {
		what string
		do   func() error
		want error
	}{
		{"a sign-in", func() error { _, err := f.browser("mo", anaFirst, f.code(&second)); return err }, auth.ErrBadLogin},
		{"a vouching", func() error {
			return f.call(t, mo.principal, "auth.totp.attest", auth.AttestAsk{Code: f.code(&second)}, nil)
		}, auth.ErrTOTPChanged},
		{"a drop", func() error {
			return f.call(t, mo.principal, "auth.totp.disable", auth.CodeAsk{Passphrase: anaFirst, Code: f.code(&second)}, nil)
		}, auth.ErrTOTPChanged},
	} {
		gen := f.user(t, mo).TOTPGen
		held.before = elsewhere
		if err := c.do(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.what, err, c.want)
		}
		if u := f.user(t, mo); !u.TOTP || u.TOTPGen != gen+1 {
			t.Errorf("%s left %+v; want the other's change alone", c.what, u)
		}
		*f.clock = f.clock.Add(time.Hour)
		if err := c.do(); err != nil {
			t.Errorf("%s again, with a new code: %v", c.what, err)
		}
	}
}

// TestACodeGivenAgainInASession: a code of the app, given in a session of the
// admin host, stands for that session alone, for 15 minutes, and for as long
// as its factor does. Each is good once, and a wrong one counts as a wrong
// passphrase from a browser does.
func TestACodeGivenAgainInASession(t *testing.T) {
	ctx := context.Background()
	f, ss, _ := withSessions(t)
	ana := f.person(t, "ana", anaFirst)
	rec := f.enrol(t, nil, ana)
	in := func() *auth.SessionCall {
		t.Helper()
		o, err := ss.New(ctx, ana.id, auth.HostAdmin, "203.0.113.5", "test", "", f.user(t, ana).TOTPGen)
		if err != nil {
			t.Fatal(err)
		}
		return &auth.SessionCall{Host: auth.HostAdmin, Cookie: o.Cookie}
	}
	stands := func(sc *auth.SessionCall) bool {
		t.Helper()
		s, err := ss.Resolve(ctx, sc.Cookie, auth.HostAdmin)
		if err != nil {
			t.Fatal(err)
		}
		return ss.Fresh(s, f.user(t, ana))
	}
	give := func(sc *auth.SessionCall, principal, code string) (auth.Freshened, error) {
		var out auth.Freshened
		err := f.callIn(t, sc, principal, "auth.session.fresh", auth.AttestAsk{Code: code}, &out)
		return out, err
	}
	last := func(want string) {
		t.Helper()
		if got := f.aud.entries[len(f.aud.entries)-1]; got != want {
			t.Errorf("on record: %q, want %q", got, want)
		}
	}
	mine, other := in(), in()
	var tok auth.NewToken
	if err := f.call(t, ana.principal, "auth.token.create", auth.TokenAsk{Name: "x", Passphrase: anaFirst}, &tok); err != nil {
		t.Fatal(err)
	}
	web := open(t, ss, ana.id, auth.HostApp)
	for what, c := range map[string]struct {
		sc        *auth.SessionCall
		principal string
	}{
		"at the console":        {nil, ana.principal},
		"on the app host":       {&auth.SessionCall{Host: auth.HostApp, Cookie: web.Cookie}, ana.principal},
		"by a token":            {nil, "token:" + strconv.FormatInt(tok.ID, 10)},
		"by a token, a session": {mine, "token:" + strconv.FormatInt(tok.ID, 10)},
	} {
		if _, err := give(c.sc, c.principal, f.code(ana)); !errors.Is(err, auth.ErrForbidden) {
			t.Errorf("%s: %v, want that it is refused", what, err)
		}
	}
	root := open(t, ss, 1, auth.HostAdmin)
	if _, err := give(&auth.SessionCall{Host: auth.HostAdmin, Cookie: root.Cookie}, "user:1", "123456"); !errors.Is(err, auth.ErrNoTOTP) {
		t.Errorf("with no factor: %v", err)
	}
	for what, code := range map[string]string{"a wrong code": "000000", "no code": "", "a recovery code": rec.Recovery[0]} {
		if _, err := give(mine, ana.principal, code); !errors.Is(err, auth.ErrBadCode) {
			t.Errorf("%s: %v", what, err)
		}
		last("auth.session.fresh user ana failed")
		if _, err := give(mine, ana.principal, f.codeNow(ana)); !errors.Is(err, auth.ErrThrottled) {
			t.Errorf("%s, and a right one at once: %v; want the wait", what, err)
		}
		if _, err := f.onAdmin("ana", anaFirst, f.codeNow(ana)); !errors.Is(err, auth.ErrThrottled) {
			t.Errorf("%s, and a sign-in at once: %v; want the wait", what, err)
		}
		*f.clock = f.clock.Add(time.Minute)
	}
	if stands(mine) {
		t.Fatal("a code stands that nobody gave")
	}
	if ss.Fresh(auth.Session{FreshAt: f.clock.Unix()}, auth.User{}) {
		t.Fatal("a mark of generation 0 stands")
	}

	code := f.code(ana)
	out, err := give(mine, ana.principal, " "+code+" ")
	if err != nil || out.Until != f.clock.Add(auth.FreshTime).Unix() {
		t.Fatalf("a right one: %+v, %v", out, err)
	}
	last("auth.session.fresh user ana ok")
	if !stands(mine) || stands(other) {
		t.Fatalf("it stands in its session: %v, and in another: %v", stands(mine), stands(other))
	}
	for _, sc := range []*auth.SessionCall{mine, other} { // it is told apart from a wrong one, and counts for nothing
		if _, err := give(sc, ana.principal, code); !errors.Is(err, auth.ErrCodeUsed) {
			t.Errorf("the same code again: %v", err)
		}
	}
	if stands(other) {
		t.Error("a code used in one session stands in another")
	}
	*f.clock = f.clock.Add(-time.Second)
	if stands(mine) {
		t.Error("a mark of a time to come stands")
	}
	*f.clock = f.clock.Add(time.Second)
	if _, err := f.onAdmin("ana", anaFirst, code); !errors.Is(err, auth.ErrBadLogin) {
		t.Errorf("the same code to sign in with: %v", err)
	}
	*f.clock = f.clock.Add(auth.FreshTime - time.Second)
	if !stands(mine) {
		t.Error("it stands no more, a second early")
	}
	*f.clock = f.clock.Add(time.Second)
	if stands(mine) {
		t.Error("it stands after 15 minutes")
	}

	// The sign-in's own code, given at once, and then the next, with no wait.
	code = f.code(ana)
	if _, err := f.onAdmin("ana", anaFirst, code); err != nil {
		t.Fatal(err)
	}
	if _, err := give(in(), ana.principal, code); !errors.Is(err, auth.ErrCodeUsed) {
		t.Errorf("the code just signed in with: %v", err)
	}
	*f.clock = f.clock.Add(30 * time.Second)
	if _, err := give(in(), ana.principal, f.codeNow(ana)); err != nil {
		t.Errorf("the next one: %v", err)
	}

	// Of wrong ones sent all at once, one is tried.
	*f.clock = f.clock.Add(time.Minute)
	sc, tried := in(), make(chan error, 5)
	for range cap(tried) {
		go func() { _, err := give(sc, ana.principal, "000000"); tried <- err }()
	}
	wrong := 0
	for range cap(tried) {
		if err := <-tried; errors.Is(err, auth.ErrBadCode) {
			wrong++
		} else if !errors.Is(err, auth.ErrThrottled) {
			t.Error(err)
		}
	}
	if wrong != 1 {
		t.Errorf("%d of them were tried", wrong)
	}
	*f.clock = f.clock.Add(time.Hour)

	// The factor it was of is another by now.
	mine, other = in(), in()
	if _, err := give(mine, ana.principal, f.code(ana)); err != nil || !stands(mine) {
		t.Fatalf("a right one again: %v", err)
	}
	if err := f.call(t, ana.principal, "auth.totp.attest", auth.AttestAsk{Code: f.code(ana)}, nil); err != nil {
		t.Fatal(err)
	}
	if stands(mine) {
		t.Error("it outlived its factor")
	}
	if _, err := give(other, ana.principal, f.code(ana)); !errors.Is(err, auth.ErrTOTPChanged) || stands(other) {
		t.Errorf("a code of the factor of now, in a session of the one before: %v", err)
	}

	// The factor changes between the code and the write.
	held := &meets{Store: f.store}
	m, err := auth.New(held, f.store.Kept, f.aud, f.vault, nil, cheap)
	if err != nil {
		t.Fatal(err)
	}
	auth.SetClock(m, func() time.Time { return *f.clock })
	m.SetSessions(ss)
	sc, gen := in(), f.user(t, ana).TOTPGen
	held.before = func() {
		if ok, err := f.store.AttestTOTP(ctx, ana.id, gen); !ok || err != nil {
			t.Error(ok, err)
		}
	}
	f.m = m
	if _, err := give(sc, ana.principal, f.code(ana)); !errors.Is(err, auth.ErrTOTPChanged) || stands(sc) {
		t.Errorf("a factor that changed before the code was spent: %v", err)
	}
}
