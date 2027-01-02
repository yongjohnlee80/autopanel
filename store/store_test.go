package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/yongjohnlee80/autopanel/core/forward"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

func unlocked(t *testing.T) *keyslot.Vault {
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

func TestBlobsAreSealedAndBoundToTheirKey(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			v := unlocked(t)
			if err := s.Blobs(v).Put(ctx, "certs/a/a.key", []byte("PRIVATE KEY")); err != nil {
				t.Fatal(err)
			}
			rows, err := s.conn.QueryContext(ctx, "SELECT value FROM cert_blob WHERE key = 'certs/a/a.key'")
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			rows.Next()
			_ = rows.Scan(&raw)
			_ = rows.Close()
			if len(raw) == 0 || containsBytes(raw, []byte("PRIVATE KEY")) {
				t.Fatalf("the store holds the value in the clear: %q", raw)
			}
			if _, err := s.conn.ExecContext(ctx, "INSERT INTO cert_blob(key, value, modified_at) SELECT 'certs/b/b.key', value, 0 FROM cert_blob WHERE key = 'certs/a/a.key'"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Blobs(v).Get(ctx, "certs/b/b.key"); !errors.Is(err, keyslot.ErrOpen) {
				t.Fatalf("a blob copied to another key opened: %v", err)
			}
			if _, err := s.Blobs(&keyslot.Vault{}).Get(ctx, "certs/a/a.key"); !errors.Is(err, keyslot.ErrLocked) {
				t.Fatalf("a locked vault read a blob: %v", err)
			}
		})
	}
}

func containsBytes(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == string(sub) {
			return true
		}
	}
	return false
}

func TestInitMakesRootOnceAndItsSlotsOpen(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			if _, err := s.ServiceSlot(ctx); !errors.Is(err, ErrNotInitialized) {
				t.Fatalf("ServiceSlot before init = %v", err)
			}
			mk, _ := keyslot.NewMasterKey()
			cheap := keyslot.Params{Time: 1, MemKiB: 1024, Threads: 1}
			ps, err := keyslot.SealPassphrase(mk, "a long master passphrase", cheap)
			if err != nil {
				t.Fatal(err)
			}
			kf := make([]byte, keyslot.KeySize)
			kf[0] = 7
			ss, err := keyslot.SealService(mk, kf)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.InitRoot(ctx, "root", ps, ss); err != nil {
				t.Fatal(err)
			}
			if err := s.InitRoot(ctx, "root2", ps, ss); !errors.Is(err, ErrInitialized) {
				t.Fatalf("a second init = %v; want ErrInitialized", err)
			}
			gotPS, err := s.PassphraseSlot(ctx, "root")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := keyslot.OpenPassphrase(gotPS, "a long master passphrase"); err != nil || !slices.Equal(got, mk) {
				t.Fatalf("root's slot doesn't open: %v", err)
			}
			if _, err := s.PassphraseSlot(ctx, "nobody"); !errors.Is(err, ErrNoUser) {
				t.Fatalf("an unknown user's slot = %v", err)
			}
			gotSS, err := s.ServiceSlot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := keyslot.OpenService(gotSS, kf); err != nil || !slices.Equal(got, mk) {
				t.Fatalf("the service slot doesn't open: %v", err)
			}
			v := &keyslot.Vault{}
			_ = v.Unlock(mk)
			if err := s.PutSecret(ctx, v, "cloudflare_api_token", []byte("tok")); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Secret(ctx, v, "cloudflare_api_token"); err != nil || string(got) != "tok" {
				t.Fatalf("Secret = %q, %v", got, err)
			}
			if err := s.DeleteSecret(ctx, "cloudflare_api_token"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Secret(ctx, v, "cloudflare_api_token"); !errors.Is(err, ErrNoSecret) {
				t.Fatalf("a deleted secret = %v", err)
			}
		})
	}
}

