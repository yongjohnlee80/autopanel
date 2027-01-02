package store

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
)

// Users is the auth module's Store on the store. Each change writes its audit
// entry in the same transaction (R2), and a change that could leave no admin
// checks the admins inside it, under a lock on their rows (R3).
func (s *Store) Users() auth.Store { return userStore{s} }

type userStore struct{ s *Store }

const userColumns = "id, name, role, verifier, must_change, disabled_at, locked_until, fail_count, last_login_at, totp, totp_last_step, totp_by, totp_gen, created_at"

// rowQuerier is a connection or a transaction.
type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (dao.Rows, error)
}

func (us userStore) PassphraseSlot(ctx context.Context, name string) (keyslot.PassphraseSlot, error) {
	return us.s.PassphraseSlot(ctx, name)
}

func scanUser(rows dao.Rows) (auth.User, error) {
	var u auth.User
	var role string
	var mustChange, totp int64
	err := rows.Scan(&u.ID, &u.Name, &role, &u.Verifier, &mustChange, &u.DisabledAt, &u.LockedUntil, &u.FailCount,
		&u.LastLoginAt, &totp, &u.TOTPLastStep, &u.TOTPBy, &u.TOTPGen, &u.CreatedAt)
	u.Role, u.MustChange, u.TOTP = auth.Role(role), mustChange != 0, totp != 0
	return u, err
}

// rootID is the first user's id: --init's.
func (us userStore) rootID(ctx context.Context, q rowQuerier) (int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT COALESCE(MIN(id), 0) FROM app_user")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var id int64
	rows.Next()
	return id, rows.Scan(&id)
}

func (us userStore) users(ctx context.Context, q rowQuerier, where string, args ...any) ([]auth.User, error) {
	root, err := us.rootID(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, us.s.q("SELECT "+userColumns+" FROM app_user "+where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auth.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		u.Root = u.ID == root
		out = append(out, u)
	}
	return out, rows.Err()
}

func (us userStore) one(ctx context.Context, q rowQuerier, where string, args ...any) (auth.User, error) {
	list, err := us.users(ctx, q, where, args...)
	if err != nil {
		return auth.User{}, err
	}
	if len(list) == 0 {
		return auth.User{}, auth.ErrNoUser
	}
	return list[0], nil
}

func (us userStore) User(ctx context.Context, name string) (auth.User, error) {
	return us.one(ctx, us.s.conn, "WHERE name = ?", name)
}

func (us userStore) UserByID(ctx context.Context, id int64) (auth.User, error) {
	return us.one(ctx, us.s.conn, "WHERE id = ?", id)
}

func (us userStore) Users(ctx context.Context) ([]auth.User, error) {
	list, err := us.users(ctx, us.s.conn, "ORDER BY name")
	if list == nil {
		list = []auth.User{}
	}
	return list, err
}

func (us userStore) audit(ctx context.Context, tx dao.TxConn, action, subject string) error {
	_, err := tx.ExecContext(ctx, us.s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, ?, ?, '')"),
		us.s.now().Unix(), audit.Actor(ctx), action, subject)
	return err
}

