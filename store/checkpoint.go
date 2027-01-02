package store

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/dao/deploy"
	"github.com/yongjohnlee80/golib/dao/postgres"
	"github.com/yongjohnlee80/golib/dao/sqlite"

	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/sql/deployments"
)

// THE CHECKPOINT — the store as it was before a new AutoPanel first opened
// it, for an upgrade that is taken back. A SQLite store is a file, and the
// installer copies it. A PostgreSQL store is dumped and put back here, with
// PostgreSQL's own tools, whose versions follow the server's.
//
// Decision: docs/decisions/updates.md#the-store-is-put-back-from-a-copy-never-by-reverting-scripts

// checkpointFile is the dump, in the folder the caller names.
const checkpointFile = "store.dump"

// identityFile is beside it: the Identity of the store that was dumped, as the
// connection it was dumped by has it.
const identityFile = "store.identity"

var (
	// ErrNoTools is a host without PostgreSQL's client tools.
	ErrNoTools = errors.New("store: PostgreSQL's tools (pg_dump, pg_restore and psql) are not installed")
	// ErrShared is a schema that holds what is not AutoPanel's.
	ErrShared = errors.New("store: the schema holds what is not AutoPanel's")
)

// Peek answers the highest script the store's ledger holds, "" when it holds
// none. It opens the store as it is: nothing is applied and no setting of the
// store is changed, and a store newer than this binary is read all the same.
func Peek(ctx context.Context, cfg Config) (string, error) {
	conn, err := openAsIs(ctx, cfg)
	if err != nil {
		return "", fmt.Errorf("store: opening: %w", err)
	}
	defer conn.Close()
	// deploy's Pending looks for the ledger in "public" alone, and compares it
	// with this binary's scripts: neither is wanted here.
	there := "SELECT name FROM sqlite_master WHERE type = 'table' AND name = '" + deploy.DefaultLedger + "'"
	if cfg.Engine == dao.DialectPostgres {
		there = "SELECT to_regclass('" + deploy.DefaultLedger + "')::text WHERE to_regclass('" + deploy.DefaultLedger + "') IS NOT NULL"
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if ledger, err := column(ctx, tx, there); err != nil || len(ledger) == 0 {
		return "", err
	}
	heads, err := column(ctx, tx, "SELECT script FROM "+deploy.DefaultLedger+" ORDER BY script DESC LIMIT 1")
	if err != nil || len(heads) == 0 {
		return "", err
	}
	return heads[0], nil
}

// ErrAnotherStore is a store that is not the one a checkpoint was taken of.
var ErrAnotherStore = errors.New("store: this is another store than the one that was kept")

// Identity names the store cfg leads to, and not what it holds: a SQLite
// store's file; of a PostgreSQL store the cluster, by the number it was given
// when it was made, the database and the schema. A store that is made again,
// or another one of the same name, has another.
func Identity(ctx context.Context, cfg Config) (string, error) {
	if cfg.Engine != dao.DialectPostgres {
		return "sqlite:" + cfg.Path, nil
	}
	conn, err := postgres.OpenNamed(ctx, "autopanel-identity", cfg.DSN)
	if err != nil {
		return "", fmt.Errorf("store: opening: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	return identityOf(ctx, tx)
}

// identitySQL asks a connection which store it has, in the schema that the
// expression schema names.
func identitySQL(schema string) string {
	return `SELECT 'postgres:' || (SELECT system_identifier FROM pg_control_system()) || ':' || d.oid || ':' || n.oid
FROM pg_database d, pg_namespace n WHERE d.datname = current_database() AND n.nspname = ` + schema
}

func identityOf(ctx context.Context, tx dao.TxConn) (string, error) {
	got, err := column(ctx, tx, identitySQL("current_schema()"))
	if err != nil {
		return "", fmt.Errorf("store: which store it is: %w", err)
	}
	if len(got) != 1 {
		return "", errors.New("store: the connection's search_path names no schema there is")
	}
	return got[0], nil
}

// openAsIs opens the store for reading alone.
func openAsIs(ctx context.Context, cfg Config) (dao.DataConn, error) {
	if cfg.Engine == dao.DialectPostgres {
		return postgres.OpenNamed(ctx, "autopanel-peek", cfg.DSN)
	}
	if _, err := os.Stat(cfg.Path); err != nil {
		return nil, err
	}
	// With nothing in its log the file is the whole store, and immutable reads
	// it without making the two files a reader of a live one shares.
	how := "immutable=1"
	if fi, err := os.Stat(cfg.Path + "-wal"); err == nil && fi.Size() > 0 {
		how = "mode=ro"
	}
	return sqlite.OpenNamed(ctx, "autopanel-peek", "file:"+cfg.Path+"?"+how, sqlite.MaxOpenConns(1))
}

// CanCheckpoint reports why the store at cfg could not be kept by Checkpoint,
// before anything is stopped for it: no tools, tools too old for the server,
// or a schema that is not AutoPanel's alone. nil for SQLite.
func CanCheckpoint(ctx context.Context, cfg Config) error {
	if cfg.Engine != dao.DialectPostgres {
		return nil
	}
	for _, tool := range []hostcmd.Tool{hostcmd.PgDump, hostcmd.PgRestore, hostcmd.Psql} {
		if _, err := hostcmd.Run(ctx, tool, "--version"); err != nil {
			return ErrNoTools
		}
	}
	if _, err := Identity(ctx, cfg); err != nil {
		return err // it could not be told from another when it is put back
	}
	if err := canGuard(ctx, cfg); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "autopanel-check")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	return dump(ctx, cfg, cfg.DSN, dir, "--schema-only")
}

// canGuard runs a block that does nothing, as the restore begins with one
// (writeScript): a role that may not use plpgsql is told before an upgrade, and
// not when it has to be taken back.
func canGuard(ctx context.Context, cfg Config) error {
	conn, err := postgres.OpenNamed(ctx, "autopanel-checkpoint", cfg.DSN)
	if err != nil {
		return fmt.Errorf("store: opening: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "DO $$ BEGIN END $$"); err != nil {
		return fmt.Errorf("store: an upgrade could not be taken back: %w", err)
	}
	return nil
}

// Checkpoint writes the PostgreSQL store at cfg to dir, a folder only this
// user may read. Nothing may be writing to the store.
func Checkpoint(ctx context.Context, cfg Config, dir string) error {
	return dump(ctx, cfg, cfg.DSN, dir)
}

// dump dumps the store at cfg and writes down which one it is. pg_dump makes a
// connection of its own, and a DSN may lead two connections to two servers: it
// is given the snapshot of the transaction that was asked which store it has,
// which no other server and no other database knows. tools is the DSN it
// connects by, cfg's but in a test.
func dump(ctx context.Context, cfg Config, tools, dir string, more ...string) error {
	conn, err := postgres.OpenNamed(ctx, "autopanel-checkpoint", cfg.DSN)
	if err != nil {
		return fmt.Errorf("store: opening: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // once pg_dump has ended: its snapshot ends with this
	schema, _, err := ownSchema(ctx, tx)
	if err != nil {
		return err
	}
	id, err := identityOf(ctx, tx)
	if err != nil {
		return err
	}
	snapshot, err := column(ctx, tx, "SELECT pg_export_snapshot()")
	if err != nil {
		return fmt.Errorf("store: a snapshot to dump: %w", err)
	}
	// Tables are named and not the schema: the schema is not AutoPanel's to
	// make again, and its owner may be another.
	args := append([]string{"--format=custom", "--no-owner", "--table=" + quoteIdent(schema) + ".*", "--file=" + filepath.Join(dir, checkpointFile), "--snapshot=" + snapshot[0]}, more...)
	if err := pgTool(ctx, tools, dir, hostcmd.PgDump, args...); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, identityFile), []byte(id), 0o600)
}

// RestoreCheckpoint makes the PostgreSQL store at cfg the one dir holds. What
// a newer AutoPanel added goes with the rest. It is one transaction: whatever
// stops it, the store is as it was before the call or as it was kept. id is the
// Identity of the store the checkpoint was taken of: any other is not touched.
func RestoreCheckpoint(ctx context.Context, cfg Config, dir, id string) error {
	now, err := Identity(ctx, cfg)
	if err != nil {
		return err
	}
	if id == "" || now != id {
		return ErrAnotherStore
	}
	// An AutoPanel before this one wrote none; an empty one was never on the disk.
	if of, err := os.ReadFile(filepath.Join(dir, identityFile)); err == nil && len(of) > 0 && string(of) != id {
		return ErrAnotherStore
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return restore(ctx, cfg, dir, id, "")
}

// restore is RestoreCheckpoint with a last statement, by which a test has it
// fail at its end. Which store it is, is asked once more on the connection that
// writes and in its transaction, before anything is dropped: psql makes that
// one for itself, and it may lead elsewhere than the one asked before.
func restore(ctx context.Context, cfg Config, dir, id, last string) error {
	file := filepath.Join(dir, checkpointFile)
	if fi, err := os.Stat(file); err != nil || fi.Size() == 0 {
		return fmt.Errorf("store: no checkpoint in %s", dir)
	}
	work, err := os.MkdirTemp(dir, "restore") // 0700: it holds the store's rows
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	kept, script := filepath.Join(work, "kept.sql"), filepath.Join(work, "script.sql")
	if err := pgTool(ctx, cfg.DSN, dir, hostcmd.PgRestore, "--no-owner", "--file="+kept, file); err != nil {
		return err // the dump is read whole before the store is touched
	}
	schema, tables, err := ownTablesAt(ctx, cfg)
	if err != nil {
		return err
	}
	if err := writeScript(script, kept, schema, id, tables, last); err != nil {
		return err
	}
	err = pgTool(ctx, cfg.DSN, dir, hostcmd.Psql, "--no-psqlrc", "--quiet", "--single-transaction", "--set=ON_ERROR_STOP=1", "--output=/dev/null", "--file="+script)
	if err != nil && strings.Contains(err.Error(), saysAnother) {
		return ErrAnotherStore
	}
	return err
}

// saysAnother is what the restore's first statement fails with.
const saysAnother = "autopanel: not the store that was kept"

// writeScript writes the restore: nothing at all unless the store is id's, then
// the tables there are now dropped, then what was kept, then last.
func writeScript(script, kept, schema, id string, tables []string, last string) (err error) {
	in, err := os.Open(kept)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(script, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	w := bufio.NewWriter(out)
	// A server or a role may have it off, and a backslash in a name is then the
	// beginning of something else.
	w.WriteString("SET LOCAL standard_conforming_strings = on;\n")
	block := fmt.Sprintf("BEGIN IF (%s) IS DISTINCT FROM %s THEN RAISE EXCEPTION '%s'; END IF; END",
		identitySQL(quoteLiteral(schema)), quoteLiteral(id), saysAnother)
	tag := "$autopanel$"
	for strings.Contains(block, tag) { // a schema may be named anything
		tag = tag[:len(tag)-1] + "x$"
	}
	fmt.Fprintf(w, "DO %s %s %s;\n", tag, block, tag)
	if len(tables) > 0 {
		// All of them in one statement, so that they may refer to each other;
		// and not CASCADE: what somebody else built on one stops the restore.
		named := make([]string, len(tables))
		for i, t := range tables {
			named[i] = quoteIdent(schema) + "." + quoteIdent(t)
		}
		fmt.Fprintf(w, "DROP TABLE %s RESTRICT;\n", strings.Join(named, ", "))
	}
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadString('\n')
		// Tools of version 17 and later set this before anything else, and a
		// server before 17 does not know it. The rows are never looked at.
		if strings.HasPrefix(line, "CREATE ") || strings.HasPrefix(line, "COPY ") || err != nil {
			w.WriteString(line)
			break
		}
		if line != "SET transaction_timeout = 0;\n" {
			w.WriteString(line)
		}
	}
	if _, err := io.Copy(w, r); err != nil {
		return err
	}
	w.WriteString(last)
	return w.Flush()
}

// ownTablesAt is ownSchema of the store at cfg, on a connection of its own.
func ownTablesAt(ctx context.Context, cfg Config) (schema string, tables []string, err error) {
	conn, err := postgres.OpenNamed(ctx, "autopanel-checkpoint", cfg.DSN)
	if err != nil {
		return "", nil, fmt.Errorf("store: opening: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return ownSchema(ctx, tx)
}

// ownSchema answers the schema the store is in, when all it holds is
// AutoPanel's: a checkpoint put back would otherwise undo what somebody else
// wrote there since. tables are the ones it holds.
func ownSchema(ctx context.Context, tx dao.TxConn) (schema string, tables []string, err error) {
	if schemas, err := column(ctx, tx, "SELECT COALESCE(current_schema(), '')"); err != nil {
		return "", nil, err
	} else if schema = schemas[0]; schema == "" {
		return "", nil, errors.New("store: the connection's search_path names no schema there is")
	}
	tables, err = column(ctx, tx, `SELECT c.relname::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p') ORDER BY 1`)
	if err != nil {
		return "", nil, err
	}
	ours, err := ownTables()
	if err != nil {
		return "", nil, err
	}
	var others []string
	for _, t := range tables {
		if !ours[t] {
			others = append(others, t)
		}
	}
	rest, err := column(ctx, tx, `SELECT c.relname::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = current_schema() AND (c.relkind IN ('v', 'm', 'f') OR c.relkind = 'S' AND NOT EXISTS (
  SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype IN ('a', 'i')))
UNION ALL SELECT p.proname::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = current_schema()
UNION ALL SELECT t.typname::text FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
WHERE n.nspname = current_schema() AND t.typtype IN ('d', 'e', 'r')`)
	if err != nil {
		return "", nil, err
	}
	// What is elsewhere and stands on one of these tables: it is in no dump of
	// them, and would be in the way of a restore or be lost in it.
	leaning, err := column(ctx, tx, `WITH ours AS (SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p'))
SELECT v.oid::regclass::text FROM pg_depend d JOIN pg_rewrite r ON d.classid = 'pg_rewrite'::regclass AND r.oid = d.objid JOIN pg_class v ON v.oid = r.ev_class
  WHERE d.refclassid = 'pg_class'::regclass AND d.refobjid IN (SELECT oid FROM ours) AND v.oid NOT IN (SELECT oid FROM ours)
UNION SELECT conrelid::regclass::text FROM pg_constraint WHERE contype = 'f' AND confrelid IN (SELECT oid FROM ours) AND conrelid NOT IN (SELECT oid FROM ours)
UNION SELECT inhrelid::regclass::text FROM pg_inherits WHERE inhparent IN (SELECT oid FROM ours) AND inhrelid NOT IN (SELECT oid FROM ours)
UNION SELECT 'the publication ' || p.pubname FROM pg_publication_rel x JOIN pg_publication p ON p.oid = x.prpubid WHERE x.prrelid IN (SELECT oid FROM ours)`)
	if err != nil {
		return "", nil, err
	}
	if len(leaning) > 0 {
		return "", nil, fmt.Errorf("%w alone: %s stands on its tables", ErrShared, strings.Join(leaning, ", "))
	}
	if others = append(others, rest...); len(others) > 0 {
		sort.Strings(others)
		if len(others) > 5 {
			others = append(others[:5], "…")
		}
		return "", nil, fmt.Errorf("%w: %s holds %s", ErrShared, schema, strings.Join(others, ", "))
	}
	return schema, tables, nil
}

// column reads a query's one column of text.
func column(ctx context.Context, tx dao.TxConn, q string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

var createTable = regexp.MustCompile(`(?im)^\s*CREATE TABLE (?:IF NOT EXISTS )?([a-z_][a-z0-9_]*)`)

// ownTables are the tables this binary's scripts make, and the ledger.
func ownTables() (map[string]bool, error) {
	out := map[string]bool{deploy.DefaultLedger: true}
	err := fs.WalkDir(deployments.FS(), dao.DialectPostgres, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(deployments.FS(), path)
		for _, m := range createTable.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
		return err
	})
	return out, err
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// pgTool runs one of PostgreSQL's tools on the server dsn names. A command
// line and an environment can be read by others: the connection, which holds a
// password, is in a file of dir for as long as the tool runs.
func pgTool(ctx context.Context, dsn, dir string, tool hostcmd.Tool, args ...string) error {
	set, err := dsnSettings(dsn)
	if err != nil {
		return err
	}
	conf, err := serviceFile(set)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "connection") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(conf)
	if cerr := f.Close(); err != nil || cerr != nil {
		return errors.Join(err, cerr)
	}
	env := []string{"PGSERVICEFILE=" + f.Name(), "PGSERVICE=" + pgService}
	if set["host"] != "" {
		// Debian's wrapper takes the newest tools it has only for a host that is
		// named, and those of the host's own cluster otherwise.
		env = append(env, "PGHOST="+set["host"])
	}
	var out bytes.Buffer
	err = hostcmd.Stream(ctx, tool, dir, env, &out, &out, args...)
	switch {
	case errors.Is(err, hostcmd.ErrNoTool):
		return ErrNoTools
	case err != nil:
		said := strings.TrimSpace(out.String())
		if len(said) > 600 { // the end says why
			said = "…" + strings.ToValidUTF8(said[len(said)-600:], "")
		}
		return fmt.Errorf("store: %s: %w: %s", filepath.Base(tool.Path()), err, said)
	}
	return nil
}

const pgService = "autopanel"

// libpq are the settings a DSN may hold that PostgreSQL's tools take. What
// else it holds is the driver's own, or a setting of the session such as its
// search_path, which the tools are given in their own way.
var libpq = []string{"host", "hostaddr", "port", "user", "password", "dbname", "passfile", "connect_timeout",
	"sslmode", "sslrootcert", "sslcert", "sslkey", "sslpassword", "sslsni", "channel_binding", "target_session_attrs", "krbsrvname"}

// serviceFile is a DSN's settings as libpq's service file has them.
func serviceFile(set map[string]string) (string, error) {
	var b strings.Builder
	b.WriteString("[" + pgService + "]\n")
	for _, k := range libpq {
		v, ok := set[k]
		if !ok || v == "" {
			continue
		}
		if strings.ContainsAny(v, "\r\n") || strings.TrimSpace(v) != v {
			return "", fmt.Errorf("store: the connection's %s cannot be given to PostgreSQL's tools", k)
		}
		b.WriteString(k + "=" + v + "\n")
	}
	return b.String(), nil
}

// dsnSettings reads a DSN, a URL or keywords and values. Its errors do not quote it: it holds a password.
func dsnSettings(dsn string) (map[string]string, error) {
	bad := errors.New("store: the PostgreSQL connection string could not be read")
	set := map[string]string{}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return nil, bad
		}
		var hosts, ports []string
		for _, h := range strings.Split(u.Host, ",") {
			host, port := h, ""
			if i := strings.LastIndex(h, ":"); i >= 0 && !strings.HasSuffix(h, "]") {
				host, port = h[:i], h[i+1:]
			}
			hosts, ports = append(hosts, strings.Trim(host, "[]")), append(ports, port)
		}
		set["host"], set["port"] = strings.Join(hosts, ","), strings.Trim(strings.Join(ports, ","), ",")
		if u.User != nil {
			set["user"] = u.User.Username()
			set["password"], _ = u.User.Password()
		}
		set["dbname"] = strings.TrimPrefix(u.Path, "/")
		for k, v := range u.Query() {
			if k == "database" {
				k = "dbname"
			}
			set[k] = v[0]
		}
		return set, nil
	}
	for s := strings.TrimSpace(dsn); s != ""; s = strings.TrimSpace(s) {
		k, rest, ok := strings.Cut(s, "=")
		if k = strings.TrimSpace(k); !ok || k == "" {
			return nil, bad
		}
		rest = strings.TrimLeft(rest, " \t\r\n")
		quoted := strings.HasPrefix(rest, "'")
		if quoted {
			rest = rest[1:]
		}
		var v strings.Builder
		i, ended := 0, !quoted
		for ; i < len(rest); i++ {
			c := rest[i]
			if c == '\\' && i+1 < len(rest) {
				i++
				v.WriteByte(rest[i])
				continue
			}
			if quoted && c == '\'' {
				i, ended = i+1, true
				break
			}
			if !quoted && strings.IndexByte(" \t\r\n", c) >= 0 {
				break
			}
			v.WriteByte(c)
		}
		if !ended {
			return nil, bad
		}
		if k == "database" {
			k = "dbname"
		}
		set[k], s = v.String(), rest[i:]
	}
	return set, nil
}