// engines are the stores each test runs on: SQLite always, PostgreSQL when
// AUTOPANEL_TEST_POSTGRES_DSN names a disposable, empty schema.
// TestACommitIsOnTheDisk: what is written here before it is done to the host
// must outlive a cut of power.
func TestACommitIsOnTheDisk(t *testing.T) {
	s := engines(t)[dao.DialectSQLite]
	rows, err := s.conn.QueryContext(context.Background(), "PRAGMA synchronous")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var level int
	if !rows.Next() || rows.Scan(&level) != nil || level != 2 {
		t.Errorf("synchronous = %d; want 2, FULL", level)
	}
}

// TestACommitWaitsForPostgresDisk: also where the server, the role or the
// database has synchronous_commit off.
func TestACommitWaitsForPostgresDisk(t *testing.T) {
	s := engines(t)[dao.DialectPostgres]
	if s == nil {
		t.Skip("needs AUTOPANEL_TEST_POSTGRES_DSN")
	}
	ctx := context.Background()
	one := func(q interface {
		QueryContext(context.Context, string, ...any) (dao.Rows, error)
	}, sql string, args ...any) (v string) {
		t.Helper()
		rows, err := q.QueryContext(ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("no row")
		}
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for i := range 20 {
		var at string
		if err := s.tx(ctx, func(tx dao.TxConn) error {
			if _, err := tx.ExecContext(ctx, "SET LOCAL synchronous_commit = off"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO setting(key, value, updated_at) VALUES ($1, 'x', 1)", fmt.Sprint("durable-", i)); err != nil {
				return err
			}
			at = one(tx, "SELECT pg_current_wal_insert_lsn()::text")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := one(s.conn, "SELECT (pg_current_wal_flush_lsn() >= $1::pg_lsn)::text", at); got != "true" {
			t.Fatalf("commit %d answered and is on no disk", i)
		}
	}
	if err := s.tx(ctx, func(tx dao.TxConn) error {
		for set, want := range map[string]string{"off": "local", "local": "local", "remote_write": "remote_write", "on": "on", "remote_apply": "remote_apply"} {
			if _, err := tx.ExecContext(ctx, "SET LOCAL synchronous_commit = "+set); err != nil {
				return err
			}
			if err := s.durable(ctx, tx); err != nil {
				return err
			}
			if got := one(tx, "SHOW synchronous_commit"); got != want {
				t.Errorf("synchronous_commit %s became %q; want %s", set, got, want)
			}
		}
		if err := s.Mail().Lasting(ctx); err != nil {
			t.Errorf("a server that waits for its disk: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func engines(t *testing.T) map[string]*Store {
	t.Helper()
	ctx := context.Background()
	out := map[string]*Store{}
	s, err := Open(ctx, Config{Engine: dao.DialectSQLite, Path: filepath.Join(t.TempDir(), "store.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	out[dao.DialectSQLite] = s
	if dsn := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN"); dsn != "" {
		p, err := Open(ctx, Config{Engine: dao.DialectPostgres, DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		clear := func() {
			for _, table := range []string{"backup_restore", "backup_part", "backup_run", "memory_hour", "memory_late", "memory_base", "memory_kill", "memory_end", "memory_gap", "drive_content", "drive_share", "drive_node", "drive_quota", "site_theme_use", "site_theme_file", "site_theme", "site_grant", "site_protect", "site_held", "site_built", "web_session", "site_resource", "site_doc_share", "site_doc", "site", "tunnel_agent", "forward", "firewall_rule", "route", "audit", "cert_blob", "store_lease", "secret", "keyslot", "mail_box", "app_user", "setting", "service", "mail_dkim", "mail_record", "mail_domain", "mail"} {
				_, _ = p.conn.ExecContext(ctx, "DELETE FROM "+table)
			}
		}
		clear() // the schema is shared with other packages' tests: start empty
		t.Cleanup(func() { clear(); _ = p.Close() })
		out[dao.DialectPostgres] = p
	}
	return out
}

func count(t *testing.T, s *Store, table string) int {
	t.Helper()
	rows, err := s.conn.QueryContext(context.Background(), "SELECT COUNT(*) FROM "+table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	rows.Next()
	if err := rows.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRoutesWriteWithTheirAuditEntry(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := audit.WithActor(context.Background(), "local:1000")
			rs := s.Routes()
			a, err := rs.Add(ctx, gate.Route{Host: "example.com", PathPrefix: "/", Upstream: "http://127.0.0.1:8080"})
			if err != nil || a.ID == 0 {
				t.Fatalf("Add = %+v, %v", a, err)
			}
			if _, err := rs.Add(ctx, gate.Route{Host: "example.com", PathPrefix: "/", Upstream: "http://127.0.0.1:9"}); !errors.Is(err, gate.ErrDuplicate) {
				t.Fatalf("a duplicate Add = %v; want gate.ErrDuplicate", err)
			}
			if n := count(t, s, "audit"); n != 1 {
				t.Fatalf("audit has %d rows after one add and one refused add; want 1 (the refused one rolled back)", n)
			}
			u, err := rs.Update(ctx, gate.Route{ID: a.ID, Host: "example.com", PathPrefix: "/api", Upstream: "http://127.0.0.1:8081"})
			if err != nil || u.PathPrefix != "/api" {
				t.Fatalf("Update = %+v, %v", u, err)
			}
			if _, err := rs.Update(ctx, gate.Route{ID: 999, Host: "example.com", PathPrefix: "/", Upstream: "http://127.0.0.1"}); !errors.Is(err, gate.ErrNotFound) {
				t.Fatalf("Update of a missing route = %v; want gate.ErrNotFound", err)
			}
			all, err := rs.All(ctx)
			if err != nil || len(all) != 1 || all[0] != u {
				t.Fatalf("All = %+v, %v; want [%+v]", all, err, u)
			}
			if _, err := rs.Remove(ctx, a.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := rs.Remove(ctx, a.ID); !errors.Is(err, gate.ErrNotFound) {
				t.Fatalf("a second Remove = %v; want gate.ErrNotFound", err)
			}
			if n := count(t, s, "audit"); n != 3 {
				t.Fatalf("audit has %d rows; want 3 (add, update, remove)", n)
			}
		})
	}
}

func TestOneAutoPanelHoldsTheStore(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			now := time.Unix(1_800_000_000, 0)
			s.now = func() time.Time { return now }
			if err := s.Lease(ctx, "a"); err != nil {
				t.Fatal(err)
			}
			if err := s.Lease(ctx, "a"); err != nil {
				t.Fatalf("the holder must be able to take its own lease again: %v", err)
			}
			if err := s.Lease(ctx, "b"); !errors.Is(err, ErrLeased) {
				t.Fatalf("a second AutoPanel took a live lease: %v", err)
			}
			now = now.Add(LeaseTTL - time.Second)
			if err := s.Renew(ctx, "a"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(LeaseTTL + time.Second)
			if err := s.Lease(ctx, "b"); err != nil {
				t.Fatalf("a lapsed lease must pass to a new holder: %v", err)
			}
			if err := s.Renew(ctx, "a"); !errors.Is(err, ErrLeased) {
				t.Fatalf("the old holder renewed a lease it lost: %v", err)
			}
			if err := s.Release(ctx, "b"); err != nil {
				t.Fatal(err)
			}
			if err := s.Lease(ctx, "a"); err != nil {
				t.Fatalf("a released store must be free: %v", err)
			}
		})
	}
}

func TestBlobsKeepCertMagicsFileSemantics(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			b := s.Blobs(unlocked(t))
			for _, k := range []string{"certs/ca/a.example/a.crt", "certs/ca/a.example/a.key", "certs/ca/ab.example/ab.crt", "certs/ca/a_b%/x"} {
				if err := b.Put(ctx, k, []byte(k)); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.Put(ctx, "certs/ca/a.example/a.key", []byte("new")); err != nil {
				t.Fatal(err)
			}
			if v, err := b.Get(ctx, "certs/ca/a.example/a.key"); err != nil || string(v) != "new" {
				t.Fatalf("Get after an overwrite = %q, %v", v, err)
			}
			if _, err := b.Get(ctx, "certs/ca/none"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Get of a missing key = %v; want fs.ErrNotExist", err)
			}
			if st, err := b.Stat(ctx, "certs/ca/a.example"); err != nil || st.IsTerminal {
				t.Errorf("Stat of a directory = %+v, %v", st, err)
			}
			if st, err := b.Stat(ctx, "certs/ca/a.example/a.key"); err != nil || !st.IsTerminal || st.Size != 3 { // the plaintext size
				t.Errorf("Stat of a file = %+v, %v", st, err)
			}
			if _, err := b.Stat(ctx, "certs/ca/a.ex"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Stat of a partial component = %v; want fs.ErrNotExist", err)
			}
			if got, _ := b.List(ctx, "certs/ca", false); !slices.Equal(got, []string{"certs/ca/a.example", "certs/ca/a_b%", "certs/ca/ab.example"}) {
				t.Errorf("List = %v", got)
			}
			if got, _ := b.List(ctx, "certs/ca/a.example", true); !slices.Equal(got, []string{"certs/ca/a.example/a.crt", "certs/ca/a.example/a.key"}) {
				t.Errorf("List(recursive) = %v", got)
			}
			if err := b.Delete(ctx, "certs/ca/a.example"); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Get(ctx, "certs/ca/a.example/a.crt"); !errors.Is(err, fs.ErrNotExist) {
				t.Error("Delete of a directory left a key under it")
			}
			if _, err := b.Get(ctx, "certs/ca/ab.example/ab.crt"); err != nil {
				t.Error("Delete of a directory removed a sibling that only shares a prefix")
			}
			if err := b.Delete(ctx, "certs/ca/missing"); err != nil {
				t.Errorf("Delete of a missing key = %v; want nil", err)
			}
		})
	}
}

// TestSettingsAreKeptWithTheirAuditEntry: a setting never made reads as
// absent, one made reads back, and a second write replaces it. Each write has
// its audit entry.
func TestSettingsAreKeptWithTheirAuditEntry(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := audit.WithActor(context.Background(), "root")
			if v, ok, err := s.Setting(ctx, "acme.ca"); err != nil || ok || v != "" {
				t.Fatalf("a setting never made = %q, %v, %v; want absent", v, ok, err)
			}
			before := count(t, s, "audit")
			for _, want := range []string{"production", "staging"} {
				if err := s.PutSetting(ctx, "acme.ca", want); err != nil {
					t.Fatal(err)
				}
				if v, ok, err := s.Setting(ctx, "acme.ca"); err != nil || !ok || v != want {
					t.Fatalf("Setting = %q, %v, %v; want %q", v, ok, err, want)
				}
			}
			if n := count(t, s, "setting"); n != 1 {
				t.Fatalf("setting has %d rows after two writes of one key; want 1", n)
			}
			if n := count(t, s, "audit") - before; n != 2 {
				t.Fatalf("two writes made %d audit entries; want 2", n)
			}
		})
	}
}

// TestWhatAutoPanelNotesDownHasNoAuditEntry: Keep writes a setting as
// PutSetting does, several at once, and the log, which is for what somebody
// did, does not hear of it.
func TestWhatAutoPanelNotesDownHasNoAuditEntry(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			before := count(t, s, "audit")
			for _, want := range []string{"1", "2"} {
				if err := s.Keep(ctx, [2]string{"a", want}, [2]string{"b", want}); err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{"a", "b"} {
					if v, ok, err := s.Setting(ctx, k); err != nil || !ok || v != want {
						t.Fatalf("Setting(%s) = %q, %v, %v; want %q", k, v, ok, err, want)
					}
				}
			}
			if n := count(t, s, "audit") - before; n != 0 {
				t.Fatalf("it made %d audit entries; want none", n)
			}
		})
	}
}

// TestAuditLogReadsNewestFirst: the log comes back newest first, bounded by
// the limit, and narrowed to one action when asked.
func TestAuditLogReadsNewestFirst(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			for _, e := range [][2]string{{"auth.login", "ok"}, {"route.add", ""}, {"auth.login", "failed"}} {
				if err := s.Audit(ctx, "root", e[0], "subject", e[1]); err != nil {
					t.Fatal(err)
				}
			}
			all, err := s.AuditLog(ctx, "", 2)
			if err != nil || len(all) != 2 || all[0].Detail != "failed" || all[1].Action != "route.add" {
				t.Fatalf("the newest two = %+v, %v", all, err)
			}
			if all[0].ID <= all[1].ID || all[0].At == 0 || all[0].Actor != "root" {
				t.Fatalf("an entry lost a field or the order: %+v", all)
			}
			logins, err := s.AuditLog(ctx, "auth.login", 10)
			if err != nil || len(logins) != 2 || logins[0].Detail != "failed" || logins[1].Detail != "ok" {
				t.Fatalf("the logins = %+v, %v", logins, err)
			}
		})
	}
}