// lockAdmins takes the admins' rows for the rest of the transaction, so two
// changes cannot both see another admin left (R3). SQLite's write lock
// serialises the transactions instead.
func (us userStore) lockAdmins(ctx context.Context, tx dao.TxConn) error {
	if us.s.Engine() != dao.DialectPostgres {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM app_user WHERE role = 'admin' FOR UPDATE")
	if err != nil {
		return err
	}
	return rows.Close()
}

// takeUser takes one user's row for the rest of the transaction, waiting for
// whoever holds it (holdUser). No row is no error here: the caller's read of
// the user says so. SQLite's write lock serialises the transactions instead.
func (us userStore) takeUser(ctx context.Context, tx dao.TxConn, id int64) error {
	if us.s.Engine() != dao.DialectPostgres {
		return nil
	}
	rows, err := tx.QueryContext(ctx, us.s.q("SELECT 1 FROM app_user WHERE id = ? FOR UPDATE"), id)
	if err != nil {
		return err
	}
	return rows.Close()
}

// othersLeft counts the enabled admins other than id.
func (us userStore) othersLeft(ctx context.Context, tx dao.TxConn, id int64) (int, error) {
	rows, err := tx.QueryContext(ctx, us.s.q("SELECT COUNT(*) FROM app_user WHERE role = 'admin' AND disabled_at = 0 AND id <> ?"), id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int
	rows.Next()
	return n, rows.Scan(&n)
}

// ownsNothing refuses to remove a user whose files, documents or mailbox are
// still there. The tables refuse it too, whatever happens between this read
// and the delete; their refusal says nothing an administrator could act on.
// A join to a mailbox is ended first because ending it has work to do at the
// mail server, which a removal of a user must never be left to finish.
func (us userStore) ownsNothing(ctx context.Context, tx dao.TxConn, id int64) error {
	for _, owned := range []struct {
		table, by string
		held      error
	}{{"drive_node", "owner_id", auth.ErrHasDrive}, {"drive_content", "owner_id", auth.ErrHasDrive}, {"site_node", "owner_id", auth.ErrHasDocs},
		{"mail_box", "user_id", auth.ErrHasMailbox}} {
		rows, err := tx.QueryContext(ctx, us.s.q("SELECT 1 FROM "+owned.table+" WHERE "+owned.by+" = ? LIMIT 1"), id)
		if err != nil {
			return err
		}
		found := rows.Next()
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if found {
			return owned.held
		}
	}
	return nil
}

func (us userStore) setSlot(ctx context.Context, tx dao.TxConn, id int64, slot *keyslot.PassphraseSlot) error {
	if _, err := tx.ExecContext(ctx, us.s.q("DELETE FROM keyslot WHERE kind = 'passphrase' AND user_id = ?"), id); err != nil {
		return err
	}
	if slot == nil {
		return nil
	}
	b, err := json.Marshal(slot)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, us.s.q("INSERT INTO keyslot(kind, user_id, slot, created_at) VALUES ('passphrase', ?, ?, ?)"), id, string(b), us.s.now().Unix())
	return err
}

func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (us userStore) AddUser(ctx context.Context, name string, role auth.Role, slot *keyslot.PassphraseSlot, verifier string, mustChange bool) (auth.User, error) {
	if (role == auth.RoleAdmin) != (slot != nil) || (role == auth.RoleAdmin) == (verifier != "") {
		return auth.User{}, errors.New("store: an admin has a slot and no verifier, any other user a verifier and no slot")
	}
	var id int64
	err := us.s.tx(ctx, func(tx dao.TxConn) error {
		rows, err := tx.QueryContext(ctx, us.s.q("INSERT INTO app_user(name, created_at, role, verifier, must_change) VALUES (?, ?, ?, ?, ?) RETURNING id"),
			name, us.s.now().Unix(), string(role), verifier, flag(mustChange))
		if err != nil {
			if errors.Is(us.s.translate(err), dao.ErrDuplicate) {
				return auth.ErrUserExists
			}
			return err
		}
		rows.Next()
		err = rows.Scan(&id)
		_ = rows.Close()
		if err != nil {
			if errors.Is(us.s.translate(err), dao.ErrDuplicate) {
				return auth.ErrUserExists
			}
			return err
		}
		if err := us.setSlot(ctx, tx, id, slot); err != nil {
			return err
		}
		return us.audit(ctx, tx, "auth.user.add", "user "+name+" role "+string(role))
	})
	if err != nil {
		return auth.User{}, err
	}
	return us.UserByID(ctx, id)
}

func (us userStore) SetLogin(ctx context.Context, id int64, role auth.Role, slot *keyslot.PassphraseSlot, verifier string, mustChange bool) error {
	if (role == auth.RoleAdmin) != (slot != nil) || (role == auth.RoleAdmin) == (verifier != "") {
		return errors.New("store: an admin has a slot and no verifier, any other user a verifier and no slot")
	}
	return us.s.tx(ctx, func(tx dao.TxConn) error {
		if err := us.lockAdmins(ctx, tx); err != nil {
			return err
		}
		u, err := us.one(ctx, tx, "WHERE id = ?", id)
		if err != nil {
			return err
		}
		if u.Role == auth.RoleAdmin && role != auth.RoleAdmin {
			if u.Root {
				return auth.ErrRootUser
			}
			if n, err := us.othersLeft(ctx, tx, id); err != nil {
				return err
			} else if n == 0 {
				return auth.ErrLastAdmin
			}
		}
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET role = ?, verifier = ?, must_change = ? WHERE id = ?"),
			string(role), verifier, flag(mustChange), id); err != nil {
			return err
		}
		if err := us.setSlot(ctx, tx, id, slot); err != nil {
			return err
		}
		action := "auth.passphrase"
		if role != u.Role {
			action = "auth.user.role"
		}
		return us.audit(ctx, tx, action, "user "+u.Name+" role "+string(role))
	})
}

