package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

var (
	// ErrInitialized is an --init on a store that already has its root user.
	ErrInitialized = errors.New("store: already initialized")
	// ErrNotInitialized is a store with no keyslots: run --init first.
	ErrNotInitialized = errors.New("store: not initialized; run autopanel --init")
	// ErrNoUser is a login for a name with no passphrase slot. Callers report it
	// exactly as a wrong passphrase.
	ErrNoUser = errors.New("store: no such user")
)

// InitRoot makes the first user and both keyslots, in one transaction. It
// refuses a store that has any user: re-initialising would strand every
// secret sealed under the old master key.
func (s *Store) InitRoot(ctx context.Context, name string, pass keyslot.PassphraseSlot, svc keyslot.ServiceSlot) error {
	ps, err := json.Marshal(pass)
	if err != nil {
		return err
	}
	ss, err := json.Marshal(svc)
	if err != nil {
		return err
	}
	now := s.now().Unix()
	return s.tx(ctx, func(tx dao.TxConn) error {
		rows, err := tx.QueryContext(ctx, "SELECT COUNT(*) FROM app_user")
		if err != nil {
			return err
		}
		var n int
		rows.Next()
		err = rows.Scan(&n)
		_ = rows.Close()
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrInitialized
		}
		rows, err = tx.QueryContext(ctx, s.q("INSERT INTO app_user(name, created_at) VALUES (?, ?) RETURNING id"), name, now)
		if err != nil {
			return err
		}
		var id int64
		rows.Next()
		err = rows.Scan(&id)
		_ = rows.Close()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q("INSERT INTO keyslot(kind, user_id, slot, created_at) VALUES ('passphrase', ?, ?, ?)"), id, string(ps), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.q("INSERT INTO keyslot(kind, user_id, slot, created_at) VALUES ('service', NULL, ?, ?)"), string(ss), now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, 'init', 'user.init', ?, 'root user and keyslots created')"), now, "user "+name)
		return err
	})
}

func (s *Store) slot(ctx context.Context, stmt string, args ...any) (string, error) {
	rows, err := s.conn.QueryContext(ctx, s.q(stmt), args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var v string
	return v, rows.Scan(&v)
}

// PassphraseSlot is name's passphrase slot, or ErrNoUser.
func (s *Store) PassphraseSlot(ctx context.Context, name string) (keyslot.PassphraseSlot, error) {
	v, err := s.slot(ctx, "SELECT k.slot FROM keyslot k JOIN app_user u ON u.id = k.user_id WHERE k.kind = 'passphrase' AND u.name = ?", name)
	if err != nil {
		return keyslot.PassphraseSlot{}, err
	}
	if v == "" {
		return keyslot.PassphraseSlot{}, ErrNoUser
	}
	var p keyslot.PassphraseSlot
	return p, json.Unmarshal([]byte(v), &p)
}

// ServiceSlot is the service keyslot, or ErrNotInitialized.
func (s *Store) ServiceSlot(ctx context.Context) (keyslot.ServiceSlot, error) {
	v, err := s.slot(ctx, "SELECT slot FROM keyslot WHERE kind = 'service'")
	if err != nil {
		return keyslot.ServiceSlot{}, err
	}
	if v == "" {
		return keyslot.ServiceSlot{}, ErrNotInitialized
	}
	var p keyslot.ServiceSlot
	return p, json.Unmarshal([]byte(v), &p)
}

// Audit writes one audit entry on its own: for events that change nothing
// else, such as a login attempt (recorded before its effect, R12).
func (s *Store) Audit(ctx context.Context, actor, action, subject, detail string) error {
	_, err := s.conn.ExecContext(ctx, s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, ?, ?, ?)"),
		s.now().Unix(), actor, action, subject, detail)
	return err
}

// ErrNoSecret is a secret the store doesn't hold.
var ErrNoSecret = errors.New("store: no such secret")

func secretAAD(name string) string { return "autopanel:secret:" + name + ":v1" }