// TestAnAcceptedPlanIsWrittenWholeOrNotAtAll: a stack's row, where its
// definition was imported from and its plan are one transaction. When one of
// them cannot be written, none is: a first import that fails leaves no source
// recorded for a stack that has no row, and a plan for a stack that is gone
// does not change its source's record.
func TestAnAcceptedPlanIsWrittenWholeOrNotAtAll(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			sv := s.Services()
			plan := services.Pending{Step: "user", Managed: []string{"compose.yaml"}}
			first := services.Source{Path: "/srv/shop", ImportedAt: time.Unix(100, 0), SHA256: "aa"}
			if err := sv.Accept(ctx, "shop", true, &first, plan); err != nil {
				t.Fatal(err)
			}
			got, err := sv.Get(ctx, "shop")
			src, has, serr := sv.Source(ctx, "shop")
			if err != nil || got.Pending == nil || !reflect.DeepEqual(*got.Pending, plan) || serr != nil || !has || src != first {
				t.Fatalf("an accepted import: row %+v (%v), source %+v %v (%v)", got, err, src, has, serr)
			}

			// A first import of a name that has a row: refused, and its
			// source's record is not the one of the import that failed.
			again := services.Source{Path: "/srv/elsewhere", ImportedAt: time.Unix(200, 0), SHA256: "bb"}
			if err := sv.Accept(ctx, "shop", true, &again, services.Pending{Step: "pull"}); !errors.Is(err, services.ErrDuplicate) {
				t.Fatalf("a first import of a stack that is there = %v; want ErrDuplicate", err)
			}
			got, _ = sv.Get(ctx, "shop")
			if src, _, _ := sv.Source(ctx, "shop"); src != first || got.Pending == nil || got.Pending.Step != "user" {
				t.Fatalf("after the refusal: source %+v, plan %+v; want both as they were", src, got.Pending)
			}

			// A plan for a stack that has no row: refused, and no source is
			// recorded for it.
			if err := sv.Accept(ctx, "blog", false, &again, plan); !errors.Is(err, services.ErrNotFound) {
				t.Fatalf("a plan for a stack that is not there = %v; want ErrNotFound", err)
			}
			if _, has, err := sv.Source(ctx, "blog"); err != nil || has {
				t.Fatalf("a source is recorded for a stack whose plan was refused (%v)", err)
			}

			// A source applied over a stack's definition replaces its record
			// with the plan, in the same step.
			next := services.Pending{Step: "user", Managed: []string{"compose.yaml", "web.conf"}}
			if err := sv.Accept(ctx, "shop", false, &again, next); err != nil {
				t.Fatal(err)
			}
			got, _ = sv.Get(ctx, "shop")
			if src, _, _ := sv.Source(ctx, "shop"); src != again || got.Pending == nil || !reflect.DeepEqual(*got.Pending, next) {
				t.Fatalf("after a source was applied: source %+v, plan %+v", src, got.Pending)
			}
			// And a plan with no source leaves the record alone.
			if err := sv.Accept(ctx, "shop", false, nil, plan); err != nil {
				t.Fatal(err)
			}
			if src, _, _ := sv.Source(ctx, "shop"); src != again {
				t.Fatalf("a plan with no source changed the source's record: %+v", src)
			}
		})
	}
}

