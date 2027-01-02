// Package conformance is the contract a mail server's SDK must meet: what
// core/mail relies on of provider.Server, as tests any implementation runs.
// The server in memory passes it in its own tests; sdk/stalwart passes it
// against a real Stalwart on a throwaway machine. A new SDK ships when it
// passes it against its real server.
//
// Decision: docs/decisions/mail.md#mails-rules-name-no-mail-server
package conformance

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// Target is a server to test, and what the suite may ask of it beyond the
// interface.
type Target struct {
	Server provider.Server
	// Domain is a domain name the suite may make and remove: one the server
	// holds nothing of, as it holds nothing of gone.<Domain>.
	Domain string
	// SignIn answers whether a mail app's sign-in with user and secret
	// succeeds (IMAP, say). It is required: what an app password is for is
	// signing in, and a suite that could not try would prove none of it.
	SignIn func(user, secret string) bool
	// Wait sleeps d of the server's time: time.Sleep for a real one, a clock
	// moved on for one in memory.
	Wait func(d time.Duration)
	// Now is the server's time.
	Now func() time.Time
	// OwnScript makes the account forward (or file, or answer) by a script of
	// its owner's own, as someone does in the mail server itself, and answers
	// how to remove it again. nil: that part of the suite is not run.
	OwnScript func(t *testing.T, accountID string) (restore func())
}

