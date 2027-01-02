package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/yongjohnlee80/golib/dao"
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