func TestStacksAreKeptAsTheyWereApplied(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			sv := s.Services()
			accepted := services.Pending{Step: "user"}
			if err := sv.Accept(ctx, "chat", true, nil, accepted); err != nil {
				t.Fatal(err)
			}
			if err := sv.Accept(ctx, "chat", true, nil, accepted); !errors.Is(err, services.ErrDuplicate) {
				t.Fatalf("a second stack of the name = %v; want ErrDuplicate", err)
			}
			if err := sv.Accept(ctx, "blog", true, nil, accepted); err != nil {
				t.Fatal(err)
			}
			got, err := sv.Get(ctx, "chat")
			if err != nil || got.State != services.Deploying || got.Legacy || got.Pending == nil || got.Pending.Step != "user" || len(got.Applied.Units) != 0 || !got.AppliedAt.IsZero() {
				t.Fatalf("a new stack = %+v, %v", got, err)
			}

			applied := services.Applied{
				Manifest: services.NewManifest([]services.Input{{Path: "compose.yaml", Mode: 0o400, Size: 12, SHA256: "aa"}}),
				Units: []services.UnitFile{{Path: ".config/containers/systemd/chat-web.container", Kind: services.KindContainer, Service: "web",
					Body: "[Container]\nExec=\"a b\" 100%%\n", Image: "example.com/web:1", Digest: "sha256:aa",
					Ports: []services.PortUse{{Proto: "tcp", From: 8080, To: 8080}}, Inputs: []string{"web.conf"}, Needs: []string{"db"}}},
				Data: []string{"data"},
			}
			pending := services.Pending{Step: "pull", Managed: []string{"compose.yaml", "web.conf"}, Applied: applied}
			if err := sv.SetPending(ctx, "chat", pending); err != nil {
				t.Fatal(err)
			}
			got, err = sv.Get(ctx, "chat")
			if err != nil || got.Pending == nil || !reflect.DeepEqual(*got.Pending, pending) || got.State != services.Deploying {
				t.Fatalf("a stack with an apply in flight = %+v, %v", got, err)
			}
			if err := sv.SetApplied(ctx, "chat", applied); err != nil {
				t.Fatal(err)
			}
			if err := sv.SetStopped(ctx, "chat", []string{"web"}); err != nil {
				t.Fatal(err)
			}
			got, err = sv.Get(ctx, "chat")
			if err != nil || got.State != services.Deployed || got.Pending != nil || !reflect.DeepEqual(got.Applied, applied) ||
				!reflect.DeepEqual(got.Stopped, []string{"web"}) || got.AppliedAt.IsZero() {
				t.Fatalf("an applied stack = %+v, %v; want what was applied, nothing pending, and when", got, err)
			}
			if err := sv.SetStopped(ctx, "chat", nil); err != nil {
				t.Fatal(err)
			}
			if got, _ = sv.Get(ctx, "chat"); len(got.Stopped) != 0 {
				t.Fatalf("stopped = %v; want none", got.Stopped)
			}
			if err := sv.SetState(ctx, "chat", services.Removing); err != nil {
				t.Fatal(err)
			}
			all, err := sv.All(ctx)
			if err != nil || len(all) != 2 || all[0].Name != "blog" || all[1].Name != "chat" || all[1].State != services.Removing {
				t.Fatalf("All = %+v, %v; want both, by name", all, err)
			}
			if err := sv.Remove(ctx, "chat"); err != nil {
				t.Fatal(err)
			}
			for what, err := range map[string]error{
				"Get":        func() error { _, err := sv.Get(ctx, "chat"); return err }(),
				"SetState":   sv.SetState(ctx, "chat", services.Removing),
				"SetPending": sv.SetPending(ctx, "chat", pending),
				"SetApplied": sv.SetApplied(ctx, "chat", applied),
				"SetStopped": sv.SetStopped(ctx, "chat", nil),
				"Remove":     sv.Remove(ctx, "chat"),
			} {
				if !errors.Is(err, services.ErrNotFound) {
					t.Errorf("%s of a removed stack = %v; want ErrNotFound", what, err)
				}
			}

			// A row an older AutoPanel wrote from a template is read as one.
			if _, err := s.conn.ExecContext(ctx, s.q("INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 1)"),
				"turn", "turn", `{"realm":"turn.example.com"}`, "deployed"); err != nil {
				t.Fatal(err)
			}
			if got, err := sv.Get(ctx, "turn"); err != nil || !got.Legacy || got.State != services.Deployed {
				t.Fatalf("a templated row = %+v, %v; want it marked", got, err)
			}
			if err := sv.Remove(ctx, "turn"); err != nil {
				t.Fatal(err)
			}
			if err := sv.Remove(ctx, "blog"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAPrivilegedActionsEntryCarriesItsOutcome(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			id, err := s.AuditAttempt(ctx, "root (local:0)", "services.deploy", `name "turn"`)
			if err != nil || id == 0 {
				t.Fatalf("AuditAttempt = %d, %v", id, err)
			}
			log, err := s.AuditLog(ctx, "", 1)
			if err != nil || len(log) != 1 || log[0].ID != id || log[0].Outcome != "attempt" || log[0].Action != "services.deploy" {
				t.Fatalf("the entry before the action = %+v, %v", log, err)
			}
			if err := s.AuditResult(ctx, id, "services.old_podman"); err != nil {
				t.Fatal(err)
			}
			if err := s.Audit(ctx, "root", "auth.login", "user root", "ok"); err != nil {
				t.Fatal(err)
			}
			log, err = s.AuditLog(ctx, "", 2)
			if err != nil || len(log) != 2 || log[1].Outcome != "services.old_podman" || log[0].Outcome != "" {
				t.Fatalf("the entries after = %+v, %v", log, err)
			}
		})
	}
}

