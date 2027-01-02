package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/dao/postgres"
)

func TestADSNIsGivenToPostgreSQLsTools(t *testing.T) {
	for dsn, want := range map[string]string{
		"postgres://ap:p%40ss@db.example.com:5433/panel?sslmode=require&search_path=autopanel&pool_max_conns=3": "host=db.example.com port=5433 user=ap password=p@ss dbname=panel sslmode=require",
		"postgresql:///panel?host=/run/postgresql":                                                              "host=/run/postgresql dbname=panel",
		"postgres://ap@[::1]:5432/panel":                                                                        "host=::1 port=5432 user=ap dbname=panel",
		"postgres://ap@a:1,b:2/panel":                                                                           "host=a,b port=1,2 user=ap dbname=panel",
		`host=/run/x user = ap password='it''s'`:                                                                "", // a quote ends the value, and what follows is no setting
		`host=/run/x user = ap password='it\'s a \\ word' database=panel search_path=autopanel`:                 `host=/run/x user=ap password=it's a \ word dbname=panel`,
		`host=x password=''`:                                                                                    "host=x",
		`host=x password='no end`:                                                                               "",
		"postgres://a:b c@%zz/":                                                                                 "",
		"host":                                                                                                  "",
		"password='two\nlines'":                                                                                 "",
		"postgres://u:p%0Aq@h/d":                                                                                "",
	} {
		got := ""
		set, err := dsnSettings(dsn)
		if err == nil {
			got, err = serviceFile(set)
		}
		if want == "" {
			if err == nil {
				t.Errorf("%q was read as %q", dsn, got)
			} else if strings.Contains(err.Error(), "b c") || strings.Contains(err.Error(), "no end") {
				t.Errorf("the error says the password: %v", err)
			}
			continue
		}
		if err != nil || got != "[autopanel]\n"+strings.Join(splitSettings(want), "\n")+"\n" {
			t.Errorf("%q:\n%s%v\nwant %s", dsn, got, err, want)
		}
	}
}

// splitSettings splits at each " key=", so that a value may hold a space.
func splitSettings(s string) []string {
	var out []string
	for _, w := range strings.Split(s, " ") {
		if len(out) > 0 && !strings.Contains(w, "=") {
			out[len(out)-1] += " " + w
			continue
		}
		out = append(out, w)
	}
	return out
}

// TestPeekLeavesASQLiteStoreAsItIs: closed, and while it is in use.
func TestPeekLeavesASQLiteStoreAsItIs(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "a dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Engine: dao.DialectSQLite, Path: filepath.Join(dir, "store.db")}
	if _, err := Peek(ctx, cfg); err == nil {
		t.Error("a store that is not there was read")
	}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	live, err := Peek(ctx, cfg)
	if err != nil || !strings.HasPrefix(live, "0000") {
		t.Fatalf("in use: %q, %v", live, err)
	}
	if err := s.PutSetting(ctx, "a", "b"); err != nil {
		t.Fatalf("a write after it was read: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	if got, err := Peek(ctx, cfg); err != nil || got != live {
		t.Fatalf("closed: %q, %v; want %q", got, err, live)
	}
	if after := files(t, dir); !maps.Equal(before, after) {
		t.Errorf("the store's files changed: %v, then %v", before, after)
	}
}

func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return out
}

// ownSchemaDSN is the test server's DSN with a schema of this test's own.
func ownSchemaDSN(t *testing.T) (dsn string, admin dao.DataConn, schema string) {
	t.Helper()
	base := os.Getenv("AUTOPANEL_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("no AUTOPANEL_TEST_POSTGRES_DSN")
	}
	ctx := context.Background()
	schema = "Way back"
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" {
		t.Skip("the test server's DSN is no URL")
	}
	q := u.Query()
	q.Set("search_path", `"Way back"`)
	u.RawQuery = q.Encode()
	dsn = u.String()
	admin, err = postgres.OpenNamed(ctx, "admin", base)
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { _, _ = admin.ExecContext(ctx, `DROP SCHEMA IF EXISTS "Way back" CASCADE`) }
	drop()
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA "Way back"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { drop(); _ = admin.Close() })
	// The tools have to be there and as new as the server. A run of the
	// project's own checks has them.
	err = CanCheckpoint(ctx, Config{Engine: dao.DialectPostgres, DSN: dsn})
	if errors.Is(err, ErrNoTools) || err != nil && strings.Contains(err.Error(), "server version mismatch") {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	return dsn, admin, schema
}