func (us userStore) SetDisabled(ctx context.Context, id int64, disabled bool) error {
	return us.s.tx(ctx, func(tx dao.TxConn) error {
		if err := us.lockAdmins(ctx, tx); err != nil {
			return err
		}
		u, err := us.one(ctx, tx, "WHERE id = ?", id)
		if err != nil {
			return err
		}
		at := int64(0)
		if disabled {
			if u.Root {
				return auth.ErrRootUser
			}
			if u.Role == auth.RoleAdmin {
				if n, err := us.othersLeft(ctx, tx, id); err != nil {
					return err
				} else if n == 0 {
					return auth.ErrLastAdmin
				}
			}
			at = us.s.now().Unix()
		}
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET disabled_at = ? WHERE id = ?"), at, id); err != nil {
			return err
		}
		return us.audit(ctx, tx, "auth.user.disable", "user "+u.Name+" disabled "+strconv.FormatBool(disabled))
	})
}

func (us userStore) RemoveUser(ctx context.Context, id int64) error {
	return us.s.tx(ctx, func(tx dao.TxConn) error {
		// The user's own row is taken before anything of the user's is read.
		// A write that needs the user to stay holds that row until it commits
		// (holdUser: a secret of the user's, a join to a mailbox), so the
		// removal waits here for it and then acts on what it wrote: the look at
		// what the user owns finds a join, and the secrets' deletes remove a
		// secret (Store.tx). Taken only at the DELETE, the look would pass
		// before a join committed and the delete would end on the table's own
		// refusal. The admins' rows first, as every change of an admin takes them.
		if err := us.lockAdmins(ctx, tx); err != nil {
			return err
		}
		if err := us.takeUser(ctx, tx, id); err != nil {
			return err
		}
		u, err := us.one(ctx, tx, "WHERE id = ?", id)
		if err != nil {
			return err
		}
		if u.Root {
			return auth.ErrRootUser
		}
		if u.Role == auth.RoleAdmin {
			if n, err := us.othersLeft(ctx, tx, id); err != nil {
				return err
			} else if n == 0 {
				return auth.ErrLastAdmin
			}
		}
		if err := us.ownsNothing(ctx, tx, id); err != nil {
			return err
		}
		for _, stmt := range []string{"DELETE FROM api_token WHERE user_id = ?", "DELETE FROM recovery_code WHERE user_id = ?",
			"DELETE FROM keyslot WHERE user_id = ?", "DELETE FROM app_user WHERE id = ?"} {
			if _, err := tx.ExecContext(ctx, us.s.q(stmt), id); err != nil {
				return err
			}
		}
		for _, name := range auth.UserSecrets(id) {
			if _, err := tx.ExecContext(ctx, us.s.q("DELETE FROM secret WHERE name = ?"), name); err != nil {
				return err
			}
		}
		return us.audit(ctx, tx, "auth.user.remove", "user "+u.Name)
	})
}

func (us userStore) RecordFailure(ctx context.Context, id int64, lockAfter int, lockUntil int64) (int, error) {
	var n int
	err := us.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET fail_count = fail_count + 1 WHERE id = ?"), id); err != nil {
			return err
		}
		u, err := us.one(ctx, tx, "WHERE id = ?", id)
		if err != nil {
			return err
		}
		n = u.FailCount
		if n >= lockAfter && !u.Root {
			if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET locked_until = ?, fail_count = 0 WHERE id = ?"), lockUntil, id); err != nil {
				return err
			}
			return us.audit(ctx, tx, "auth.locked", "user "+u.Name)
		}
		return nil
	})
	return n, err
}

func (us userStore) RecordLogin(ctx context.Context, id int64) error {
	_, err := us.s.conn.ExecContext(ctx, us.s.q("UPDATE app_user SET fail_count = 0, locked_until = 0, last_login_at = ? WHERE id = ?"), us.s.now().Unix(), id)
	return err
}