// TestForwardsWriteWithTheirAuditEntry: a forward is kept as it was given,
// by name, each write with its audit entry in the same transaction; a name
// twice is refused and leaves no entry; an update never renames.
func TestForwardsWriteWithTheirAuditEntry(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := audit.WithActor(context.Background(), "local:1000")
			fs := s.Forwards()
			before := count(t, s, "audit")
			in := forward.Forward{Name: "game", Proto: "tcp", From: 25565, To: 25570, Target: "127.0.0.1:26000", Proxy: true,
				Allow: []string{"203.0.113.0/24", "2001:db8::/32"}, PerClient: 4, IdleSecs: 120}
			a, err := fs.Add(ctx, in)
			in.ID = a.ID
			if err != nil || a.ID == 0 || !reflect.DeepEqual(a, in) {
				t.Fatalf("Add = %+v, %v; want %+v", a, err, in)
			}
			if _, err := fs.Add(ctx, forward.Forward{Name: "game", Proto: "tcp", From: 1, To: 1, Target: "10.0.0.1:1"}); !errors.Is(err, forward.ErrDuplicate) {
				t.Fatalf("a name twice = %v; want forward.ErrDuplicate", err)
			}
			if _, err := fs.Add(ctx, forward.Forward{Name: "alpha", Proto: "tcp", From: 9000, To: 9000, Target: "10.0.0.1:1"}); err != nil {
				t.Fatal(err)
			}
			if n := count(t, s, "audit") - before; n != 2 {
				t.Fatalf("audit grew by %d after two adds and a refused one; want 2", n)
			}
			u, err := fs.Update(ctx, forward.Forward{ID: a.ID, Name: "renamed", Proto: "tcp", From: 25565, To: 25565, Target: "10.0.0.5:22"})
			if err != nil || u.Name != "game" || u.To != 25565 || u.Target != "10.0.0.5:22" || u.Proxy || len(u.Allow) != 0 || u.PerClient != 0 {
				t.Fatalf("Update = %+v, %v; want everything but the name replaced", u, err)
			}
			if _, err := fs.Update(ctx, forward.Forward{ID: 999, Proto: "tcp", From: 1, To: 1, Target: "10.0.0.1:1"}); !errors.Is(err, forward.ErrNotFound) {
				t.Fatalf("Update of a missing forward = %v", err)
			}
			all, err := fs.All(ctx)
			if err != nil || len(all) != 2 || all[0].Name != "alpha" || !reflect.DeepEqual(all[1], u) {
				t.Fatalf("All = %+v, %v; want alpha then game", all, err)
			}
			if got, err := fs.Remove(ctx, a.ID); err != nil || got.Name != "game" {
				t.Fatalf("Remove = %+v, %v", got, err)
			}
			if _, err := fs.Remove(ctx, a.ID); !errors.Is(err, forward.ErrNotFound) {
				t.Fatalf("a second Remove = %v", err)
			}
			if n := count(t, s, "audit") - before; n != 4 {
				t.Fatalf("audit grew by %d; want 4 (two adds, an update, a remove)", n)
			}
		})
	}
}