// contents is every row of every table, and every constraint and index.
func contents(t *testing.T, admin dao.DataConn, schema string) map[string]string {
	t.Helper()
	ctx := context.Background()
	read := func(q string) []string {
		tx, err := admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		got, err := column(ctx, tx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return got
	}
	out := map[string]string{}
	for _, table := range read(`SELECT tablename::text FROM pg_tables WHERE schemaname = '` + schema + `'`) {
		out[table] = strings.Join(read(`SELECT t::text FROM "`+schema+`"."`+table+`" t ORDER BY 1`), "\n")
	}
	// A BETWEEN written back is an AND with one pair of brackets fewer.
	out["its constraints"] = strings.NewReplacer("(", "", ")", "").Replace(strings.Join(read(`SELECT conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = '"`+schema+`"'::regnamespace ORDER BY 1`), "\n"))
	out["its indexes"] = strings.Join(read(`SELECT indexdef FROM pg_indexes WHERE schemaname = '`+schema+`' ORDER BY 1`), "\n")
	out["its columns"] = strings.Join(read(`SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || COALESCE(column_default, '') || ' ' || is_identity FROM information_schema.columns WHERE table_schema = '`+schema+`' ORDER BY 1`), "\n")
	return out
}

func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}

// TestAPostgreSQLStoreIsPutBackAsItWas: a newer AutoPanel's scripts and what
// its start wrote into older tables are undone, twice over, and the store
// opens and is written to again.
func TestAPostgreSQLStoreIsPutBackAsItWas(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	open := func() *Store {
		t.Helper()
		s, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	for i := range 5 {
		if err := s.PutSetting(ctx, fmt.Sprint("k", i), "it's \\ a\nvalue"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Lease(ctx, "host"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	before := contents(t, admin, schema)
	if len(before) < 30 || !strings.Contains(before["audit"], "setting.set") {
		t.Fatalf("the store was not read: %d tables", len(before))
	}
	head, err := Peek(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := CanCheckpoint(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	if after := contents(t, admin, schema); !maps.Equal(before, after) {
		t.Fatal("keeping the store changed it")
	}
	for range 2 {
		for _, q := range []string{
			`UPDATE "Way back".setting SET value = 'changed'`, `DELETE FROM "Way back".audit`,
			`ALTER TABLE "Way back".setting ADD COLUMN more text`,
			`DROP TABLE "Way back".forward CASCADE`,
			`ALTER TABLE "Way back".route ADD CONSTRAINT more CHECK (id > 0)`,
			`INSERT INTO "Way back".schema_version VALUES ('999999_update_later.sql', repeat('0', 64), 1)`,
		} {
			if _, err := admin.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if got, err := Peek(ctx, cfg); err != nil || got != "999999_update_later.sql" {
			t.Fatalf("a newer store's head = %q, %v", got, err)
		}
		if err := RestoreCheckpoint(ctx, cfg, dir, identity(t, cfg)); err != nil {
			t.Fatal(err)
		}
		after := contents(t, admin, schema)
		for _, k := range slices.Sorted(maps.Keys(before)) {
			if before[k] != after[k] {
				was, is := strings.Split(before[k], "\n"), strings.Split(after[k], "\n")
				t.Errorf("%s is not what it was:\ngone %q\nnew  %q", k, without(was, is), without(is, was))
			}
		}
		if len(after) != len(before) {
			t.Errorf("%d tables; there were %d", len(after), len(before))
		}
	}
	if got, err := Peek(ctx, cfg); err != nil || got != head {
		t.Errorf("the head = %q, %v; it was %q", got, err, head)
	}
	s = open()
	defer s.Close()
	if err := s.PutSetting(ctx, "k0", "again"); err != nil { // the audit's ids go on
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "connection*")); len(left) != 0 {
		t.Errorf("the connection was left in %v", left)
	}
}

// TestACheckpointThatIsNotWholeTouchesNothing: cut short, empty or missing,
// the store is left as the newer one made it.
func TestACheckpointThatIsNotWholeTouchesNothing(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutSetting(ctx, "k", strings.Repeat("a long value ", 500)); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(filepath.Join(dir, checkpointFile))
	if err != nil {
		t.Fatal(err)
	}
	before := contents(t, admin, schema)
	for name, b := range map[string][]byte{"cut": whole[:len(whole)-200], "half": whole[:len(whole)/2], "empty": {}, "another file": []byte("hello")} {
		if err := os.WriteFile(filepath.Join(dir, checkpointFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RestoreCheckpoint(ctx, cfg, dir, identity(t, cfg)); err == nil {
			t.Errorf("%s: it was put back", name)
		}
		if !maps.Equal(before, contents(t, admin, schema)) {
			t.Fatalf("%s: the store was changed", name)
		}
	}
	if err := RestoreCheckpoint(ctx, cfg, t.TempDir(), identity(t, cfg)); err == nil {
		t.Error("no checkpoint at all was put back")
	}
}

// TestARestoreThatFailsPartWayLeavesTheStore: the tables dropped for it are
// there again, for the same transaction dropped them.
func TestARestoreThatFailsPartWayLeavesTheStore(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.PutSetting(ctx, "k", "v")
	_ = s.Close()
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	before := contents(t, admin, schema)
	if err := restore(ctx, cfg, dir, identity(t, cfg), "SELECT 1/0;\n"); err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("the restore = %v; want it to fail at its last line", err)
	}
	if !maps.Equal(before, contents(t, admin, schema)) {
		t.Error("the store is not as it was")
	}
	if err := RestoreCheckpoint(ctx, cfg, dir, identity(t, cfg)); err != nil {
		t.Errorf("run again: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 2 { // the dump, and which store it is of
		t.Errorf("it left %v beside the checkpoint", left)
	}
}

// TestARestoreTakesNothingOfOthersWithIt: what the look beforehand does not
// know of still stops the restore, and is there after it.
func TestARestoreTakesNothingOfOthersWithIt(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.ExecContext(ctx, "DROP FUNCTION IF EXISTS public.theirs") })
	if _, err := admin.ExecContext(ctx, `CREATE OR REPLACE FUNCTION public.theirs(r "Way back".setting) RETURNS text LANGUAGE sql AS 'SELECT r.key'`); err != nil {
		t.Fatal(err)
	}
	before := contents(t, admin, schema)
	if err := RestoreCheckpoint(ctx, cfg, dir, identity(t, cfg)); err == nil || !strings.Contains(err.Error(), "depend") {
		t.Errorf("the restore = %v; want it stopped by what depends on a table", err)
	}
	if !maps.Equal(before, contents(t, admin, schema)) {
		t.Error("the store was changed")
	}
	if _, err := admin.ExecContext(ctx, `SELECT public.theirs(NULL)`); err != nil {
		t.Errorf("their function is gone: %v", err)
	}
}

// TestASchemaSharedWithOthersIsNotKept: putting it back would undo their work.
func TestASchemaSharedWithOthersIsNotKept(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	for make, drop := range map[string]string{
		`CREATE TABLE "Way back".theirs(a int)`:                                        `DROP TABLE "Way back".theirs`,
		`CREATE VIEW "Way back".theirs AS SELECT 1 AS a`:                               `DROP VIEW "Way back".theirs`,
		`CREATE SEQUENCE "Way back".theirs`:                                            `DROP SEQUENCE "Way back".theirs`,
		`CREATE FUNCTION "Way back".theirs() RETURNS int LANGUAGE sql AS 'SELECT 1'`:   `DROP FUNCTION "Way back".theirs()`,
		`CREATE VIEW public.theirs AS SELECT key FROM "Way back".setting`:              `DROP VIEW public.theirs`,
		`CREATE MATERIALIZED VIEW public.theirs AS SELECT key FROM "Way back".setting`: `DROP MATERIALIZED VIEW public.theirs`,
		`CREATE TABLE public.theirs (k text REFERENCES "Way back".setting (key))`:      `DROP TABLE public.theirs`,
		`CREATE TABLE public.theirs () INHERITS ("Way back".setting)`:                  `DROP TABLE public.theirs`,
		`CREATE PUBLICATION theirs FOR TABLE "Way back".setting`:                       `DROP PUBLICATION theirs`,
		`CREATE TYPE "Way back".theirs AS ENUM ('a')`:                                  `DROP TYPE "Way back".theirs`,
	} {
		if _, err := admin.ExecContext(ctx, make); err != nil {
			t.Fatal(err)
		}
		before := contents(t, admin, schema)
		for what, err := range map[string]error{"looked at": CanCheckpoint(ctx, cfg), "kept": Checkpoint(ctx, cfg, t.TempDir()), "put back": RestoreCheckpoint(ctx, cfg, dir, identity(t, cfg))} {
			if !errors.Is(err, ErrShared) || !strings.Contains(err.Error(), "theirs") {
				t.Errorf("%s: %s: %v", make, what, err)
			}
		}
		if !maps.Equal(before, contents(t, admin, schema)) {
			t.Errorf("%s: something changed", make)
		}
		if _, err := admin.ExecContext(ctx, drop); err != nil {
			t.Fatal(err)
		}
	}
}

func identity(t *testing.T, cfg Config) string {
	t.Helper()
	id, err := Identity(context.Background(), cfg)
	if err != nil || id == "" {
		t.Fatalf("%q, %v", id, err)
	}
	return id
}

// TestACheckpointIsPutBackOverItsOwnStoreAlone: the settings name another
// AutoPanel's store by the time the upgrade is taken back. It has the same
// tables and the same schema's name, and passes for AutoPanel's own.
func TestACheckpointIsPutBackOverItsOwnStoreAlone(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	fill := func(what string) string {
		t.Helper()
		s, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.PutSetting(ctx, "whose", what); err != nil {
			t.Fatal(err)
		}
		return identity(t, cfg)
	}
	first := fill("the first")
	dir := t.TempDir()
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER SCHEMA "` + schema + `" RENAME TO "first one"`, `CREATE SCHEMA "` + schema + `"`} {
		if _, err := admin.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = admin.ExecContext(ctx, `DROP SCHEMA IF EXISTS "first one" CASCADE`) })
	if second := fill("the second"); second == first {
		t.Fatalf("both are %q", first)
	}
	before := contents(t, admin, schema)
	for _, id := range []string{first, ""} {
		if err := RestoreCheckpoint(ctx, cfg, dir, id); !errors.Is(err, ErrAnotherStore) {
			t.Errorf("with %q: %v", id, err)
		}
	}
	if after := contents(t, admin, schema); !maps.Equal(before, after) {
		t.Error("another store was written to")
	}
	if a, b := identity(t, Config{Engine: dao.DialectSQLite, Path: "/a/autopanel.db"}), identity(t, Config{Engine: dao.DialectSQLite, Path: "/b/autopanel.db"}); a == b {
		t.Errorf("two files are both %q", a)
	}
}

// TestTheConnectionThatWritesIsAsked: one DSN can lead two connections to two
// servers, as when the first has failed over between them. What the earlier
// connection said does not hold for the one that drops the tables.
func TestTheConnectionThatWritesIsAsked(t *testing.T) {
	dsn, admin, schema := ownSchemaDSN(t)
	ctx := context.Background()
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	dir, id := t.TempDir(), identity(t, cfg)
	if err := Checkpoint(ctx, cfg, dir); err != nil {
		t.Fatal(err)
	}
	before := contents(t, admin, schema)
	// As the check before it would have passed for another server.
	if err := restore(ctx, cfg, dir, id+"1", ""); !errors.Is(err, ErrAnotherStore) {
		t.Errorf("the restore on another store's connection: %v", err)
	}
	if after := contents(t, admin, schema); !maps.Equal(before, after) {
		t.Error("another store was written to")
	}

	// What is kept says which store it is of, by the connection that gave it.
	of := filepath.Join(dir, identityFile)
	if b, err := os.ReadFile(of); err != nil || string(b) != id {
		t.Errorf("kept as %q, %v; want %q", b, err, id)
	}
	for what, want := range map[string]error{id + "1": ErrAnotherStore, "": nil, id: nil} {
		if err := os.WriteFile(of, []byte(what), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RestoreCheckpoint(ctx, cfg, dir, id); !errors.Is(err, want) {
			t.Errorf("kept as %q: %v; want %v", what, err, want)
		}
	}
	_ = os.Remove(of)
	if err := RestoreCheckpoint(ctx, cfg, dir, id); err != nil {
		t.Errorf("kept by an AutoPanel that did not say: %v", err)
	}
}

// TestADumpComesFromTheStoreThatWasAsked: pg_dump is led to a database that
// has the same schema and the same tables, and gives nothing.
func TestADumpComesFromTheStoreThatWasAsked(t *testing.T) {
	dsn, admin, _ := ownSchemaDSN(t)
	ctx := context.Background()
	drop := func() { _, _ = admin.ExecContext(ctx, `DROP DATABASE IF EXISTS way_back_other WITH (FORCE)`) }
	drop()
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE way_back_other`); err != nil {
		t.Skip(err) // this test's user makes no databases
	}
	t.Cleanup(drop)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/way_back_other"
	other := Config{Engine: dao.DialectPostgres, DSN: u.String()}
	there, err := postgres.OpenNamed(ctx, "other", other.DSN)
	if err != nil {
		t.Fatal(err)
	}
	_, err = there.ExecContext(ctx, `CREATE SCHEMA "Way back"`)
	_ = there.Close()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Engine: dao.DialectPostgres, DSN: dsn}
	for _, c := range []Config{cfg, other} {
		s, err := Open(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	dir := t.TempDir()
	if err := dump(ctx, cfg, other.DSN, dir); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Errorf("another database was dumped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, identityFile)); err == nil {
		t.Error("and it was written down as the store that was asked")
	}
	if err := dump(ctx, cfg, cfg.DSN, dir); err != nil {
		t.Errorf("its own: %v", err)
	}
}

// TestARoleThatCannotGuardTheRestoreIsTold, before anything is stopped for an
// upgrade: one that may not use plpgsql.
func TestARoleThatCannotGuardTheRestoreIsTold(t *testing.T) {
	dsn, admin, _ := ownSchemaDSN(t)
	ctx := context.Background()
	drop := func() { _, _ = admin.ExecContext(ctx, `DROP DATABASE IF EXISTS way_back_guard WITH (FORCE)`) }
	drop()
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE way_back_guard`); err != nil {
		t.Skip(err) // this test's user makes no databases
	}
	t.Cleanup(drop)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/way_back_guard"
	cfg := Config{Engine: dao.DialectPostgres, DSN: u.String()}
	if err := canGuard(ctx, cfg); err != nil {
		t.Fatalf("with plpgsql: %v", err)
	}
	there, err := postgres.OpenNamed(ctx, "guard", cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	// Gone from this database, which is refused as a role without its use is.
	_, err = there.ExecContext(ctx, `DROP EXTENSION plpgsql CASCADE`)
	_ = there.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := canGuard(ctx, cfg); err == nil || !strings.Contains(err.Error(), "could not be taken back") {
		t.Errorf("without it: %v", err)
	}
	if err := CanCheckpoint(ctx, cfg); err == nil {
		t.Error("the store is said to be one that can be kept")
	}
}

// TestASchemaOfAnyNameIsGuarded: one that holds the block's own quotes, and one
// with a backslash on a server that reads it as the beginning of something.
func TestASchemaOfAnyNameIsGuarded(t *testing.T) {
	dsn, admin, _ := ownSchemaDSN(t)
	ctx := context.Background()
	for _, schema := range []string{`a $autopanel$ b`, `a $autopanel$$autopanelx$ b`, `back\' slash\\`} {
		drop := func() { _, _ = admin.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+quoteIdent(schema)+` CASCADE`) }
		drop()
		if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+quoteIdent(schema)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(drop)
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", quoteIdent(schema))
		q.Set("standard_conforming_strings", "off")
		u.RawQuery = q.Encode()
		conn, err := postgres.OpenNamed(ctx, "named", u.String())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		id, err := identityOf(ctx, tx)
		if err != nil {
			t.Fatalf("%s: %v", schema, err)
		}
		dir := t.TempDir()
		kept, script := filepath.Join(dir, "kept.sql"), filepath.Join(dir, "script.sql")
		if err := os.WriteFile(kept, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeScript(script, kept, schema, id, nil, ""); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.SplitAfter(strings.TrimSpace(string(b)), ";\n") {
			if _, err := tx.ExecContext(ctx, strings.TrimSuffix(strings.TrimSpace(line), ";")); err != nil {
				t.Errorf("%s: its own store is refused: %v\n%s", schema, err, line)
			}
		}
		_ = tx.Rollback()
		_ = conn.Close()
	}
}