func (us userStore) ClearLock(ctx context.Context, id int64) error {
	return us.s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET fail_count = 0, locked_until = 0 WHERE id = ?"), id); err != nil {
			return err
		}
		return us.audit(ctx, tx, "auth.user.unlock", "user #"+strconv.FormatInt(id, 10))
	})
}

// factorStands takes the user's row for the rest of the transaction and
// reports whether their second factor is still of generation gen: whoever
// enrols, drops or vouches for it does the same, so it stays so until tx ends.
func (us userStore) factorStands(ctx context.Context, tx dao.TxConn, id, gen int64) (auth.User, bool, error) {
	if err := us.takeUser(ctx, tx, id); err != nil {
		return auth.User{}, false, err
	}
	u, err := us.one(ctx, tx, "WHERE id = ?", id)
	return u, err == nil && u.TOTPGen == gen, err
}

func (us userStore) setRecovery(ctx context.Context, tx dao.TxConn, id int64, hashes [][]byte) error {
	if _, err := tx.ExecContext(ctx, us.s.q("DELETE FROM recovery_code WHERE user_id = ?"), id); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, us.s.q("INSERT INTO recovery_code(user_id, hash) VALUES (?, ?)"), id, h); err != nil {
			return err
		}
	}
	return nil
}

func (us userStore) ConfirmTOTP(ctx context.Context, v *keyslot.Vault, id, gen int64, by string, step int64, seed []byte, recovery [][]byte) (done bool, err error) {
	factor, pending := auth.FactorSecrets(id)
	sealed, err := v.Seal(secretAAD(factor), seed)
	if err != nil {
		return false, err
	}
	err = us.s.tx(ctx, func(tx dao.TxConn) error {
		u, stands, err := us.factorStands(ctx, tx, id, gen)
		if err != nil || !stands || u.TOTP {
			return err
		}
		begun, err := us.s.openSecret(ctx, tx, v, pending)
		defer clear(begun)
		if errors.Is(err, ErrNoSecret) || err == nil && subtle.ConstantTimeCompare(begun, seed) != 1 {
			return nil // another enrolment was begun, or this one was confirmed
		}
		if err != nil {
			return err
		}
		if err := us.s.putSecret(ctx, tx, factor, sealed); err != nil {
			return err
		}
		if err := us.s.dropSecret(ctx, tx, pending); err != nil {
			return err
		}
		if err := us.setRecovery(ctx, tx, id, recovery); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET totp = 1, totp_last_step = ?, totp_by = ?, totp_gen = totp_gen + 1 WHERE id = ?"), step, by, id); err != nil {
			return err
		}
		done = true
		return us.audit(ctx, tx, "auth.totp", "user #"+strconv.FormatInt(id, 10)+" enrolled true by "+by)
	})
	return done && err == nil, err
}

func (us userStore) DropTOTP(ctx context.Context, id, gen int64) (done bool, err error) {
	factor, _ := auth.FactorSecrets(id)
	err = us.s.tx(ctx, func(tx dao.TxConn) error {
		if _, stands, err := us.factorStands(ctx, tx, id, gen); err != nil || !stands {
			return err
		}
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET totp = 0, totp_last_step = 0, totp_by = '', totp_gen = totp_gen + 1 WHERE id = ?"), id); err != nil {
			return err
		}
		if err := us.setRecovery(ctx, tx, id, nil); err != nil {
			return err
		}
		if err := us.s.dropSecret(ctx, tx, factor); err != nil {
			return err
		}
		done = true
		return us.audit(ctx, tx, "auth.totp", "user #"+strconv.FormatInt(id, 10)+" enrolled false")
	})
	return done && err == nil, err
}

func (us userStore) AttestTOTP(ctx context.Context, id, gen int64) (done bool, err error) {
	err = us.s.tx(ctx, func(tx dao.TxConn) error {
		u, stands, err := us.factorStands(ctx, tx, id, gen)
		if err != nil || !stands || !u.TOTP {
			return err
		}
		if _, err := tx.ExecContext(ctx, us.s.q("UPDATE app_user SET totp_by = ?, totp_gen = totp_gen + 1 WHERE id = ?"), auth.TOTPTerminal, id); err != nil {
			return err
		}
		done = true
		return us.audit(ctx, tx, "auth.totp.attest", "user #"+strconv.FormatInt(id, 10))
	})
	return done && err == nil, err
}