// TestSettingsOfOneSetAreKeptTogether: when one can't be written, none is, nor
// an audit entry of any; and all are when each can.
func TestSettingsOfOneSetAreKeptTogether(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			refuse, allow := `CREATE TRIGGER setting_refuses BEFORE INSERT ON setting WHEN NEW.key = 'test.refused' BEGIN SELECT RAISE(ABORT, 'refused'); END`, "DROP TRIGGER setting_refuses"
			if s.Engine() == dao.DialectPostgres {
				refuse, allow = "ALTER TABLE setting ADD CONSTRAINT setting_refuses CHECK (key <> 'test.refused')", "ALTER TABLE setting DROP CONSTRAINT setting_refuses"
			}
			if _, err := s.conn.ExecContext(ctx, refuse); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = s.conn.ExecContext(ctx, allow)
				_, _ = s.conn.ExecContext(ctx, "DELETE FROM setting WHERE key LIKE 'test.%'")
			})
			if err := s.PutSettings(ctx, [2]string{"test.host", "old"}, [2]string{"test.allow", "few"}); err != nil {
				t.Fatal(err)
			}
			entries := func() int {
				t.Helper()
				list, err := s.AuditLog(ctx, "setting.set", 1000)
				if err != nil {
					t.Fatal(err)
				}
				return len(list)
			}
			was := entries()
			if err := s.PutSettings(ctx, [2]string{"test.allow", "all"}, [2]string{"test.host", "new"}, [2]string{"test.refused", "x"}); err == nil {
				t.Fatal("a setting that can't be written was no error")
			}
			for key, want := range map[string]string{"test.host": "old", "test.allow": "few"} {
				if got, _, err := s.Setting(ctx, key); err != nil || got != want {
					t.Errorf("%s is %q, %v; want %q", key, got, err, want)
				}
			}
			if n := entries(); n != was {
				t.Errorf("%d audit entries of a set that was not kept", n-was)
			}
		})
	}
}