// PutSecret seals value under the master key and keeps it as name, with its
// audit entry in the same transaction (R2). The value never reaches the log.
func (s *Store) PutSecret(ctx context.Context, v *keyslot.Vault, name string, value []byte) error {
	sealed, err := v.Seal(secretAAD(name), value)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx dao.TxConn) error { return s.putSecret(ctx, tx, name, sealed) })
}

// putSecret keeps one sealed secret as name, with its audit entry, in tx.
func (s *Store) putSecret(ctx context.Context, tx dao.TxConn, name string, sealed []byte) error {
	now := s.now().Unix()
	if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO secret(name, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT (name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`), name, sealed, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, 'secret.set', ?, '')"), now, audit.Actor(ctx), "secret "+name)
	return err
}

// errNotTheirs is a name PutUserSecret was given that is not one of the
// user's: a caller's mistake, never something a person sees.
var errNotTheirs = errors.New("store: that is not a secret of that user")

// PutUserSecret is PutSecret for an entry that is one user's: one of
// auth.UserSecrets(userID), and nothing else, so what a user's removal
// deletes and what this may write are one list. It writes only while the
// user exists, and the check is in the transaction that writes: the user's
// row is held until the write commits (holdUser). A removal therefore either
// came first, and this answers auth.ErrNoUser and writes nothing, or it
// waits, and then removes what was written. Waiting is not enough if the
// one that waited cannot see why: every transaction of the store reads what
// has committed at each statement (Store.tx).
func (s *Store) PutUserSecret(ctx context.Context, v *keyslot.Vault, userID int64, name string, value []byte) error {
	if !slices.Contains(auth.UserSecrets(userID), name) {
		return errNotTheirs
	}
	sealed, err := v.Seal(secretAAD(name), value)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx dao.TxConn) error {
		if err := s.holdUser(ctx, tx, userID); err != nil {
			return err
		}
		return s.putSecret(ctx, tx, name, sealed)
	})
}

// holdUser answers auth.ErrNoUser when the user is gone, and otherwise keeps
// the user's row from being removed until tx ends. PostgreSQL holds the row
// (FOR SHARE: a removal takes that row before it reads anything of the
// user's, and waits for this). SQLite needs no more than the read: each of
// its transactions is the only writer from its begin.
func (s *Store) holdUser(ctx context.Context, tx dao.TxConn, userID int64) error {
	q := "SELECT 1 FROM app_user WHERE id = ?"
	if s.Engine() == dao.DialectPostgres {
		q += " FOR SHARE"
	}
	rows, err := tx.QueryContext(ctx, s.q(q), userID)
	if err != nil {
		return err
	}
	found := rows.Next()
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if !found {
		return auth.ErrNoUser
	}
	return nil
}

// Secret opens the secret name, or ErrNoSecret.
func (s *Store) Secret(ctx context.Context, v *keyslot.Vault, name string) ([]byte, error) {
	return s.openSecret(ctx, s.conn, v, name)
}

// openSecret is Secret on a connection or in a transaction.
func (s *Store) openSecret(ctx context.Context, on rowQuerier, v *keyslot.Vault, name string) ([]byte, error) {
	rows, err := on.QueryContext(ctx, s.q("SELECT value FROM secret WHERE name = ?"), name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, ErrNoSecret
	}
	var sealed []byte
	if err := rows.Scan(&sealed); err != nil {
		return nil, err
	}
	return v.Open(secretAAD(name), sealed)
}

// SecretNames are the names of the secrets that are kept, in order: no value,
// and no vault, is read.
func (s *Store) SecretNames(ctx context.Context) ([]string, error) {
	rows, err := s.conn.QueryContext(ctx, "SELECT name FROM secret ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// DeleteSecret forgets the secret name, with its audit entry.
func (s *Store) DeleteSecret(ctx context.Context, name string) error {
	return s.tx(ctx, func(tx dao.TxConn) error { return s.dropSecret(ctx, tx, name) })
}

func (s *Store) dropSecret(ctx context.Context, tx dao.TxConn, name string) error {
	if _, err := tx.ExecContext(ctx, s.q("DELETE FROM secret WHERE name = ?"), name); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, 'secret.delete', ?, '')"), s.now().Unix(), audit.Actor(ctx), "secret "+name)
	return err
}