func (us userStore) SpendStep(ctx context.Context, id, gen, step int64) (bool, error) {
	res, err := us.s.conn.ExecContext(ctx, us.s.q("UPDATE app_user SET totp_last_step = ? WHERE id = ? AND totp_gen = ? AND totp_last_step < ?"), step, id, gen, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (us userStore) SpendRecovery(ctx context.Context, id int64, hash []byte) (bool, error) {
	res, err := us.s.conn.ExecContext(ctx, us.s.q("DELETE FROM recovery_code WHERE user_id = ? AND hash = ?"), id, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const tokenColumns = "t.id, t.user_id, u.name, t.name, t.hash, t.role, t.created_at, t.expires_at, t.last_used_at, t.revoked_at, COALESCE(t.stack_id, ''), COALESCE(s.name, '')"

func (us userStore) tokens(ctx context.Context, where string, args ...any) ([]auth.Token, error) {
	rows, err := us.s.conn.QueryContext(ctx, us.s.q("SELECT "+tokenColumns+" FROM api_token t JOIN app_user u ON u.id = t.user_id LEFT JOIN service s ON s.id = t.stack_id "+where+" ORDER BY t.id"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []auth.Token{}
	for rows.Next() {
		var t auth.Token
		var role string
		if err := rows.Scan(&t.ID, &t.UserID, &t.Owner, &t.Name, &t.Hash, &role, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt, &t.StackID, &t.Stack); err != nil {
			return nil, err
		}
		t.Role = auth.Role(role)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (us userStore) AddToken(ctx context.Context, t auth.Token) (int64, error) {
	var id int64
	err := us.s.tx(ctx, func(tx dao.TxConn) error {
		// The stack's id is read as the token is written: a stack that is being
		// removed gets no token, and one that is removed takes it along.
		var stack any
		if t.Stack != "" {
			id, err := us.stackID(ctx, tx, t.Stack)
			if err != nil {
				return err
			}
			stack = id
		}
		rows, err := tx.QueryContext(ctx, us.s.q("INSERT INTO api_token(user_id, name, hash, role, created_at, expires_at, stack_id) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id"),
			t.UserID, t.Name, t.Hash, string(t.Role), t.CreatedAt, t.ExpiresAt, stack)
		if err != nil {
			return err
		}
		rows.Next()
		err = rows.Scan(&id)
		_ = rows.Close()
		if err != nil {
			return err
		}
		return us.audit(ctx, tx, "auth.token.create", "token "+t.Name+" #"+strconv.FormatInt(id, 10)+" role "+string(t.Role)+ofStack(t.Stack))
	})
	return id, err
}

func ofStack(name string) string {
	if name == "" {
		return ""
	}
	return " stack " + name
}

// stackID is the id of the stack called name, for a token of it.
func (us userStore) stackID(ctx context.Context, tx dao.TxConn, name string) (string, error) {
	rows, err := tx.QueryContext(ctx, us.s.q("SELECT id FROM service WHERE name = ? AND id IS NOT NULL AND state <> ?"), name, string(services.Removing))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", auth.ErrNoStack
	}
	var id string
	return id, rows.Scan(&id)
}

func (us userStore) Token(ctx context.Context, id int64) (auth.Token, error) {
	list, err := us.tokens(ctx, "WHERE t.id = ?", id)
	if err != nil {
		return auth.Token{}, err
	}
	if len(list) == 0 {
		return auth.Token{}, auth.ErrNoToken
	}
	return list[0], nil
}

func (us userStore) Tokens(ctx context.Context, userID int64) ([]auth.Token, error) {
	if userID == 0 {
		return us.tokens(ctx, "")
	}
	return us.tokens(ctx, "WHERE t.user_id = ?", userID)
}

func (us userStore) RevokeToken(ctx context.Context, id int64) error {
	return us.s.tx(ctx, func(tx dao.TxConn) error {
		res, err := tx.ExecContext(ctx, us.s.q("UPDATE api_token SET revoked_at = ? WHERE id = ? AND revoked_at = 0"), us.s.now().Unix(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return auth.ErrNoToken
		}
		return us.audit(ctx, tx, "auth.token.revoke", "token #"+strconv.FormatInt(id, 10))
	})
}

func (us userStore) TouchToken(ctx context.Context, id, at int64) error {
	_, err := us.s.conn.ExecContext(ctx, us.s.q("UPDATE api_token SET last_used_at = ? WHERE id = ?"), at, id)
	return err
}
