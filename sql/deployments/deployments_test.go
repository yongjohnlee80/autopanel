package deployments_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/dao/deploy"
	"github.com/yongjohnlee80/golib/dao/postgres"
	"github.com/yongjohnlee80/golib/dao/sqlite"

	"github.com/yongjohnlee80/autopanel/sql/deployments"
)

// released is every released script's digest, by engine and name. A released
// script NEVER changes: the ledger records the digest it was applied with, and
// an edit under the same name is a schema no store agrees with. A script adds
// its line here when it ships in a tagged release; an existing line never
// changes.
var released = map[string]map[string]string{
	dao.DialectSQLite: {
		"000001_update_initialize_tables.sql":   "50801c47a5435790462bb43ef2d70475f72f080306b6ef728d81b3b54e21d333", // v0.1.0
		"000002_update_services.sql":            "65908f8fa102b99396452c8fb154fc958e4cbb68482bad45953cc97ddd53c7c7", // v0.2.2
		"000002_revert_services.sql":            "e936ea57cfe85dd6d7b4cbb67adf7515ae6c17d2f6dbf0e5ebbd0bc3293d8cee", // v0.2.2
		"000003_update_stacks.sql":              "bb28b720c35ad1ed4a9eda337ef37b5697911349e52d412c447461699c5f9590", // v0.2.3
		"000003_revert_stacks.sql":              "103a64e2539b09af598443963b3d82ceff59b1e9d07dc37c8f9c92e5b18d0ee6", // v0.2.3
		"000004_update_domains_and_sources.sql": "0a8364d8d0c715dcc4bc6e7b63f7d0729f450115d805e30be4d48974588a7e4c", // v0.2.4
		"000004_revert_domains_and_sources.sql": "a6412e9bbd8449189987d39394c048ff66196d1a7e1fbfb91711fb0ed02bc4cb", // v0.2.4
		"000005_update_mail.sql":                "f5c6433873bf6e1fb55e2d30436aeb6b9c433488e5094f169de00f595c197ac7", // v0.2.5
		"000005_revert_mail.sql":                "0239f75ab767daddd50989dc3a3b0cfa0b2d22d21436e41166eea1da7517c3e4", // v0.2.5
		"000006_update_users_and_tokens.sql":    "5155eebabab4eea8375b1b4057d765ab790e2a9671de94ae0184d8c59fd1d2ea", // v0.2.6
		"000006_revert_users_and_tokens.sql":    "fff709b3d92cd14169a35161c2e45919e40393b5cc539ca57f22d4857159b4c9", // v0.2.6
	},
	dao.DialectPostgres: {
		"000001_update_initialize_tables.sql":   "c6ba5f47590ab15655f6c4be17ccce0d0b617678d83d58a241c9d015736f41e7", // v0.1.0
		"000002_update_services.sql":            "3cf75898ae3e63188de424366fecc3c16f5d17962c1df4079737f15c0ccde6ff", // v0.2.2
		"000002_revert_services.sql":            "e936ea57cfe85dd6d7b4cbb67adf7515ae6c17d2f6dbf0e5ebbd0bc3293d8cee", // v0.2.2
		"000003_update_stacks.sql":              "f8775991ce9e36392beb7c41e8b9d93225b813c1cc13503242c27b02e9ffe4d7", // v0.2.3
		"000003_revert_stacks.sql":              "103a64e2539b09af598443963b3d82ceff59b1e9d07dc37c8f9c92e5b18d0ee6", // v0.2.3
		"000004_update_domains_and_sources.sql": "b74983a9b59a4413718445c96891db9c23c5c084bdbffe0511ca9f3676537130", // v0.2.4
		"000004_revert_domains_and_sources.sql": "a6412e9bbd8449189987d39394c048ff66196d1a7e1fbfb91711fb0ed02bc4cb", // v0.2.4
		"000005_update_mail.sql":                "b5b57e65063d35c6ed7b52aa4cc4440eee8d561f3e76e2c09fafd7b9b6669fd0", // v0.2.5
		"000005_revert_mail.sql":                "0239f75ab767daddd50989dc3a3b0cfa0b2d22d21436e41166eea1da7517c3e4", // v0.2.5
		"000006_update_users_and_tokens.sql":    "4829a9db84610055c9b0a26c134bd68499f1c9d276348abbe0b94478d1dbfcbd", // v0.2.6
		"000006_revert_users_and_tokens.sql":    "fff709b3d92cd14169a35161c2e45919e40393b5cc539ca57f22d4857159b4c9", // v0.2.6
	},
}