// Run runs the suite. It leaves the server as it found it, failure or not.
func Run(t *testing.T, tg Target) {
	t.Helper()
	if tg.SignIn == nil {
		t.Fatal("conformance: the target gives no SignIn; the suite proves nothing about app passwords without one")
	}
	if tg.Wait == nil {
		tg.Wait = time.Sleep
	}
	if tg.Now == nil {
		tg.Now = time.Now
	}
	ctx := context.Background()
	s := tg.Server

	d, err := s.AddDomain(ctx, tg.Domain)
	if err != nil {
		t.Fatalf("AddDomain: %v", err)
	}
	t.Cleanup(func() { _ = s.RemoveDomain(context.Background(), d.ID) })
	if d.ID == "" || d.Name != tg.Domain {
		t.Fatalf("AddDomain answered %+v", d)
	}

	t.Run("Domains", func(t *testing.T) {
		ds, err := s.Domains(ctx)
		if err != nil || !slices.ContainsFunc(ds, func(x provider.Domain) bool { return x == d }) {
			t.Fatalf("Domains = %+v, %v; want %+v among them", ds, err, d)
		}
		rs, err := s.Records(ctx, d.ID)
		if err != nil || !slices.ContainsFunc(rs, func(r provider.Record) bool { return r.Type == "MX" && r.Name == tg.Domain }) {
			t.Fatalf("Records = %+v, %v; want the domain's MX", rs, err)
		}
	})

	address := "conformance@" + tg.Domain
	id, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance", DomainID: d.ID, Quota: 1 << 30, AppPasswords: 20})
	if err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), id) })

	t.Run("Accounts", func(t *testing.T) {
		as, err := s.Accounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(as, func(a provider.Account) bool { return a.ID == id })
		if i < 0 || as[i].Address != address || as[i].Local != "conformance" || as[i].DomainID != d.ID || as[i].Quota != 1<<30 || as[i].Admin {
			t.Fatalf("the account as listed: %+v", as)
		}
		if _, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance", DomainID: d.ID, Quota: 1}); err == nil {
			t.Fatal("a second account at the same address was made")
		}
	})

	t.Run("AppPasswords", func(t *testing.T) {
		kept, secret := add(t, s, id, "phone", tg.Now().Add(10*time.Minute))
		if kept.ExpiresAt == nil || kept.Device != "phone" {
			t.Fatalf("a new app password: %+v; want pending, named", kept)
		}
		if !strings.HasPrefix(secret, "app_") && len(secret) < 24 {
			t.Fatalf("its secret is %d characters", len(secret))
		}
		signIn(t, tg, address, secret, true, "a pending app password")
		if err := s.KeepAppPassword(ctx, id, kept.ID); err != nil {
			t.Fatal(err)
		}
		gone, goneSecret := add(t, s, id, "laptop", tg.Now().Add(10*time.Minute))
		if err := s.RevokeAppPassword(ctx, id, gone.ID); err != nil {
			t.Fatal(err)
		}
		ps := list(t, s, id)
		if len(ps) != 1 || ps[0].ID != kept.ID || ps[0].ExpiresAt != nil || ps[0].Device != "phone" {
			t.Fatalf("after keep and revoke: %+v", ps)
		}
		signIn(t, tg, address, secret, true, "a kept app password")
		signIn(t, tg, address, goneSecret, false, "a revoked app password")

		// The account's own password is one nobody knows: nothing a person
		// would try signs in, as it was made or after it is locked again.
		guesses := []string{"", "conformance", address, "password", tg.Domain}
		for _, g := range guesses {
			signIn(t, tg, address, g, false, "the guess "+strconv.Quote(g)+" at a new account's password")
		}
		// Locked again, and its quota changed: its app passwords stay, and the
		// one kept still signs in.
		if err := s.LockPassword(ctx, id); err != nil {
			t.Fatal(err)
		}
		for _, g := range guesses {
			signIn(t, tg, address, g, false, "the guess "+strconv.Quote(g)+" after Lock password")
		}
		if err := s.SetQuota(ctx, id, 2<<30); err != nil {
			t.Fatal(err)
		}
		if ps := list(t, s, id); len(ps) != 1 {
			t.Fatalf("after a new password and quota: %d app passwords", len(ps))
		}
		signIn(t, tg, address, secret, true, "an app password after a new password and quota")
		as, _ := s.Accounts(ctx)
		if i := slices.IndexFunc(as, func(a provider.Account) bool { return a.ID == id }); i < 0 || as[i].Quota != 2<<30 {
			t.Fatal("the quota did not change")
		}

		// Room for the twenty asked, after the quota change too.
		var extra []string
		for i := range 7 {
			p, _ := add(t, s, id, "device "+strconv.Itoa(i), tg.Now().Add(10*time.Minute))
			extra = append(extra, p.ID)
		}
		for _, x := range extra {
			if err := s.RevokeAppPassword(ctx, id, x); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("AnExpiredAppPasswordStops", func(t *testing.T) {
		p, secret := add(t, s, id, "short", tg.Now().Add(3*time.Second))
		signIn(t, tg, address, secret, true, "before its expiry")
		tg.Wait(5 * time.Second)
		signIn(t, tg, address, secret, false, "after its expiry")
		_ = s.RevokeAppPassword(ctx, id, p.ID)
	})

	t.Run("ADisabledAccountSignsNothingIn", func(t *testing.T) {
		p, secret := add(t, s, id, "disabled-test", tg.Now().Add(10*time.Minute))
		defer func() { _ = s.RevokeAppPassword(context.Background(), id, p.ID) }()
		signIn(t, tg, address, secret, true, "an app password of an enabled account")
		disabled := func() bool {
			t.Helper()
			as, err := s.Accounts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(as, func(a provider.Account) bool { return a.ID == id })
			if i < 0 {
				t.Fatal("the account is gone")
			}
			return as[i].Disabled
		}
		if disabled() {
			t.Fatal("a new account is listed as disabled")
		}
		if err := s.SetDisabled(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.SetDisabled(context.Background(), id, false) }()
		if !disabled() {
			t.Fatal("a disabled account is not listed as disabled")
		}
		signIn(t, tg, address, secret, false, "an app password of a disabled account")
		if ps := list(t, s, id); !slices.ContainsFunc(ps, func(x provider.AppPassword) bool { return x.ID == p.ID }) {
			t.Fatal("disabling an account took its app passwords")
		}
		if err := s.SetDisabled(ctx, id, true); err != nil {
			t.Fatalf("disabling it twice: %v", err)
		}
		if err := s.SetDisabled(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		if disabled() {
			t.Fatal("an enabled account is listed as disabled")
		}
		signIn(t, tg, address, secret, true, "an app password of an account enabled again")
	})

	t.Run("Aliases", func(t *testing.T) {
		aliases := func() []provider.Alias {
			t.Helper()
			as, err := s.Accounts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(as, func(a provider.Account) bool { return a.ID == id })
			if i < 0 {
				t.Fatal("the account is gone")
			}
			out := slices.Clone(as[i].Aliases)
			slices.SortFunc(out, func(a, b provider.Alias) int { return strings.Compare(a.Local, b.Local) })
			return out
		}
		if got := aliases(); len(got) != 0 {
			t.Fatalf("a new account has aliases: %+v", got)
		}
		two := []provider.Alias{{Local: "sales", DomainID: d.ID}, {Local: "info", DomainID: d.ID}}
		if err := s.SetAliases(ctx, id, two); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.SetAliases(context.Background(), id, nil) }()
		if got, want := aliases(), []provider.Alias{{Local: "info", DomainID: d.ID}, {Local: "sales", DomainID: d.ID}}; !slices.Equal(got, want) {
			t.Fatalf("after setting two: %+v", got)
		}
		if err := s.SetAliases(ctx, id, two[:1]); err != nil {
			t.Fatal(err)
		}
		if got := aliases(); !slices.Equal(got, two[:1]) {
			t.Fatalf("after setting one: %+v; the other must be gone", got)
		}
		if err := s.SetAliases(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if got := aliases(); len(got) != 0 {
			t.Fatalf("after setting none: %+v", got)
		}
	})

	t.Run("Forward", func(t *testing.T) {
		state := func() provider.ForwardState {
			t.Helper()
			st, err := s.Forward(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return st
		}
		st := state()
		if len(st.To) != 0 || st.Other || st.Max < 1 || st.Max > provider.MaxForwards {
			t.Fatalf("a new account's forwarding: %+v", st)
		}
		if err := s.SetForward(ctx, id, provider.Forward{}); err != nil {
			t.Fatalf("turning off what was never on: %v", err)
		}
		one := provider.Forward{To: []string{"elsewhere@conformance-outside.example.org"}, Keep: true}
		if err := s.SetForward(ctx, id, one); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.SetForward(context.Background(), id, provider.Forward{}) }()
		if got := state(); !slices.Equal(got.To, one.To) || !got.Keep || got.Other {
			t.Fatalf("after forwarding with a copy kept: %+v", got)
		}
		away := provider.Forward{To: []string{"other@conformance-outside.example.org"}}
		if err := s.SetForward(ctx, id, away); err != nil {
			t.Fatal(err)
		}
		if got := state(); !slices.Equal(got.To, away.To) || got.Keep {
			t.Fatalf("after replacing it, no copy kept: %+v", got)
		}
		// Paused while the account is disabled, and set to go on as it was.
		if err := s.SetDisabled(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		if got := state(); !slices.Equal(got.To, away.To) || got.Keep || !got.Paused {
			t.Fatalf("the forwarding of a disabled account: %+v", got)
		}
		if err := s.SetForward(ctx, id, one); err != nil {
			t.Fatal(err)
		}
		if got := state(); !slices.Equal(got.To, one.To) || !got.Keep || !got.Paused {
			t.Fatalf("set on a disabled account: %+v", got)
		}
		if err := s.SetForward(ctx, id, away); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.SetDisabled(ctx, id, false); err != nil {
				t.Fatal(err)
			}
			if got := state(); !slices.Equal(got.To, away.To) || got.Keep || got.Paused {
				t.Fatalf("enabled again: %+v", got)
			}
		}
		if did, err := s.RenewForward(ctx, id, false); did || err != nil {
			t.Fatalf("what was set just now is an earlier AutoPanel's: %v, %v", did, err)
		}
		// More addresses than the server sends to are refused, and what was
		// set stays.
		many := provider.Forward{Keep: true}
		for i := 0; i <= st.Max; i++ {
			many.To = append(many.To, fmt.Sprintf("r%d@conformance-outside.example.org", i))
		}
		if err := s.SetForward(ctx, id, many); !errors.Is(err, provider.ErrTooManyForwards) {
			t.Fatalf("%d addresses on a server that sends to %d: %v", len(many.To), st.Max, err)
		}
		if got := state(); !slices.Equal(got.To, away.To) {
			t.Fatalf("after a refused change: %+v", got)
		}
		if err := s.SetForward(ctx, id, provider.Forward{}); err != nil {
			t.Fatal(err)
		}
		if got := state(); len(got.To) != 0 || got.Other {
			t.Fatalf("after turning it off: %+v", got)
		}
		if err := s.SetForward(ctx, id, provider.Forward{}); err != nil {
			t.Fatalf("turning it off twice: %v", err)
		}
		// A script of the owner's own is never touched.
		if tg.OwnScript == nil {
			return
		}
		restore := tg.OwnScript(t, id)
		if got := state(); !got.Other || len(got.To) != 0 {
			t.Fatalf("beside a script of the owner's own: %+v", got)
		}
		var refusal *provider.Refusal
		if err := s.SetForward(ctx, id, one); !errors.As(err, &refusal) {
			t.Fatalf("forwarding set over a script of the owner's own: %v", err)
		}
		if err := s.SetForward(ctx, id, provider.Forward{}); !errors.As(err, &refusal) {
			t.Fatalf("forwarding turned off over a script of the owner's own: %v", err)
		}
		// It stops with the account and goes on with it, as its owner has it.
		for _, disabled := range []bool{true, true, false} {
			if err := s.SetDisabled(ctx, id, disabled); err != nil {
				t.Fatal(err)
			}
			if got := state(); !got.Other || got.Paused != disabled || len(got.To) != 0 {
				t.Fatalf("a script of the owner's own, the account disabled %v: %+v", disabled, got)
			}
		}
		restore()
		if got := state(); got.Other {
			t.Fatalf("after the owner's script was removed: %+v", got)
		}
	})

	t.Run("Queue", func(t *testing.T) {
		// A server nothing was sent from has nothing waiting to leave. (A
		// queue that holds something needs a recipient that fails, which the
		// suite cannot make.)
		q, err := s.Queue(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		if q.Failing > q.Waiting || len(q.Sample) > q.Failing || len(q.Sample) > provider.MaxQueueSample || q.Waiting > provider.MaxQueue {
			t.Fatalf("the queue's figures do not agree: %+v", q)
		}
		if q.Waiting == 0 && (!q.Oldest.IsZero() || q.More) {
			t.Fatalf("an empty queue: %+v", q)
		}
	})

	t.Run("DKIM", func(t *testing.T) {
		kid, err := s.AddDKIMKey(ctx, d.ID, "conf1e", provider.Ed25519, dkimPEM())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveDKIMKey(context.Background(), kid) })
		k := key1(t, s, kid)
		if k.Stage != provider.Pending || k.Selector != "conf1e" || k.DomainID != d.ID || k.Alg != provider.Ed25519 {
			t.Fatalf("a new key: %+v; want pending", k)
		}
		rs, _ := s.Records(ctx, d.ID)
		if !slices.ContainsFunc(rs, func(r provider.Record) bool {
			return r.Type == "TXT" && r.Name == "conf1e._domainkey."+tg.Domain && strings.Contains(r.Value, "v=DKIM1")
		}) {
			t.Fatalf("the pending key's record is not among the domain's: %+v", rs)
		}
		if err := s.SetDKIMStage(ctx, kid, provider.Active); err != nil {
			t.Fatal(err)
		}
		if k := key1(t, s, kid); k.Stage != provider.Active {
			t.Fatalf("after SetDKIMStage: %+v", k)
		}
		if err := s.RemoveDKIMKey(ctx, kid); err != nil {
			t.Fatal(err)
		}
		ks, _ := s.DKIMKeys(ctx)
		if slices.ContainsFunc(ks, func(k provider.DKIMKey) bool { return k.ID == kid }) {
			t.Fatal("a removed key is listed")
		}
	})

	t.Run("Certificates", func(t *testing.T) {
		host := "conformance-mail." + tg.Domain
		chain, key, notAfter := selfSigned(t, host, 30)
		if _, err := s.ServeCertificate(ctx, "", chain, key); err != nil {
			t.Fatal(err)
		}
		c := cert(t, s, host)
		if !c.NotAfter.Equal(notAfter) {
			t.Fatalf("the certificate held: %+v; want it valid to %v", c, notAfter)
		}
		chain, key, notAfter = selfSigned(t, host, 60)
		restart, err := s.ServeCertificate(ctx, c.ID, chain, key)
		if err != nil || restart {
			t.Fatalf("a renewal: restart %v, %v; want served with no restart", restart, err)
		}
		if c2 := cert(t, s, host); c2.ID != c.ID || !c2.NotAfter.Equal(notAfter) {
			t.Fatalf("after the renewal: %+v", c2)
		}
	})

	t.Run("AnAccountsRoomIsRaisedWhenAsked", func(t *testing.T) {
		small, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance3", DomainID: d.ID, Quota: 1 << 20, AppPasswords: 2})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), small) })
		// Made with room for two, it takes eight when eight are asked for: the
		// room an account was made with is not the most it will ever hold. (A
		// server may give more room than asked; the suite does not say where
		// it stops.)
		for i := range 8 {
			if _, _, err := s.AddAppPassword(ctx, small, "device "+strconv.Itoa(i), tg.Now().Add(10*time.Minute), 8); err != nil {
				t.Fatalf("app password %d of an account made with room for 2, asked with room for 8: %v", i+1, err)
			}
		}
		as, _ := s.Accounts(ctx)
		if i := slices.IndexFunc(as, func(a provider.Account) bool { return a.ID == small }); i < 0 || as[i].Quota != 1<<20 {
			t.Fatal("raising the room changed the account's disk quota")
		}
	})

	t.Run("RemovingAnAccountTakesItsAppPasswords", func(t *testing.T) {
		other, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance2", DomainID: d.ID, Quota: 1 << 20, AppPasswords: 20})
		if err != nil {
			t.Fatal(err)
		}
		_, secret := add(t, s, other, "phone", tg.Now().Add(10*time.Minute))
		if err := s.RemoveAccount(ctx, other); err != nil {
			t.Fatal(err)
		}
		signIn(t, tg, "conformance2@"+tg.Domain, secret, false, "an app password of a removed account")
		as, _ := s.Accounts(ctx)
		if slices.ContainsFunc(as, func(a provider.Account) bool { return a.ID == other }) {
			t.Fatal("a removed account is listed")
		}
	})

	t.Run("AnAccountByItsID", func(t *testing.T) {
		id, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance6", DomainID: d.ID, Quota: 3 << 20, AppPasswords: 2})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), id) })
		if err := s.SetAliases(ctx, id, []provider.Alias{{Local: "conformance6b", DomainID: d.ID}}); err != nil {
			t.Fatal(err)
		}
		a, err := s.Account(ctx, id)
		if err != nil || a.ID != id || a.Address != "conformance6@"+tg.Domain || a.Quota != 3<<20 || a.Admin || a.Disabled || len(a.Aliases) != 1 {
			t.Fatalf("the account by its id: %+v, %v", a, err)
		}
		if err := s.RemoveAccount(ctx, id); err != nil {
			t.Fatal(err)
		}
		if a, err := s.Account(ctx, id); !errors.Is(err, provider.ErrNoAccount) {
			t.Fatalf("a removed account by its id: %+v, %v; want ErrNoAccount", a, err)
		}
	})

	t.Run("AScopedAppPassword", func(t *testing.T) {
		id, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance7", DomainID: d.ID, Quota: 1 << 20, AppPasswords: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), id) })
		user := "conformance7@" + tg.Domain
		own, ownSecret := add(t, s, id, "a person's", time.Now().Add(time.Hour))
		scope := provider.Scope{Use: provider.UseWebmail, From: "127.0.0.0/8"}
		end := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
		p, secret, err := s.AddScopedAppPassword(ctx, id, "scoped", scope, end, 20)
		if err != nil || p.ID == "" || p.ID == own.ID || secret == "" || p.ExpiresAt == nil || !p.ExpiresAt.Equal(end) || !p.Scoped || own.Scoped {
			t.Fatalf("AddScopedAppPassword answered %+v, %d characters of secret, %v", p, len(secret), err)
		}
		if ps := list(t, s, id); len(ps) != 2 || !slices.ContainsFunc(ps, func(x provider.AppPassword) bool {
			return x.ID == p.ID && x.Device == "scoped" && x.ExpiresAt != nil && x.ExpiresAt.Equal(end) && x.Scoped
		}) || !slices.ContainsFunc(ps, func(x provider.AppPassword) bool { return x.ID == own.ID && !x.Scoped }) {
			t.Fatalf("the app passwords: %+v", ps)
		}
		signIn(t, tg, user, secret, false, "a mail app with an app password scoped to less")
		signIn(t, tg, user, ownSecret, true, "a mail app with the person's own beside it")
		for _, bad := range []provider.Scope{{}, {From: scope.From}, {Use: scope.Use}, {Use: "everything", From: scope.From}, {Use: scope.Use, From: "here"}} {
			if _, _, err := s.AddScopedAppPassword(ctx, id, "bad", bad, end, 20); err == nil {
				t.Errorf("a scope that holds it to nothing was taken: %+v", bad)
			}
		}
		if err := s.RevokeAppPassword(ctx, id, p.ID); err != nil {
			t.Fatal(err)
		}
		if ps := list(t, s, id); len(ps) != 1 || ps[0].ID != own.ID {
			t.Fatalf("after it is revoked: %+v", ps)
		}
	})

	t.Run("HoldSender", func(t *testing.T) {
		for range 2 {
			if err := s.HoldSender(ctx); err != nil {
				t.Fatalf("HoldSender: %v", err)
			}
			if ok, err := s.SenderHeld(ctx); err != nil || !ok {
				t.Errorf("SenderHeld = %v, %v after HoldSender", ok, err)
			}
		}
	})

	t.Run("Tune", func(t *testing.T) {
		for range 2 { // and once more, as a step that is taken up again does
			if err := s.Tune(ctx); err != nil {
				t.Fatalf("Tune: %v", err)
			}
			if ok, err := s.Tuned(ctx); err != nil || !ok {
				t.Errorf("Tuned = %v, %v after Tune", ok, err)
			}
		}
	})

	t.Run("RemovingADomainTakesItsDKIMKeys", func(t *testing.T) {
		gone, err := s.AddDomain(ctx, "gone."+tg.Domain)
		if err != nil {
			t.Fatal(err)
		}
		held := func() []provider.DKIMKey {
			ks, err := s.DKIMKeys(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return slices.DeleteFunc(ks, func(k provider.DKIMKey) bool { return k.DomainID != gone.ID })
		}
		t.Cleanup(func() { // what a removal that was refused left
			for _, k := range held() {
				_ = s.RemoveDKIMKey(context.Background(), k.ID)
			}
			_ = s.RemoveDomain(context.Background(), gone.ID)
		})
		// One key that waits and one that signs: the two a rotation holds.
		if _, err := s.AddDKIMKey(ctx, gone.ID, "conf2e", provider.Ed25519, dkimPEM()); err != nil {
			t.Fatal(err)
		}
		signing, err := s.AddDKIMKey(ctx, gone.ID, "conf3e", provider.Ed25519, dkimPEM())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDKIMStage(ctx, signing, provider.Active); err != nil {
			t.Fatal(err)
		}
		// A key of the domain that stays is not the removal's to take.
		kept, err := s.AddDKIMKey(ctx, d.ID, "conf4e", provider.Ed25519, dkimPEM())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveDKIMKey(context.Background(), kept) })

		// While an account or an alias is in it, the domain stays, and with
		// the keys it signs by.
		refusedWhole := func(what string) {
			t.Helper()
			if err := s.RemoveDomain(ctx, gone.ID); err == nil {
				t.Fatalf("a domain %s was removed", what)
			}
			if ks := held(); len(ks) != 2 {
				t.Fatalf("a domain %s was refused its removal and lost keys: %+v", what, ks)
			}
		}
		in, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance4", DomainID: gone.ID, Quota: 1 << 20, AppPasswords: 2})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), in) })
		refusedWhole("an account is in")
		if err := s.RemoveAccount(ctx, in); err != nil {
			t.Fatal(err)
		}
		beside, err := s.AddAccount(ctx, provider.NewAccount{Local: "conformance5", DomainID: d.ID, Quota: 1 << 20, AppPasswords: 2})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.RemoveAccount(context.Background(), beside) })
		if err := s.SetAliases(ctx, beside, []provider.Alias{{Local: "conformance5", DomainID: gone.ID}}); err != nil {
			t.Fatal(err)
		}
		refusedWhole("an alias is in")
		if err := s.RemoveAccount(ctx, beside); err != nil {
			t.Fatal(err)
		}

		if err := s.RemoveDomain(ctx, gone.ID); err != nil {
			t.Fatalf("removing a domain that holds DKIM keys: %v", err)
		}
		ds, err := s.Domains(ctx)
		if err != nil || slices.ContainsFunc(ds, func(x provider.Domain) bool { return x.ID == gone.ID }) {
			t.Fatalf("a removed domain is listed: %+v, %v", ds, err)
		}
		if ks := held(); len(ks) != 0 {
			t.Fatalf("a removed domain's DKIM keys are held still: %+v", ks)
		}
		key1(t, s, kept)
		// Its name is free again, and a domain with no key goes as before.
		again, err := s.AddDomain(ctx, "gone."+tg.Domain)
		if err != nil {
			t.Fatalf("adding a removed domain again: %v", err)
		}
		if err := s.RemoveDomain(ctx, again.ID); err != nil {
			t.Fatalf("removing a domain that holds no key: %v", err)
		}
	})
}

