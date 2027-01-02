package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/dao/deploy"

	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

// CopyFile is a SQLite store's copy, in the folder CopyTo is given. PostgreSQL's
// is a checkpoint.
const CopyFile = "store.db"

// CopyTo writes the store as it is at this moment to dir, a folder only this
// user may read, while it is in use: for SQLite by its own VACUUM INTO, for
// PostgreSQL as an upgrade's checkpoint. cfg is the store's.
func (s *Store) CopyTo(ctx context.Context, cfg Config, dir string) error {
	if cfg.Engine == dao.DialectPostgres {
		return Checkpoint(ctx, cfg, dir)
	}
	to := filepath.Join(dir, CopyFile)
	if err := os.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) { // it writes over none
		return err
	}
	if _, err := s.conn.ExecContext(ctx, "VACUUM INTO ?", to); err != nil {
		return err
	}
	return os.Chmod(to, 0o600)
}

// LookAtCopy is nil when dir holds a copy that CopyTo wrote of a store of that
// engine, and it can be read.
func LookAtCopy(ctx context.Context, cfg Config, dir string) error {
	if cfg.Engine == dao.DialectPostgres {
		out, err := hostcmd.Run(ctx, hostcmd.PgRestore, "--list", filepath.Join(dir, checkpointFile))
		if err == nil && !bytes.Contains(out, []byte(deploy.DefaultLedger)) {
			err = errors.New("store: the dump has no ledger of scripts")
		}
		return err
	}
	conn, err := openAsIs(ctx, Config{Path: filepath.Join(dir, CopyFile)})
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if said, err := column(ctx, tx, "PRAGMA quick_check(1)"); err != nil || len(said) != 1 || said[0] != "ok" {
		return errors.Join(err, fmt.Errorf("store: the copy is not whole: %q", said))
	}
	if head, err := column(ctx, tx, "SELECT script FROM "+deploy.DefaultLedger+" ORDER BY script DESC LIMIT 1"); err != nil || len(head) != 1 {
		return errors.Join(err, errors.New("store: the copy has no ledger of scripts"))
	}
	return nil
}