func names(t *testing.T, engine string) []string {
	t.Helper()
	entries, err := fs.ReadDir(deployments.FS(), engine)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestEveryEngineNamesTheSameScripts(t *testing.T) {
	want := names(t, deployments.Engines[0])
	for _, engine := range deployments.Engines[1:] {
		got := names(t, engine)
		if len(got) != len(want) {
			t.Fatalf("%s has %d scripts, %s has %d: %v vs %v", engine, len(got), deployments.Engines[0], len(want), got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s names %q where %s names %q", engine, got[i], deployments.Engines[0], want[i])
			}
		}
	}
}

func TestEveryEngineLoads(t *testing.T) {
	for _, engine := range deployments.Engines {
		if _, err := deploy.Load(deployments.FS(), engine); err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
	}
}

func TestReleasedScriptsAreUnchanged(t *testing.T) {
	for engine, scripts := range released {
		for name, want := range scripts {
			b, err := fs.ReadFile(deployments.FS(), path.Join(engine, name))
			if err != nil {
				t.Fatalf("released %s/%s is gone: %v", engine, name, err)
			}
			sum := sha256.Sum256(b)
			if got := hex.EncodeToString(sum[:]); got != want {
				t.Errorf("released %s/%s changed: digest %s, released %s", engine, name, got, want)
			}
		}
	}
}

func openSQLite(t *testing.T) dao.DataConn {
	t.Helper()
	p := filepath.Join(t.TempDir(), "store.db")
	db, err := sqlite.Open(context.Background(), "file:"+p+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// applyAndCheck applies every script, then checks the constraints the gate and
// the one-instance rule rely on.
func applyAndCheck(t *testing.T, db dao.DataConn) {
	t.Helper()
	ctx := context.Background()
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	st, err := deployments.Runner().Apply(ctx, db)
	if err != nil || len(st.Pending) != 0 || len(st.Applied) == 0 {
		t.Fatalf("a second Apply = %+v, %v; want nothing pending", st, err)
	}
	exec := func(q string, args ...any) error {
		_, err := db.ExecContext(ctx, q, args...)
		return err
	}
	if err := exec("INSERT INTO route(host, path_prefix, upstream, created_at, updated_at) VALUES ('example.com', '/', 'http://127.0.0.1:8080', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{
		"a second route for one host and prefix": "INSERT INTO route(host, path_prefix, upstream, created_at, updated_at) VALUES ('example.com', '/', 'http://127.0.0.1:9090', 0, 0)",
		"a host that is not lower case":          "INSERT INTO route(host, path_prefix, upstream, created_at, updated_at) VALUES ('Example.org', '/', 'http://127.0.0.1:8080', 0, 0)",
		"an empty host":                          "INSERT INTO route(host, path_prefix, upstream, created_at, updated_at) VALUES ('', '/', 'http://127.0.0.1:8080', 0, 0)",
		"a prefix without a leading slash":       "INSERT INTO route(host, path_prefix, upstream, created_at, updated_at) VALUES ('example.net', 'api', 'http://127.0.0.1:8080', 0, 0)",
		"a second store lease":                   "INSERT INTO store_lease(id, holder, started_at, renewed_at) VALUES (2, 'b', 0, 0)",
	}
	if err := exec("INSERT INTO store_lease(id, holder, started_at, renewed_at) VALUES (1, 'a', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	// 000002: a service's name is lower case and unique, and its state is one of three.
	if err := exec("INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('turn', 'turn', '{}', 'deploying', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	refused["a second service of one name"] = "INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('turn', 'turn', '{}', 'deployed', 0, 0)"
	refused["a service name that is not lower case"] = "INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('Mail', 'turn', '{}', 'deployed', 0, 0)"
	refused["a state that is none"] = "INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('mail', 'turn', '{}', 'running', 0, 0)"
	if err := exec("INSERT INTO audit(at, actor, action, subject, outcome) VALUES (0, 'root', 'services.deploy', 'turn', 'attempt')"); err != nil {
		t.Fatal(err)
	}
	// 000003: a stack's row keeps what was applied, and starts with none of it.
	if err := exec("UPDATE service SET applied = '{}', applied_at = 1, stopped = '[\"web\"]', pending = '{}' WHERE name = 'turn'"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('blog', '', '{}', 'deploying', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT applied, applied_at, stopped, pending FROM service WHERE name = 'blog'")
	if err != nil {
		t.Fatal(err)
	}
	var applied, stopped, pending string
	var at int64
	if !rows.Next() {
		t.Fatal("the new stack's row is not there")
	}
	if err := rows.Scan(&applied, &at, &stopped, &pending); err != nil || applied != "" || at != 0 || stopped != "[]" || pending != "" {
		t.Fatalf("a new stack's row = %q, %d, %q, %q, %v; want nothing applied, stopped or pending", applied, at, stopped, pending, err)
	}
	_ = rows.Close()
	// 000004: every route's host became a domain; a domain is lower case and
	// unique; a stack's source is kept by its name.
	if err := exec("INSERT INTO domain(name, created_at) VALUES ('example.org', 0)"); err != nil {
		t.Fatal(err)
	}
	refused["a second domain of one name"] = "INSERT INTO domain(name, created_at) VALUES ('example.com', 0)" // after the re-apply, the route's host
	refused["a domain that is not lower case"] = "INSERT INTO domain(name, created_at) VALUES ('Example.net', 0)"
	if err := exec("INSERT INTO stack_source(name, path, imported_at, sha256) VALUES ('blog', '/home/admin/blog', 0, 'aa')"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO stack_source(name, path, imported_at, sha256) VALUES ('blog', '/x', 0, 'bb')"); err == nil {
		t.Error("the store accepted a second source of one stack")
	}
	// 000005: one mail server; its host and its domains are lower case; a
	// record and a DKIM key are kept once per name.
	if err := exec("INSERT INTO mail(id, host, created_at) VALUES (1, 'mail.example.org', 0)"); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{ // checked here: the tables are emptied by the revert below
		"a second mail server":               "INSERT INTO mail(id, host, created_at) VALUES (2, 'mx.example.org', 0)",
		"a mail host that is not lower case": "UPDATE mail SET host = 'Mail.example.org'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	if err := exec("INSERT INTO mail_domain(name, created_at) VALUES ('example.org', 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO mail_domain(name, created_at) VALUES ('example.org', 0)"); err == nil {
		t.Error("the store accepted a mail domain twice")
	}
	if err := exec("INSERT INTO mail_record(domain, name, type, value, remote_id, updated_at) VALUES ('example.org', 'example.org', 'MX', '10 mail.example.org.', 'r1', 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO mail_record(domain, name, type, value, remote_id, updated_at) VALUES ('example.org', 'example.org', 'MX', 'x', 'r2', 0)"); err == nil {
		t.Error("the store accepted a record twice")
	}
	if err := exec("INSERT INTO mail_dkim(domain, selector, step, since) VALUES ('example.org', 'ap202611e', 'created', 0)"); err != nil {
		t.Fatal(err)
	}
	// 000006: users with roles (the existing root an admin), their factors,
	// recovery codes and tokens; a token's role is a role.
	if err := exec("INSERT INTO app_user(name, created_at) VALUES ('root', 0)"); err != nil {
		t.Fatal(err)
	}
	rows, err = db.QueryContext(ctx, "SELECT role, verifier, must_change, totp FROM app_user WHERE name = 'root'")
	if err != nil {
		t.Fatal(err)
	}
	var role, verifier string
	var mustChange, totp int64
	if !rows.Next() {
		t.Fatal("root's row is not there")
	}
	if err := rows.Scan(&role, &verifier, &mustChange, &totp); err != nil || role != "admin" || verifier != "" || mustChange != 0 || totp != 0 {
		t.Fatalf("an existing user after 000006 = %q, %q, %d, %d, %v; want an admin as it was", role, verifier, mustChange, totp, err)
	}
	_ = rows.Close()
	if err := exec("INSERT INTO api_token(user_id, name, hash, role, created_at, expires_at) SELECT id, 'backup', '\\x01', 'viewer', 0, 1 FROM app_user WHERE name = 'root'"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO api_token(user_id, name, hash, role, created_at, expires_at) SELECT id, 'bad', '\\x02', 'god', 0, 1 FROM app_user WHERE name = 'root'"); err == nil {
		t.Error("the store accepted a token of no role")
	}
	if err := exec("INSERT INTO recovery_code(user_id, hash) SELECT id, '\\x03' FROM app_user WHERE name = 'root'"); err != nil {
		t.Fatal(err)
	}
	// 000007: the rules AutoPanel created, each with its owner and state.
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a1', 'mail', '{}', 'open', 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a2', 'stack:chat', '{}', 'opening', 0)"); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"a rule twice":         "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a1', 'mail', '{}', 'open', 0)",
		"an owner of no kind":  "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a3', 'admin', '{}', 'open', 0)",
		"a stack with no name": "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a4', 'stack:', '{}', 'open', 0)",
		"a state of no kind":   "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a5', 'mail', '{}', 'shut', 0)",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	// 000008: forwards, and a forward as the owner of a firewall rule. The
	// rules made before it are as they were.
	if err := exec("INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('game', 'tcp', 25565, 25565, '127.0.0.1:25565', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('f1', 'forward:game', '{}', 'open', 0)"); err != nil {
		t.Fatalf("a forward as a rule's owner: %v", err)
	}
	for what, q := range map[string]string{
		"a forward's name twice":    "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('game', 'tcp', 1000, 1000, '127.0.0.1:1', 0, 0)",
		"a forward of no protocol":  "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('a', 'sctp', 1000, 1000, '127.0.0.1:1', 0, 0)",
		"a range that runs back":    "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('b', 'tcp', 2000, 1000, '127.0.0.1:1', 0, 0)",
		"a port past 65535":         "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('c', 'tcp', 70000, 70000, '127.0.0.1:1', 0, 0)",
		"a forward with no target":  "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('d', 'tcp', 1000, 1000, '', 0, 0)",
		"a name in capitals":        "INSERT INTO forward(name, proto, port_from, port_to, target, created_at, updated_at) VALUES ('Game2', 'tcp', 1000, 1000, '127.0.0.1:1', 0, 0)",
		"a forward with no name":    "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('f2', 'forward:', '{}', 'open', 0)",
		"still an owner of no kind": "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('f3', 'admin', '{}', 'open', 0)",
		"still a state of no kind":  "INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('f4', 'mail', '{}', 'shut', 0)",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	// 000009: tunnel agents. An agent is waiting with a token or enrolled
	// with a key, never both and never neither; a key is one agent's.
	key := strings.Repeat("ab", 32)
	if err := exec("INSERT INTO tunnel_agent(name, token_id, token_hash, token_expires, created_at) VALUES ('nas', 't1', 'h1', 10, 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO tunnel_agent(name, pubkey, created_at) VALUES ('home', '" + key + "', 0)"); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"an agent's name twice":             "INSERT INTO tunnel_agent(name, token_id, created_at) VALUES ('nas', 't2', 0)",
		"a name in capitals":                "INSERT INTO tunnel_agent(name, token_id, created_at) VALUES ('NAS2', 't3', 0)",
		"an agent with no name":             "INSERT INTO tunnel_agent(name, token_id, created_at) VALUES ('', 't4', 0)",
		"an agent with no key and no token": "INSERT INTO tunnel_agent(name, created_at) VALUES ('a', 0)",
		"an agent with a key and a token":   "INSERT INTO tunnel_agent(name, pubkey, token_id, created_at) VALUES ('b', '" + strings.Repeat("cd", 32) + "', 't5', 0)",
		"a key that is no digest":           "INSERT INTO tunnel_agent(name, pubkey, created_at) VALUES ('c', 'abcd', 0)",
		"one key for two agents":            "INSERT INTO tunnel_agent(name, pubkey, created_at) VALUES ('d', '" + key + "', 0)",
		"one token for two agents":          "INSERT INTO tunnel_agent(name, token_id, created_at) VALUES ('e', 't1', 0)",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	// 000010: sites, a tree of folders and documents each. A site has one
	// root folder (no parent, no slug, no owner, public); every other node a
	// parent and a slug unique among its siblings. A document is private
	// unless said, active only when public html, its owner a user who cannot
	// be removed while it is theirs; two resources of one document cannot
	// differ only by case; a folder is not removed while it holds anything.
	if err := exec("INSERT INTO site(host, created_at) VALUES ('blog.example.com', 0)"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO site_node(site_id, kind, slug, visibility, created_at, updated_at) SELECT id, 'folder', '', 'public', 0, 0 FROM site WHERE host = 'blog.example.com'"); err != nil {
		t.Fatalf("a site's root folder: %v", err)
	}
	const root = "(SELECT n.id FROM site_node n JOIN site s ON s.id = n.site_id WHERE s.host = 'blog.example.com' AND n.parent_id IS NULL)"
	node := func(kind, slug, format, more, values string) string {
		return "INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, source, sha256, created_at, updated_at" + more + ") SELECT s.id, " + root + ", '" + kind + "', '" + slug + "', '" + format + "', u.id, 'x', 'h', 0, 0" + values + " FROM site s, app_user u WHERE s.host = 'blog.example.com' AND u.name = 'root'"
	}
	doc := func(slug, more, values string) string { return node("doc", slug, "md", more, values) }
	if err := exec(doc("first", "", "")); err != nil {
		t.Fatalf("the first document: %v", err)
	}
	if err := exec(node("folder", "guides", "", "", "")); err != nil {
		t.Fatalf("a folder: %v", err)
	}
	if err := exec("INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, created_at, updated_at) SELECT s.id, g.id, 'doc', 'first', 'md', u.id, 0, 0 FROM site s, app_user u, site_node g WHERE s.host = 'blog.example.com' AND u.name = 'root' AND g.slug = 'guides'"); err != nil {
		t.Fatalf("one slug in two folders: %v", err)
	}
	rows, err = db.QueryContext(ctx, "SELECT visibility, active, generation, version FROM site_node WHERE slug = 'first' AND kind = 'doc' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	var level string
	var activeDoc, generation, version int64
	if !rows.Next() {
		t.Fatal("the document is not there")
	}
	if err := rows.Scan(&level, &activeDoc, &generation, &version); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if level != "private" || activeDoc != 0 || generation != 1 || version != 1 {
		t.Fatalf("a document with nothing said is %s, active %d, generation %d, version %d; want private, 0, 1, 1", level, activeDoc, generation, version)
	}
	const first = "(SELECT MIN(id) FROM site_node WHERE slug = 'first')"
	if err := exec("INSERT INTO site_resource(doc_id, name, name_fold, mime, size, sha256, data) SELECT " + first + ", 'Flow.png', 'flow.png', 'image/png', 1, 'h', 'x'"); err != nil {
		t.Fatalf("a resource: %v", err)
	}
	if err := exec("INSERT INTO site_node_share(node_id, user_id) SELECT " + first + ", u.id FROM app_user u WHERE u.name = 'root'"); err != nil {
		t.Fatalf("a share: %v", err)
	}
	for what, q := range map[string]string{
		"a site's host twice":                     "INSERT INTO site(host, created_at) VALUES ('blog.example.com', 0)",
		"a host in capitals":                      "INSERT INTO site(host, created_at) VALUES ('Blog2.example.com', 0)",
		"a site with no host":                     "INSERT INTO site(host, created_at) VALUES ('', 0)",
		"a content host that is the site's own":   "INSERT INTO site(host, content_host, created_at) VALUES ('a.example.com', 'a.example.com', 0)",
		"a second root folder":                    "INSERT INTO site_node(site_id, kind, slug, visibility, created_at, updated_at) SELECT id, 'folder', '', 'public', 0, 0 FROM site WHERE host = 'blog.example.com'",
		"a root that is a document":               "INSERT INTO site_node(site_id, kind, slug, format, visibility, created_at, updated_at) SELECT id, 'doc', '', 'md', 'public', 0, 0 FROM site WHERE host = 'blog.example.com'",
		"a node with no slug":                     doc("", "", ""),
		"a node of no kind":                       node("page", "ninth", "md", "", ""),
		"a folder with a format":                  node("folder", "tenth", "md", "", ""),
		"a node of no owner":                      "INSERT INTO site_node(site_id, parent_id, kind, slug, format, created_at, updated_at) SELECT s.id, " + root + ", 'doc', 'eleventh', 'md', 0, 0 FROM site s WHERE s.host = 'blog.example.com'",
		"a node in no folder":                     "INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, created_at, updated_at) SELECT s.id, 999999, 'doc', 'twelfth', 'md', u.id, 0, 0 FROM site s, app_user u WHERE s.host = 'blog.example.com' AND u.name = 'root'",
		"a slug twice in one folder":              doc("first", "", ""),
		"a folder and a document of one slug":     node("folder", "first", "", "", ""),
		"a slug in capitals":                      doc("Second", "", ""),
		"a level of no kind":                      doc("third", ", visibility", ", 'secret'"),
		"a format of no kind":                     node("doc", "fourth", "pdf", "", ""),
		"an active document that is private":      doc("fifth", ", active", ", 1"),
		"an active Markdown document":             doc("sixth", ", active, visibility", ", 1, 'public'"),
		"a document of no site":                   "INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, created_at, updated_at) SELECT 999999, " + root + ", 'doc', 'seventh', 'md', u.id, 0, 0 FROM app_user u WHERE u.name = 'root'",
		"a document of no user":                   "INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, created_at, updated_at) SELECT s.id, " + root + ", 'doc', 'eighth', 'md', 999999, 0, 0 FROM site s WHERE s.host = 'blog.example.com'",
		"a resource's name twice but for case":    "INSERT INTO site_resource(doc_id, name, name_fold, mime, size, sha256, data) SELECT " + first + ", 'flow.PNG', 'flow.png', 'image/png', 1, 'h', 'x'",
		"a resource whose folded name is not its": "INSERT INTO site_resource(doc_id, name, name_fold, mime, size, sha256, data) SELECT " + first + ", 'A.png', 'b.png', 'image/png', 1, 'h', 'x'",
		"a share twice":                           "INSERT INTO site_node_share(node_id, user_id) SELECT " + first + ", u.id FROM app_user u WHERE u.name = 'root'",
		"removing a user who owns a document":     "DELETE FROM app_user WHERE name = 'root'",
		"removing a folder that holds something":  "DELETE FROM site_node WHERE slug = 'guides'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	if err := exec(node("doc", "demo", "html", ", visibility, active", ", 'public', 1")); err != nil {
		t.Fatalf("an active public html document: %v", err)
	}
	if err := exec("DELETE FROM site"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"site_node", "site_node_share", "site_resource"} {
		if n, err := countRows(ctx, db, table); err != nil || n != 0 {
			t.Fatalf("%d rows of %s outlived their site: %v", n, table, err)
		}
	}
	// 000011: browser sessions. A session's hash and key are 32 bytes, its host
	// app or admin, its user a user; a user's sessions go with the user.
	hash := "'" + strings.Repeat("a", 32) + "'"
	if err := exec("INSERT INTO app_user(name, created_at) VALUES ('sess', 0)"); err != nil {
		t.Fatal(err)
	}
	sess := func(id, key, host, user string) string {
		return "INSERT INTO web_session(id_hash, csrf_key, user_id, host, created_at, seen_at) SELECT " + id + ", " + key + ", " + user + ", '" + host + "', 10, 10 FROM app_user WHERE name = 'sess'"
	}
	if err := exec(sess(hash, hash, "app", "id")); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"a session's hash twice":       sess(hash, hash, "admin", "id"),
		"a hash that is no digest":     sess("'short'", hash, "app", "id"),
		"a key that is no key":         sess("'"+strings.Repeat("b", 32)+"'", "'short'", "app", "id"),
		"a session on no host":         sess("'"+strings.Repeat("c", 32)+"'", hash, "api", "id"),
		"a session of no user":         sess("'"+strings.Repeat("d", 32)+"'", hash, "app", "999999"),
		"a session seen before it was": "INSERT INTO web_session(id_hash, csrf_key, user_id, host, created_at, seen_at) SELECT '" + strings.Repeat("e", 32) + "', " + hash + ", id, 'app', 10, 9 FROM app_user WHERE name = 'sess'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	if err := exec("DELETE FROM app_user WHERE name = 'sess'"); err != nil {
		t.Fatal(err)
	}
	if n, err := countRows(ctx, db, "web_session"); err != nil || n != 0 {
		t.Fatalf("%d sessions outlived their user: %v", n, err)
	}
	// 000012: what is built of a site and of its held nodes, a protected
	// node's verifier, and grants. Each goes with its site or its node.
	if err := exec("INSERT INTO app_user(name, created_at) VALUES ('held', 0)"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO site(host, created_at) VALUES ('held.example.com', 0)",
		"INSERT INTO site_node(site_id, kind, slug, visibility, created_at, updated_at) SELECT id, 'folder', '', 'public', 0, 0 FROM site WHERE host = 'held.example.com'",
		"INSERT INTO site_node(site_id, parent_id, kind, slug, format, owner_id, visibility, created_at, updated_at) SELECT n.site_id, n.id, 'doc', 'notes', 'md', u.id, 'protected', 0, 0 FROM site_node n, app_user u WHERE n.slug = '' AND u.name = 'held' AND n.site_id = (SELECT id FROM site WHERE host = 'held.example.com')",
		"INSERT INTO site_built(site_id, fingerprint) SELECT id, 'f' FROM site WHERE host = 'held.example.com'",
		"INSERT INTO site_held(node_id, site_id, fingerprint, build, built_at) SELECT id, site_id, 'f', 1, 0 FROM site_node WHERE slug = 'notes'",
		"INSERT INTO site_protect(node_id, verifier) SELECT id, 'v' FROM site_node WHERE slug = 'notes'",
		"INSERT INTO site_grant(id_hash, site_id, node_id, generation, issued_at, expires_at) SELECT " + hash + ", site_id, id, 1, 10, 20 FROM site_node WHERE slug = 'notes'",
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for what, q := range map[string]string{
		"a second build of a node":  "INSERT INTO site_held(node_id, site_id, fingerprint, build, built_at) SELECT id, site_id, 'g', 2, 0 FROM site_node WHERE slug = 'notes'",
		"a held build numbered 0":   "UPDATE site_held SET build = 0",
		"an empty verifier":         "UPDATE site_protect SET verifier = ''",
		"a grant's hash twice":      "INSERT INTO site_grant(id_hash, site_id, node_id, generation, issued_at, expires_at) SELECT " + hash + ", site_id, id, 1, 10, 20 FROM site_node WHERE slug = 'notes'",
		"a grant that is no digest": "INSERT INTO site_grant(id_hash, site_id, node_id, generation, issued_at, expires_at) SELECT 'short', site_id, id, 1, 10, 20 FROM site_node WHERE slug = 'notes'",
		"a grant that never was":    "INSERT INTO site_grant(id_hash, site_id, node_id, generation, issued_at, expires_at) SELECT '" + strings.Repeat("f", 32) + "', site_id, id, 1, 10, 10 FROM site_node WHERE slug = 'notes'",
		"a grant for no node":       "INSERT INTO site_grant(id_hash, site_id, node_id, generation, issued_at, expires_at) SELECT '" + strings.Repeat("g", 32) + "', id, 999999, 1, 10, 20 FROM site WHERE host = 'held.example.com'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	if err := exec("DELETE FROM site WHERE host = 'held.example.com'"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"site_built", "site_held", "site_protect", "site_grant"} {
		if n, err := countRows(ctx, db, table); err != nil || n != 0 {
			t.Fatalf("%d rows of %s outlived their site: %v", n, table, err)
		}
	}
	if err := exec("DELETE FROM app_user WHERE name = 'held'"); err != nil {
		t.Fatal(err)
	}
	checkDrive(t, ctx, db)
	checkMailBox(t, ctx, db)
	checkDevices(t, ctx, db)
	checkBackups(t, ctx, db)
	checkFreshCodes(t, ctx, db)
	checkFactors(t, ctx, db)
	checkMemory(t, ctx, db)
	checkThemes(t, ctx, db)
	checkDeployTokens(t, ctx, db)
	checkStackIDs(t, ctx, db)
	if name, err := deployments.Runner().Revert(ctx, db, 15); err != nil {
		t.Fatalf("reverting 000015 = %q, %v", name, err)
	}
	if err := exec("SELECT id FROM drive_device"); err == nil {
		t.Fatal("the drive_device table outlived its revert")
	}
	// what a device uploaded is still there, with a session no cookie has; what
	// it was still sending is dead, and only that one's room is given back
	for _, rows := range []string{
		"drive_content WHERE object = 'whole-by-device' AND state = 'whole' AND length(session) = 32",
		"drive_content WHERE object = 'by-device' AND state = 'dead' AND owner_id IS NULL AND died_at > 0 AND length(session) = 32",
		"drive_content WHERE object = 'sent-by-device' AND state = 'dead' AND owner_id IS NULL AND died_at > 0 AND length(session) = 32",
		"drive_content WHERE object = 'by-session' AND state = 'pending' AND session = " + "'" + strings.Repeat("s", 32) + "'",
		"drive_quota q JOIN app_user u ON u.id = q.owner_id WHERE u.name = 'dee' AND q.used = 1 AND q.reserved = 1",
	} {
		if n, err := countRows(ctx, db, rows); err != nil || n != 1 {
			t.Fatalf("%d rows after the revert of %s, %v", n, rows, err)
		}
	}
	for _, q := range []string{
		"DELETE FROM drive_content WHERE object IN ('by-device', 'sent-by-device', 'whole-by-device', 'by-session')",
		"DELETE FROM drive_node WHERE name = 'dees.txt'",
	} {
		if err := exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec("DELETE FROM app_user WHERE name = 'dee'"); err != nil {
		t.Fatal(err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 14); err != nil {
		t.Fatalf("reverting 000014 = %q, %v", name, err)
	}
	if err := exec("SELECT user_id FROM mail_box"); err == nil {
		t.Fatal("the mail_box table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 13); err != nil {
		t.Fatalf("reverting 000013 = %q, %v", name, err)
	}
	if err := exec("SELECT id FROM drive_node"); err == nil {
		t.Fatal("the drive_node table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 12); err != nil {
		t.Fatalf("reverting 000012 = %q, %v", name, err)
	}
	if err := exec("SELECT node_id FROM site_held"); err == nil {
		t.Fatal("the site_held table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 11); err != nil {
		t.Fatalf("reverting 000011 = %q, %v", name, err)
	}
	if err := exec("SELECT host FROM web_session"); err == nil {
		t.Fatal("the web_session table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 10); err != nil {
		t.Fatalf("reverting 000010 = %q, %v", name, err)
	}
	if err := exec("SELECT host FROM site"); err == nil {
		t.Fatal("the site table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 9); err != nil {
		t.Fatalf("reverting 000009 = %q, %v", name, err)
	}
	if err := exec("SELECT name FROM tunnel_agent"); err == nil {
		t.Fatal("the tunnel_agent table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 8); err != nil {
		t.Fatalf("reverting 000008 = %q, %v", name, err)
	}
	if err := exec("SELECT name FROM forward"); err == nil {
		t.Fatal("the forward table outlived its revert")
	}
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('f5', 'forward:game', '{}', 'open', 0)"); err == nil {
		t.Fatal("after the revert a forward may still own a rule")
	}
	// The mail and stack rules outlived both the change of the table and its undoing.
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a1', 'mail', '{}', 'open', 0)"); err == nil {
		t.Fatal("mail's rule was lost when the table was made again")
	}
	if err := exec("INSERT INTO firewall_rule(id, owner, rule, state, created_at) VALUES ('a2', 'stack:chat', '{}', 'open', 0)"); err == nil {
		t.Fatal("a stack's rule was lost when the table was made again")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 7); err != nil {
		t.Fatalf("reverting 000007 = %q, %v", name, err)
	}
	if err := exec("SELECT owner FROM firewall_rule"); err == nil {
		t.Fatal("the firewall_rule table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 6); err != nil {
		t.Fatalf("reverting 000006 = %q, %v", name, err)
	}
	if err := exec("SELECT role FROM app_user"); err == nil {
		t.Fatal("the role column outlived its revert")
	}
	if err := exec("DELETE FROM app_user"); err != nil {
		t.Fatal(err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 5); err != nil {
		t.Fatalf("reverting 000005 = %q, %v", name, err)
	}
	if err := exec("SELECT host FROM mail"); err == nil {
		t.Fatal("the mail table outlived its revert")
	}
	// Undone in order: 000004, then 000003, then 000002; a row an older
	// AutoPanel wrote is whole after each.
	if name, err := deployments.Runner().Revert(ctx, db, 4); err != nil {
		t.Fatalf("reverting 000004 = %q, %v", name, err)
	}
	if err := exec("SELECT name FROM domain"); err == nil {
		t.Fatal("the domain table outlived its revert")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 3); err != nil {
		t.Fatalf("reverting 000003 = %q, %v", name, err)
	}
	if err := exec("SELECT applied FROM service"); err == nil {
		t.Fatal("the stacks' columns outlived their revert")
	}
	if err := exec("SELECT name, template, options, state FROM service WHERE name = 'turn'"); err != nil {
		t.Fatalf("after the revert, a templated row: %v", err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 2); err != nil {
		t.Fatalf("reverting 000002 = %q, %v", name, err)
	}
	if err := exec("SELECT name FROM service"); err == nil {
		t.Fatal("the service table outlived its revert")
	}
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Applied again over a store with a route: its host is now a domain.
	rows, err = db.QueryContext(ctx, "SELECT name FROM domain")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = rows.Close()
	if len(names) != 1 || names[0] != "example.com" {
		t.Fatalf("the domains after 000004 = %v; want the route's host", names)
	}
	if err := exec("INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('turn', 'turn', '{}', 'deploying', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	for what, q := range refused {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
}

// undoBackups reverts 000022, which is on top.
func undoBackups(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	if name, err := deployments.Runner().Revert(ctx, db, 22); err != nil {
		t.Fatalf("reverting 000022 = %q, %v", name, err)
	}
}

// checkBackups checks 000022, there and back: a part is there once in a run,
// belongs to one, and goes with it.
func checkBackups(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error { _, err := db.ExecContext(ctx, q); return err }
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	part := func(run string) string {
		return "INSERT INTO backup_part(run, stack, ran, was, left_why, started, outcome, why, snapshot, at, bytes, files, down, without) VALUES ('" + run + "', 'shop', 'db web', 'db', '', 0, '', '', '', 0, 0, 0, 0, '')"
	}
	must("INSERT INTO backup_run(id, stack, began, ended, outcome, why) VALUES ('r1', '', 1, 0, '', '')")
	must(part("r1"))
	for what, q := range map[string]string{"a stack twice in a run": part("r1"), "a part of no run": part("r2")} {
		if exec(q) == nil {
			t.Errorf("the store takes %s", what)
		}
	}
	must("DELETE FROM backup_run WHERE id = 'r1'")
	if n, err := countRows(ctx, db, "backup_part"); err != nil || n != 0 {
		t.Errorf("%d parts outlived their run, %v", n, err)
	}
	undoBackups(t, ctx, db)
	for _, table := range []string{"backup_run", "backup_part", "backup_restore"} {
		if exec("SELECT * FROM "+table) == nil {
			t.Fatalf("%s outlived the revert", table)
		}
	}
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
}

// checkFreshCodes checks 000021, there and back: a session older than it has
// given no code, and the revert leaves the session.
func checkFreshCodes(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	must := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	undoBackups(t, ctx, db)
	if name, err := deployments.Runner().Revert(ctx, db, 21); err != nil {
		t.Fatalf("reverting 000021 = %q, %v", name, err)
	}
	for _, q := range []string{"SELECT fresh_at FROM web_session", "SELECT fresh_gen FROM web_session"} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Fatalf("%s outlived the revert", q)
		}
	}
	must("INSERT INTO app_user(name, created_at) VALUES ('fresh', 0)")
	key := "'" + strings.Repeat("f", 32) + "'"
	must("INSERT INTO web_session(id_hash, csrf_key, user_id, host, created_at, seen_at, totp_gen) SELECT " + key + ", " + key + ", id, 'admin', 10, 10, 1 FROM app_user WHERE name = 'fresh'")
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	if n, err := countRows(ctx, db, "web_session WHERE fresh_at = 0 AND fresh_gen = 0 AND totp_gen = 1"); err != nil || n != 1 {
		t.Fatalf("%d sessions with no code given, %v", n, err)
	}
	must("DELETE FROM app_user WHERE name = 'fresh'")
}

// checkFactors checks 000020, there and back: a factor that an earlier core
// enrolled gets generation 1 and no place, a user without one 0, a session 0;
// and the revert leaves the users, their factors and their sessions.
func checkFactors(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	must := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	one := func(rows string) {
		t.Helper()
		if n, err := countRows(ctx, db, rows); err != nil || n != 1 {
			t.Fatalf("%d rows of %s, want 1: %v", n, rows, err)
		}
	}
	revert := func() {
		t.Helper()
		undoBackups(t, ctx, db)
		if name, err := deployments.Runner().Revert(ctx, db, 21); err != nil { // on top of it
			t.Fatalf("reverting 000021 = %q, %v", name, err)
		}
		if name, err := deployments.Runner().Revert(ctx, db, 20); err != nil {
			t.Fatalf("reverting 000020 = %q, %v", name, err)
		}
		for _, q := range []string{"SELECT totp_by FROM app_user", "SELECT totp_gen FROM app_user", "SELECT totp_gen FROM web_session"} {
			if _, err := db.ExecContext(ctx, q); err == nil {
				t.Fatalf("%s outlived the revert", q)
			}
		}
	}
	revert()
	must("INSERT INTO app_user(name, created_at, totp) VALUES ('with', 0, 1)")
	must("INSERT INTO app_user(name, created_at) VALUES ('without', 0)")
	key := "'" + strings.Repeat("k", 32) + "'"
	must("INSERT INTO web_session(id_hash, csrf_key, user_id, host, created_at, seen_at) SELECT " + key + ", " + key + ", id, 'admin', 10, 10 FROM app_user WHERE name = 'with'")
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	one("app_user WHERE name = 'with' AND totp = 1 AND totp_gen = 1 AND totp_by = ''")
	one("app_user WHERE name = 'without' AND totp_gen = 0 AND totp_by = ''")
	one("web_session WHERE totp_gen = 0")
	if _, err := db.ExecContext(ctx, "UPDATE app_user SET totp_by = 'somewhere' WHERE name = 'with'"); err == nil {
		t.Fatal("a factor enrolled nowhere was taken")
	}
	must("UPDATE app_user SET totp_by = 'terminal', totp_gen = 4 WHERE name = 'with'")
	revert()
	one("app_user WHERE name = 'with' AND totp = 1")
	one("web_session WHERE host = 'admin'")
	must("DELETE FROM app_user WHERE name IN ('with', 'without')")
}

// checkMemory checks 000019, and reverts it: an hour has one row a component, an
// entry of the journal is there once, and the revert takes the two places that
// the history keeps among the settings, and no other setting.
func checkMemory(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error { _, err := db.ExecContext(ctx, q); return err }
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows := []string{
		"INSERT INTO memory_hour(component, hour, peak, sampled, working, swap, killed, held) VALUES ('core', 3600, 1, 0, 1, 0, 0, 0)",
		"INSERT INTO memory_late(component, since, until, killed, held) VALUES ('core', 1, 2, 1, 0)",
		"INSERT INTO memory_base(component, boot, cgroup, invocation, began, at, peak, killed, held, ceiling, high) VALUES ('core', 'b', '18446744073709551615', 'i', 1, 2, 3, 0, 0, 0, 0)",
		"INSERT INTO memory_kill(entry, component, invocation, at) VALUES ('e', 'core', 'i', 1)",
		"INSERT INTO memory_end(invocation, component, began, ended, result) VALUES ('i', 'core', 1, 2, 'oom-kill')",
		"INSERT INTO memory_gap(since, until) VALUES (1, 2)",
	}
	for _, q := range rows {
		must(q)
		if err := exec(q); err == nil {
			t.Fatalf("taken twice: %s", q)
		}
	}
	for _, key := range []string{"memory.round", "memory.cursor", "memory.read", "memory.other"} {
		must("INSERT INTO setting(key, value, updated_at) VALUES ('" + key + "', '1', 1)")
	}
	if name, err := deployments.Runner().Revert(ctx, db, 19); err != nil {
		t.Fatalf("reverting 000019 = %q, %v", name, err)
	}
	for _, table := range []string{"hour", "late", "base", "kill", "end", "gap"} {
		if err := exec("SELECT * FROM memory_" + table); err == nil {
			t.Fatalf("memory_%s outlived its revert", table)
		}
	}
	if n, err := countRows(ctx, db, "setting WHERE key LIKE 'memory.%'"); err != nil || n != 1 {
		t.Fatalf("%d of its settings are left, want the one that is not its: %v", n, err)
	}
	must("DELETE FROM setting WHERE key = 'memory.other'")
}

// checkThemes checks 000018, and reverts it: a theme that a site names is not
// removed, a site's row goes with the site, and the revert leaves the site with
// a theme that an earlier core knows, and the rest of its configuration.
func checkThemes(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error { _, err := db.ExecContext(ctx, q); return err }
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(rows string, want int64) {
		t.Helper()
		if n, err := countRows(ctx, db, rows); err != nil || n != want {
			t.Fatalf("%d rows of %s, want %d: %v", n, rows, want, err)
		}
	}
	config := func(theme string) string {
		return `{"title":"It is a \"title\"","theme":"` + theme + `","look":{"accent":"#aa3300"}}`
	}
	must("INSERT INTO site_theme(name, sha256, at) VALUES ('mine', 'a', 1)")
	must("INSERT INTO site_theme_file(theme, path, data) VALUES ('mine', 'layouts/Home.astro', '')")
	for _, host := range []string{"one", "two", "gone"} {
		must("INSERT INTO site(host, content_host, config, created_at) VALUES ('" + host + ".example.com', '', '" + config(map[string]string{"one": "mine", "two": "docs", "gone": "mine"}[host]) + "', 0)")
	}
	use := "INSERT INTO site_theme_use(site_id, theme) SELECT id, 'mine' FROM site WHERE host = '%s.example.com'"
	must(fmt.Sprintf(use, "one"))
	must(fmt.Sprintf(use, "gone"))
	for what, q := range map[string]string{
		"a site with two themes":            fmt.Sprintf(use, "one"),
		"a theme that is not there":         "INSERT INTO site_theme_use(site_id, theme) SELECT id, 'other' FROM site WHERE host = 'two.example.com'",
		"a file of a theme not there":       "INSERT INTO site_theme_file(theme, path, data) VALUES ('other', 'layouts/Home.astro', '')",
		"a removal of a theme that is used": "DELETE FROM site_theme WHERE name = 'mine'",
	} {
		if err := exec(q); err == nil {
			t.Fatalf("%s was taken", what)
		}
	}
	must("DELETE FROM site WHERE host = 'gone.example.com'")
	count("site_theme_use", 1)
	must("UPDATE site SET build = 3, live_build = 3, build_state = 'live' WHERE host IN ('one.example.com', 'two.example.com')")
	if name, err := deployments.Runner().Revert(ctx, db, 18); err != nil {
		t.Fatalf("reverting 000018 = %q, %v", name, err)
	}
	if err := exec("SELECT name FROM site_theme"); err == nil {
		t.Fatal("site_theme outlived its revert")
	}
	// The pages that are live are the theme's: the earlier core owes that site a build, and no other.
	count("site WHERE host = 'one.example.com' AND build = 4 AND live_build = 3 AND build_state = 'waiting'", 1)
	count("site WHERE host = 'two.example.com' AND build = 3 AND live_build = 3 AND build_state = 'live'", 1)
	for host, want := range map[string]string{"one": "journal", "two": "docs"} {
		rows, err := db.QueryContext(ctx, "SELECT config FROM site WHERE host = '"+host+".example.com'")
		if err != nil {
			t.Fatal(err)
		}
		var raw string
		rows.Next()
		if err := errors.Join(rows.Scan(&raw), rows.Close()); err != nil {
			t.Fatal(err)
		}
		var got, whole map[string]any
		if err := errors.Join(json.Unmarshal([]byte(raw), &got), json.Unmarshal([]byte(config(want)), &whole)); err != nil || !reflect.DeepEqual(got, whole) {
			t.Fatalf("%s after the revert: %s, %v", host, raw, err)
		}
	}
	must("DELETE FROM site WHERE host IN ('one.example.com', 'two.example.com')")
}

// checkDeployTokens checks 000017, and reverts it: a token of the role deployer
// has a stack and no other has one, it goes with its stack, the ids a table
// gave are not given again, and the revert leaves the other tokens.
func checkDeployTokens(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error { _, err := db.ExecContext(ctx, q); return err }
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	count := func(rows string, want int64) {
		t.Helper()
		if n, err := countRows(ctx, db, rows); err != nil || n != want {
			t.Fatalf("%d rows of %s, want %d: %v", n, rows, want, err)
		}
	}
	token := func(name, role, stack string) string {
		hash := "'" + strings.Repeat("0", 8) + name + "'"
		return "INSERT INTO api_token(user_id, name, hash, role, created_at, expires_at, stack_id) SELECT id, '" + name + "', " + hash + ", '" + role + "', 0, 1, " + stack + " FROM app_user WHERE name = 'root'"
	}
	must("INSERT INTO service(name, id, template, options, state, created_at, updated_at) VALUES ('one', 'id-1', '', '{}', 'deployed', 0, 0)")
	must(token("ci", "deployer", "'id-1'"))
	must(token("ci2", "deployer", "'id-1'"))
	must(token("ops", "operator", "NULL"))
	for what, q := range map[string]string{
		"a deployer with no stack":        token("a", "deployer", "NULL"),
		"an operator with a stack":        token("b", "operator", "'id-1'"),
		"a deployer of a stack not there": token("c", "deployer", "'id-2'"),
		"a role that is none":             token("d", "god", "NULL"),
	} {
		if err := exec(q); err == nil {
			t.Fatalf("%s was taken", what)
		}
	}
	must("DELETE FROM service WHERE name = 'one'")
	count("api_token WHERE role = 'deployer'", 0)
	count("api_token WHERE name = 'ops'", 1)
	must("INSERT INTO service(name, id, template, options, state, created_at, updated_at) VALUES ('one', 'id-3', '', '{}', 'deployed', 0, 0)")
	must(token("ci3", "deployer", "'id-3'"))
	must("DELETE FROM api_token WHERE name = 'ops'")
	if name, err := deployments.Runner().Revert(ctx, db, 17); err != nil {
		t.Fatalf("reverting 000017 = %q, %v", name, err)
	}
	count("api_token WHERE role = 'deployer'", 0)
	if err := exec("SELECT stack_id FROM api_token"); err == nil {
		t.Fatal("api_token.stack_id outlived its revert")
	}
	// The ids that were given are not given again, there and back.
	must("INSERT INTO api_token(user_id, name, hash, role, created_at, expires_at) SELECT id, 'after', '\\x0a', 'viewer', 0, 1 FROM app_user WHERE name = 'root'")
	count("api_token WHERE name = 'after' AND id > 3", 1)
	must("DELETE FROM api_token WHERE name = 'after'")
	must("DELETE FROM service WHERE name = 'one'")
}

// checkStackIDs checks 000016, and reverts it: a stack an earlier core
// registered is given an id of its own, no two stacks have one, and the revert
// leaves the stacks.
func checkStackIDs(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	must := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	revert := func() {
		t.Helper()
		if name, err := deployments.Runner().Revert(ctx, db, 16); err != nil {
			t.Fatalf("reverting 000016 = %q, %v", name, err)
		}
		if _, err := db.ExecContext(ctx, "SELECT id FROM service"); err == nil {
			t.Fatal("service.id outlived its revert")
		}
	}
	revert()
	for _, name := range []string{"one", "two"} {
		must("INSERT INTO service(name, template, options, state, created_at, updated_at) VALUES ('" + name + "', '', '{}', 'deployed', 0, 0)")
	}
	if _, err := deployments.Runner().Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, rows := range []string{
		"service a JOIN service b ON a.id <> b.id WHERE a.name = 'one' AND b.name = 'two' AND length(a.id) = 32 AND length(b.id) = 32 AND a.deploying = ''",
	} {
		if n, err := countRows(ctx, db, rows); err != nil || n != 1 {
			t.Fatalf("%d rows after 000016 of %s, %v", n, rows, err)
		}
	}
	if _, err := db.ExecContext(ctx, "UPDATE service SET id = (SELECT id FROM service WHERE name = 'one') WHERE name = 'two'"); err == nil {
		t.Fatal("two stacks have one id")
	}
	// Another table's row refers to a stack by it, and goes with the stack.
	must("CREATE TABLE refers(stack_id TEXT REFERENCES service(id) ON DELETE CASCADE)")
	must("INSERT INTO refers(stack_id) SELECT id FROM service WHERE name = 'one'")
	must("DELETE FROM service WHERE name = 'one'")
	if n, err := countRows(ctx, db, "refers"); err != nil || n != 0 {
		t.Fatalf("%d rows that refer to a stack outlived it: %v", n, err)
	}
	must("DROP TABLE refers")
	undoBackups(t, ctx, db)
	if name, err := deployments.Runner().Revert(ctx, db, 21); err != nil { // applied again above
		t.Fatalf("reverting 000021 = %q, %v", name, err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 20); err != nil { // applied again above
		t.Fatalf("reverting 000020 = %q, %v", name, err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 19); err != nil { // applied again above
		t.Fatalf("reverting 000019 = %q, %v", name, err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 18); err != nil { // applied again above
		t.Fatalf("reverting 000018 = %q, %v", name, err)
	}
	if name, err := deployments.Runner().Revert(ctx, db, 17); err != nil { // applied again above
		t.Fatalf("reverting 000017 = %q, %v", name, err)
	}
	revert()
	must("DELETE FROM service WHERE name IN ('one', 'two')")
}

// checkMailBox checks what 000014 makes the store itself keep of a join: an
// id of its own that no other join has, one mailbox a user and one user a
// mailbox, no join for a user that is not there, and a user who has one is not
// removed until it is ended.
func checkMailBox(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error {
		_, err := db.ExecContext(ctx, q)
		return err
	}
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := func(name string) string { return "(SELECT id FROM app_user WHERE name = '" + name + "')" }
	join := func(who, account string) string {
		return "INSERT INTO mail_box(id, user_id, account, address, state, joined_at, joined_by) VALUES ('id-" + account + "', " + who + ", '" + account + "', '" + account + "@example.com', 'joining', 0, 'admin')"
	}
	must("INSERT INTO app_user(name, created_at) VALUES ('mia', 0)")
	must("INSERT INTO app_user(name, created_at) VALUES ('noa', 0)")
	must(join(user("mia"), "b"))
	for what, q := range map[string]string{
		"a join with another's id":      "INSERT INTO mail_box(id, user_id, account, address, state, joined_at, joined_by) VALUES ('id-b', " + user("noa") + ", 'e', 'e@example.com', 'joining', 0, 'root')",
		"a join with no id":             "INSERT INTO mail_box(user_id, account, address, state, joined_at, joined_by) VALUES (" + user("noa") + ", 'f', 'f@example.com', 'joining', 0, 'root')",
		"a second mailbox for one user": join(user("mia"), "c"),
		"a second user for one mailbox": join(user("noa"), "b"),
		"a join for no user":            join("999999", "d"),
		"the removal of a joined user":  "DELETE FROM app_user WHERE name = 'mia'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	// A row begins at its first generation, with no app password.
	rows, err := db.QueryContext(ctx, "SELECT gen, way_id, way_made FROM mail_box")
	if err != nil {
		t.Fatal(err)
	}
	var gen, made int64
	var way string
	n := 0
	for rows.Next() {
		n++
		if err := rows.Scan(&gen, &way, &made); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || n != 1 || gen != 1 || way != "" || made != 0 {
		t.Fatalf("%d rows; the one: generation %d, app password %q made at %d; %v", n, gen, way, made, err)
	}
	// The join ended, its user is removed as any.
	must("DELETE FROM mail_box WHERE account = 'b'")
	must("DELETE FROM app_user WHERE name IN ('mia', 'noa')")
}

// checkDevices checks what 000015 makes the store itself keep of a device, and
// that a content is begun by a session or by a device. It leaves a content of
// dee's device behind, for the revert.
func checkDevices(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error { _, err := db.ExecContext(ctx, q); return err }
	bytes := func(c string, n int) string { return "'" + strings.Repeat(c, n) + "'" }
	dee := "(SELECT id FROM app_user WHERE name = 'dee')"
	device := func(who, name, hash, folder string) string {
		return "INSERT INTO drive_device(member_id, name, secret_hash, folder_id, made_at) VALUES (" + who + ", '" + name + "', " + hash + ", " + folder + ", 1)"
	}
	content := func(object, ticket, session, id string) string {
		return "INSERT INTO drive_content(owner_id, by_id, object, format, size, chunk, state, ticket, session, device_id, begun_at) VALUES (" + dee + ", " + dee + ", '" + object + "', 1, 1, 4, 'pending', " + ticket + ", " + session + ", " + id + ", 0)"
	}
	for _, q := range []string{
		"INSERT INTO app_user(name, created_at) VALUES ('dee', 0)",
		"INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + dee + ", 'folder', 'Dees', 'DEES', 0, 0)",
		device(dee, "whole", bytes("h", 32), "NULL"),
		device(dee, "bound", bytes("i", 32), "(SELECT id FROM drive_node WHERE name = 'Dees')"),
		content("by-device", bytes("m", 32), "''", "(SELECT id FROM drive_device WHERE name = 'whole')"),
		content("sent-by-device", bytes("o", 32), "''", "(SELECT id FROM drive_device WHERE name = 'whole')"),
		"UPDATE drive_content SET state = 'sending', attempt = " + bytes("x", 16) + ", lease_until = 5 WHERE object = 'sent-by-device'",
		content("by-session", bytes("p", 32), bytes("s", 32), "0"),
		"INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + dee + ", 'file', 'dees.txt', 'DEES.TXT', 0, 0)",
		content("whole-by-device", bytes("q", 32), "''", "(SELECT id FROM drive_device WHERE name = 'whole')"),
		"UPDATE drive_content SET state = 'whole', attempt = " + bytes("x", 16) + ", wrapped_key = " + bytes("k", 60) + ", committed_as = 'dees.txt', node_id = (SELECT id FROM drive_node WHERE name = 'dees.txt') WHERE object = 'whole-by-device'",
		"INSERT INTO drive_quota(owner_id, allowed, used, reserved, nodes) VALUES (" + dee + ", 100, 1, 3, 2)",
	} {
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for what, q := range map[string]string{
		"a device of no member":             device("999999", "x", bytes("j", 32), "NULL"),
		"a device of no name":               device(dee, "", bytes("j", 32), "NULL"),
		"a device of a short secret":        device(dee, "x", bytes("j", 31), "NULL"),
		"two devices of one secret":         device(dee, "x", bytes("h", 32), "NULL"),
		"a device of no folder there":       device(dee, "x", bytes("j", 32), "999999"),
		"a content nobody began":            content("x", bytes("n", 32), "''", "0"),
		"a content two began":               content("x", bytes("n", 32), bytes("s", 32), "1"),
		"a content of a short session":      content("x", bytes("n", 32), bytes("s", 31), "0"),
		"a content of a ticket's half":      content("x", bytes("n", 16), bytes("s", 32), "0"),
		"two contents of one ticket":        content("x", bytes("m", 32), bytes("s", 32), "0"),
		"two contents of one object's name": content("by-device", bytes("n", 32), bytes("s", 32), "0"),
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	if err := exec("DELETE FROM drive_node WHERE name = 'Dees'"); err != nil {
		t.Fatal(err)
	}
	if n, err := countRows(ctx, db, "drive_device"); err != nil || n != 1 {
		t.Errorf("%d devices once a folder went, %v", n, err)
	}
	if err := exec("DELETE FROM drive_device"); err != nil {
		t.Fatal(err)
	}
	if n, err := countRows(ctx, db, "drive_content WHERE object = 'by-device'"); err != nil || n != 1 {
		t.Errorf("%d contents once their device went, %v", n, err)
	}
}

// checkDrive checks what 000013 makes the store itself keep of the drive:
// a quota's figures, a name once in a folder among nodes not in the trash,
// a node under a folder of its own drive, what each state of a content
// holds, one content a file, and what goes with a member and what stays.
func checkDrive(t *testing.T, ctx context.Context, db dao.DataConn) {
	t.Helper()
	exec := func(q string) error {
		_, err := db.ExecContext(ctx, q)
		return err
	}
	must := func(q string) {
		t.Helper()
		if err := exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	bytes := func(c string, n int) string { return "'" + strings.Repeat(c, n) + "'" }
	user := func(name string) string { return "(SELECT id FROM app_user WHERE name = '" + name + "')" }
	node := func(name string) string { return "(SELECT id FROM drive_node WHERE name = '" + name + "')" }
	// a content of ann's: its file, object, state, ticket, attempt and key
	content := func(file, object, state, ticket, attempt, key string) string {
		as := "''"
		if state == "whole" {
			as = "'a.txt'"
		}
		return "INSERT INTO drive_content(owner_id, by_id, node_id, object, wrapped_key, committed_as, format, size, chunk, state, ticket, session, attempt, begun_at) VALUES (" +
			user("ann") + ", " + user("ann") + ", " + file + ", '" + object + "', " + key + ", " + as + ", 1, 10, 4, '" + state + "', " + ticket + ", " + bytes("s", 32) + ", " + attempt + ", 0)"
	}
	for _, q := range []string{
		"INSERT INTO app_user(name, created_at) VALUES ('ann', 0)",
		"INSERT INTO app_user(name, created_at) VALUES ('bob', 0)",
		"INSERT INTO drive_quota(owner_id, allowed) SELECT id, 100 FROM app_user WHERE name IN ('ann', 'bob')",
		"INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", 'folder', 'Docs', 'DOCS', 0, 0)",
		"INSERT INTO drive_node(owner_id, parent_id, kind, name, name_fold, added_by, created_at, changed_at) VALUES (" + user("ann") + ", " + node("Docs") + ", 'file', 'a.txt', 'A.TXT', " + user("bob") + ", 0, 0)",
		"INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("bob") + ", 'folder', 'Theirs', 'THEIRS', 0, 0)",
		"INSERT INTO drive_share(node_id, member_id, can_write) VALUES (" + node("Docs") + ", " + user("bob") + ", 1)",
		content(node("a.txt"), "whole", "whole", bytes("a", 32), bytes("x", 16), bytes("k", 60)),
		content("NULL", "pending", "pending", bytes("b", 32), "''", "''"),
		content("NULL", "sending", "sending", bytes("c", 32), bytes("x", 16), "''"),
		"UPDATE drive_quota SET used = 10, reserved = 90, nodes = 2 WHERE owner_id = " + user("ann"),
	} {
		must(q)
	}
	dead := "state = 'dead', owner_id = NULL, node_id = NULL, wrapped_key = '', committed_as = '', died_at = 5"
	for what, q := range map[string]string{
		"a drive above what it is allowed":              "UPDATE drive_quota SET used = 11 WHERE owner_id = " + user("ann"),
		"a reservation above what it is allowed":        "UPDATE drive_quota SET reserved = 91 WHERE owner_id = " + user("ann"),
		"a figure below nothing":                        "UPDATE drive_quota SET nodes = -1 WHERE owner_id = " + user("ann"),
		"a second quota of one member":                  "INSERT INTO drive_quota(owner_id, allowed) VALUES (" + user("ann") + ", 1)",
		"a quota of no member":                          "INSERT INTO drive_quota(owner_id, allowed) VALUES (999999, 1)",
		"a name twice in a folder, but for case":        "INSERT INTO drive_node(owner_id, parent_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", " + node("Docs") + ", 'folder', 'A.TXT', 'A.TXT', 0, 0)",
		"a name twice at the root":                      "INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", 'file', 'docs', 'DOCS', 0, 0)",
		"a node that is neither a folder nor a file":    "INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", 'link', 'l', 'L', 0, 0)",
		"a node with no name":                           "INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", 'file', '', '', 0, 0)",
		"a node of no member":                           "INSERT INTO drive_node(owner_id, kind, name, name_fold, created_at, changed_at) VALUES (999999, 'file', 'n', 'N', 0, 0)",
		"a node under another member's folder":          "INSERT INTO drive_node(owner_id, parent_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("bob") + ", " + node("Docs") + ", 'file', 'b', 'B', 0, 0)",
		"a node moved under another member's folder":    "UPDATE drive_node SET parent_id = " + node("Theirs") + " WHERE name = 'a.txt'",
		"a node given to another member":                "UPDATE drive_node SET owner_id = " + user("bob") + " WHERE name = 'a.txt'",
		"a node under itself":                           "UPDATE drive_node SET parent_id = id WHERE name = 'Docs'",
		"a node under no node":                          "UPDATE drive_node SET parent_id = 999999 WHERE name = 'a.txt'",
		"a file removed while it has a content":         "DELETE FROM drive_node WHERE name = 'a.txt'",
		"a folder removed over a file with a content":   "DELETE FROM drive_node WHERE name = 'Docs'",
		"a share twice":                                 "INSERT INTO drive_share(node_id, member_id) VALUES (" + node("Docs") + ", " + user("bob") + ")",
		"a share with no member":                        "INSERT INTO drive_share(node_id, member_id) VALUES (" + node("Docs") + ", 999999)",
		"a share of no node":                            "INSERT INTO drive_share(node_id, member_id) VALUES (999999, " + user("bob") + ")",
		"a share that is neither to read nor to change": "UPDATE drive_share SET can_write = 2",
		"a second content of one file":                  content(node("a.txt"), "second", "whole", bytes("d", 32), bytes("x", 16), bytes("k", 60)),
		"an object's name twice":                        content("NULL", "pending", "pending", bytes("e", 32), "''", "''"),
		"a ticket twice":                                content("NULL", "other", "pending", bytes("b", 32), "''", "''"),
		"a ticket that is no digest":                    content("NULL", "other", "pending", "'short'", "''", "''"),
		"an attempt of another length":                  content("NULL", "other", "sending", bytes("f", 32), "'short'", "''"),
		"a pending content with an attempt":             content("NULL", "other", "pending", bytes("f", 32), bytes("x", 16), "''"),
		"a content being sent with no attempt":          content("NULL", "other", "sending", bytes("f", 32), "''", "''"),
		"a pending content with a file":                 content(node("a.txt"), "other", "pending", bytes("f", 32), "''", "''"),
		"a pending content with a key":                  content("NULL", "other", "pending", bytes("f", 32), "''", bytes("k", 60)),
		"a whole content with no file":                  content("NULL", "other", "whole", bytes("f", 32), bytes("x", 16), bytes("k", 60)),
		"a whole content with no key":                   "UPDATE drive_content SET wrapped_key = '' WHERE object = 'whole'",
		"a whole content with no owner":                 "UPDATE drive_content SET owner_id = NULL WHERE object = 'whole'",
		"a content of a file that is not there":         "UPDATE drive_content SET node_id = 999999 WHERE object = 'whole'",
		"a state that is none":                          "UPDATE drive_content SET state = 'done' WHERE object = 'whole'",
		"a size below nothing":                          "UPDATE drive_content SET size = -1 WHERE object = 'whole'",
		"a kept content with no time":                   "UPDATE drive_content SET state = 'kept' WHERE object = 'whole'",
		"a whole content with a time it was kept":       "UPDATE drive_content SET kept_at = 5 WHERE object = 'whole'",
		"a dead content with an owner":                  "UPDATE drive_content SET state = 'dead', committed_as = '', node_id = NULL, wrapped_key = '', died_at = 5 WHERE object = 'whole'",
		"a dead content with a file":                    "UPDATE drive_content SET state = 'dead', committed_as = '', owner_id = NULL, wrapped_key = '', died_at = 5 WHERE object = 'whole'",
		"a dead content with a key":                     "UPDATE drive_content SET state = 'dead', committed_as = '', owner_id = NULL, node_id = NULL, died_at = 5 WHERE object = 'whole'",
		"a dead content that never died":                "UPDATE drive_content SET state = 'dead', committed_as = '', owner_id = NULL, node_id = NULL, wrapped_key = '' WHERE object = 'whole'",
		"a dead content with the name it had":           "UPDATE drive_content SET state = 'dead', owner_id = NULL, node_id = NULL, wrapped_key = '', died_at = 5 WHERE object = 'whole'",
		"a whole content that was committed as nothing": "UPDATE drive_content SET committed_as = '' WHERE object = 'whole'",
		"a content being sent that was committed":       "UPDATE drive_content SET committed_as = 'a.txt' WHERE object = 'sending'",
		"a content that died and is not dead":           "UPDATE drive_content SET died_at = 5 WHERE object = 'whole'",
		"a member with a drive removed":                 "DELETE FROM app_user WHERE name = 'ann'",
	} {
		if err := exec(q); err == nil {
			t.Errorf("the store accepted %s", what)
		}
	}
	// A node in the trash gives its name back to the folder, and cannot come
	// out of the trash onto a name that was taken meanwhile.
	must("UPDATE drive_node SET trashed_at = 5 WHERE name = 'a.txt'")
	must("INSERT INTO drive_node(owner_id, parent_id, kind, name, name_fold, created_at, changed_at) VALUES (" + user("ann") + ", " + node("Docs") + ", 'folder', 'A.txt', 'A.TXT', 0, 0)")
	if err := exec("UPDATE drive_node SET trashed_at = 0 WHERE name = 'a.txt'"); err == nil {
		t.Error("the store accepted two nodes of one name out of the trash")
	}
	// A replaced file: the content it had is kept, and the file has one content.
	must("UPDATE drive_content SET state = 'kept', kept_at = 5 WHERE object = 'whole'")
	must(content(node("a.txt"), "newer", "whole", bytes("g", 32), bytes("x", 16), bytes("k", 60)))
	// A drive removed whole: its contents dead first, then its nodes, each
	// with what is under it and its shares. The rows of the dead stay.
	must("UPDATE drive_content SET " + dead + " WHERE owner_id = " + user("ann"))
	must("DELETE FROM drive_node WHERE owner_id = " + user("ann") + " AND parent_id IS NULL")
	for table, want := range map[string]int64{"drive_node": 1, "drive_share": 0, "drive_content": 4, "drive_quota": 2} {
		if n, err := countRows(ctx, db, table); err != nil || n != want {
			t.Fatalf("%d rows of %s after ann's nodes went, want %d: %v", n, table, want, err)
		}
	}
	// The member can now be removed: the dead rows name no one, and the quota
	// goes with the member.
	must("DELETE FROM app_user WHERE name = 'ann'")
	for table, want := range map[string]int64{"drive_content": 4, "drive_quota": 1} {
		if n, err := countRows(ctx, db, table); err != nil || n != want {
			t.Fatalf("%d rows of %s after ann went, want %d: %v", n, table, want, err)
		}
	}
	must("DELETE FROM drive_content")
	must("DELETE FROM drive_node")
	must("DELETE FROM app_user WHERE name = 'bob'")
	if n, err := countRows(ctx, db, "drive_quota"); err != nil || n != 0 {
		t.Fatalf("%d quotas outlived their members: %v", n, err)
	}
}

func TestTheScriptsApplyOnSQLite(t *testing.T) {
	applyAndCheck(t, openSQLite(t))
}

// TestTheScriptsApplyOnPostgres runs against a disposable PostgreSQL named by
// AUTOPANEL_TEST_POSTGRES_DSN (CI's service container); without it, it skips.
// The DSN must name an empty schema the test may fill.
func TestTheScriptsApplyOnPostgres(t *testing.T) {
	dsn := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("AUTOPANEL_TEST_POSTGRES_DSN is not set")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	clear := func() {
		for _, table := range []string{"route", "audit", "cert_blob", "store_lease", "secret", "keyslot", "recovery_code", "api_token", "mail_box", "app_user", "service", "domain", "stack_source"} {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM "+table) // before Apply, the tables may not exist yet
		}
	}
	clear() // the schema is shared with other packages' tests: start and end empty
	t.Cleanup(func() { clear(); _ = db.Close() })
	applyAndCheck(t, db)
}

// countRows is how many rows a table holds.
func countRows(ctx context.Context, db dao.DataConn, table string) (int64, error) {
	rows, err := db.QueryContext(ctx, "SELECT COUNT(*) FROM "+table)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		err = rows.Scan(&n)
	}
	return n, err
}

// TestTheNewestScriptIsTheLedgersLast, as a store that is brought up to date has
// it.
func TestTheNewestScriptIsTheLedgersLast(t *testing.T) {
	got, err := deployments.Newest()
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(deployments.FS(), "postgres/*_update_*.sql")
	if err != nil || len(names) == 0 || path.Base(slices.Max(names)) != got {
		t.Errorf("%q, and PostgreSQL's last of %d, %v", got, len(names), err)
	}
}