// dkimPEM is a new Ed25519 private key, PEM (PKCS #8), as AddDKIMKey takes one.
func dkimPEM() string {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func add(t *testing.T, s provider.Server, account, device string, expires time.Time) (provider.AppPassword, string) {
	t.Helper()
	p, secret, err := s.AddAppPassword(context.Background(), account, device, expires, 20)
	if err != nil {
		t.Fatalf("AddAppPassword(%s): %v", device, err)
	}
	if p.ID == "" || secret == "" {
		t.Fatalf("AddAppPassword(%s) answered %+v with %d characters of secret", device, p, len(secret))
	}
	return p, secret
}

func list(t *testing.T, s provider.Server, account string) []provider.AppPassword {
	t.Helper()
	ps, err := s.AppPasswords(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func signIn(t *testing.T, tg Target, user, secret string, want bool, what string) {
	t.Helper()
	if got := tg.SignIn(user, secret); got != want {
		t.Errorf("%s signs in: %v; want %v", what, got, want)
	}
}

func key1(t *testing.T, s provider.Server, id string) provider.DKIMKey {
	t.Helper()
	ks, err := s.DKIMKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ks, func(k provider.DKIMKey) bool { return k.ID == id })
	if i < 0 {
		t.Fatalf("key %s is not listed", id)
	}
	return ks[i]
}

func cert(t *testing.T, s provider.Server, host string) provider.Certificate {
	t.Helper()
	cs, err := s.Certificates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.SANs[host] {
			return c
		}
	}
	t.Fatalf("no certificate for %s among %+v", host, cs)
	return provider.Certificate{}
}

func selfSigned(t *testing.T, host string, days int) (chain, key string, notAfter time.Time) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	notAfter = time.Now().Add(time.Duration(days) * 24 * time.Hour).UTC().Truncate(time.Second)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(errors.Join(err))
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd})), notAfter
}
