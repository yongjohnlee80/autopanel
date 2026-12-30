package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"

	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
	"github.com/yongjohnlee80/autopanel/store"
)

// TestEveryPublicVerbAnswersWithTheVaultLocked: after a restart with no
// keyfile the vault stays locked until root logs in, and an API token still
// signs in: a token is checked against its hash, which needs no vault. So
// every verb a token may call has to answer in that state, and none may fail
// as a whole for want of a secret. The one that reads sealed values is
// certs.list: a certificate the store holds is then "unknown", with the
// reason, and the other rows of the answer still come.
//
// The whole core runs, twice: once with its keyfile, to make a route and a
// token; then with none. Between the two a certificate is put in the store
// for the route's name, sealed as the core seals one. The verbs are asked
// over the link socket, as the gate passes an API call on: this is the call
// from where the core takes it (the token, the public set, the role, the
// verb). The HTTPS handshake and the gate's own limits are other tests'.
func TestEveryPublicVerbAnswersWithTheVaultLocked(t *testing.T) {
	// The host reads are the test's own: no real socket table, journal or
	// firewall. They are put back by the first cleanup registered, which is
	// the last to run: after every core of this test has stopped.
	l, s, u := readListeners, readSSHLogins, userName
	t.Cleanup(func() { readListeners, readSSHLogins, userName = l, s, u })
	readListeners = func(context.Context) ([]sysinfo.Listener, error) { return nil, nil }
	readSSHLogins = func(context.Context, int) ([]sysinfo.SSHLogin, error) { return nil, nil }
	userName = func(int) string { return "" }
	t.Cleanup(useFirewall(sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{}, Rules: []sysinfo.Rule{}}))

	const pass, name = "a long master passphrase", "app.example.com"
	cfg := testConfig(t)
	bg := context.Background()
	if err := Init(bg, cfg, "root", strings.NewReader(pass+"\n")); err != nil {
		t.Fatal(err)
	}
	// run starts the core and answers what stops it and waits for its end.
	// Stopping it is registered before its sockets are waited for, and may be
	// asked for twice: whatever fails after this, no core outlives the test.
	run := func() (stop func()) {
		ctx, cancel := context.WithCancel(bg)
		ended := make(chan struct{})
		var endErr error
		go func() {
			endErr = CoreContext(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
			close(ended)
		}()
		var once sync.Once
		stop = func() {
			once.Do(func() {
				cancel()
				select {
				case <-ended:
					if endErr != nil {
						t.Errorf("the core stopped with %v", endErr)
					}
				case <-time.After(15 * time.Second):
					t.Error("the core did not stop")
				}
			})
		}
		t.Cleanup(stop)
		until(t, "the core's sockets never came up", func() bool {
			select {
			case <-ended:
				t.Fatalf("the core stopped before its sockets came up: %v", endErr)
			default:
			}
			return hostcontrol.InUse(cfg.Socket) && hostcontrol.InUse(cfg.LinkSocket)
		})
		return stop
	}
	// closing closes what was opened when the test ends, if it was not closed before.
	closing := func(c io.Closer) (closeNow func()) {
		var once sync.Once
		closeNow = func() { once.Do(func() { _ = c.Close() }) }
		t.Cleanup(closeNow)
		return closeNow
	}

	// 1. With its keyfile: a domain, a route under it, and an admin's token.
	stop := run()
	c, err := hostcontrol.Dial(bg, cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	closeC := closing(c)
	if err := c.Call(bg, "auth.login", auth.Login{User: "root", Passphrase: pass}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(bg, "gate.domain.add", map[string]string{"name": "example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(bg, "gate.route.add", map[string]string{"host": name, "upstream": "http://127.0.0.1:9"}, nil); err != nil {
		t.Fatal(err)
	}
	var made auth.NewToken
	if err := c.Call(bg, "auth.token.create", auth.TokenAsk{Name: "ci", Role: auth.RoleAdmin, Passphrase: pass}, &made); err != nil || made.Token == "" {
		t.Fatalf("auth.token.create: %+v, %v", made.ID, err)
	}
	closeC()
	stop()

	// 2. A certificate for the route's name, in the store as the core keeps
	// one: under the service in use, sealed by the vault.
	st, err := store.Open(bg, store.Config{Engine: cfg.Engine, Path: filepath.Join(cfg.StateDir, "autopanel.db"), DSN: cfg.DSN})
	if err != nil {
		t.Fatal(err)
	}
	closeStore := closing(st)
	vault := &keyslot.Vault{}
	if err := unlockWithKeyfile(bg, cfg, st, vault); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	key := certmagic.StorageKeys.SiteCert((&certmagic.ACMEIssuer{CA: cfg.CA}).IssuerKey(), name)
	if err := st.Blobs(vault).Put(bg, key, selfSignedFor(t, name, now.Add(-24*time.Hour), now.Add(89*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	closeStore()

	// 3. With no keyfile: the vault stays locked.
	if err := os.Remove(cfg.Keyfile); err != nil {
		t.Fatal(err)
	}
	run()
	lc, err := hostcontrol.Dial(bg, cfg.LinkSocket)
	if err != nil {
		t.Fatal(err)
	}
	closing(lc)
	ask := func(verb string) hostgate.APIAnswer {
		t.Helper()
		var ans hostgate.APIAnswer
		if err := lc.Call(bg, hostgate.VerbAPI, hostgate.APIAsk{Verb: verb, Token: made.Token, Client: "203.0.113.9", RequestID: "locked"}, &ans); err != nil {
			t.Fatalf("%s over the link: %v", verb, err)
		}
		return ans
	}
	row := func() CertRow {
		t.Helper()
		ans := ask("certs.list")
		var rows []CertRow
		if ans.Error != nil || json.Unmarshal(ans.Result, &rows) != nil {
			t.Fatalf("certs.list: %+v", ans.Error)
		}
		for _, r := range rows {
			if r.Host == name {
				return r
			}
		}
		t.Fatalf("certs.list has no row for %s: %+v", name, rows)
		return CertRow{}
	}

	var status Status
	if ans := ask("sys.status"); ans.Error != nil || json.Unmarshal(ans.Result, &status) != nil || !strings.HasPrefix(status.Challenge, "locked") {
		t.Fatalf("the vault is not locked, so this shows nothing: sys.status = %+v, %+v", status, ans.Error)
	}
	for _, verb := range publicVerbs {
		ans := ask(verb)
		if ans.Error != nil {
			t.Errorf("%s with the vault locked failed as a whole: %+v", verb, *ans.Error)
			continue
		}
		var any any
		if err := json.Unmarshal(ans.Result, &any); err != nil {
			t.Errorf("%s with the vault locked answered what is not JSON: %v", verb, err)
		}
	}
	if r := row(); r.State != certUnknown || !strings.Contains(r.Error, "locked") || r.Issuer != "" || r.NotBefore != 0 || r.NotAfter != 0 || r.RenewFrom != 0 {
		t.Errorf("the stored certificate with the vault locked = %+v; want unknown, with the reason and nothing of the certificate", r)
	}

	// That row was the lock's doing, and the certificate was there: once root
	// has logged in the same call reads it.
	c, err = hostcontrol.Dial(bg, cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	closing(c)
	var in auth.LoggedIn
	if err := c.Call(bg, "auth.login", auth.Login{User: "root", Passphrase: pass}, &in); err != nil || !in.Unlocked {
		t.Fatalf("root's login: unlocked %v, %v; want it to unlock the vault", in.Unlocked, err)
	}
	if r := row(); r.State != certOK || r.Issuer != "Test CA T1" || r.NotAfter == 0 || r.Error != "" {
		t.Errorf("the stored certificate once the vault is open = %+v; want ok", r)
	}
}

// selfSignedFor is a certificate for name, as PEM.
func selfSignedFor(t *testing.T, name string, from, to time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotBefore: from, NotAfter: to,
		Subject: pkix.Name{Organization: []string{"Test CA"}, CommonName: "T1"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
