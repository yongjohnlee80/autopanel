package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// Services is the stacks' Store port. It keeps what was applied: a stack's
// definition by its hashes, its units, and where an apply got to. Its writes
// carry no audit entry of their own: every one happens inside a privileged
// verb, which the control socket records before it runs.
func (s *Store) Services() services.Store { return serviceRows{s} }

type serviceRows struct{ s *Store }

const serviceCols = "name, COALESCE(id, ''), (SELECT COUNT(*) FROM api_token t WHERE t.stack_id = service.id AND t.revoked_at = 0), template, state, applied, applied_at, stopped, pending, deploying"

func scanService(rows dao.Rows) (services.Service, error) {
	var v services.Service
	var template, state, applied, stopped, pending, deploying string
	var at int64
	if err := rows.Scan(&v.Name, &v.ID, &v.Tokens, &template, &state, &applied, &at, &stopped, &pending, &deploying); err != nil {
		return v, err
	}
	v.State = services.State(state)
	// A row with a template is one an older AutoPanel deployed from it.
	v.Legacy = template != ""
	if at > 0 {
		v.AppliedAt = time.Unix(at, 0)
	}
	if applied != "" {
		if err := json.Unmarshal([]byte(applied), &v.Applied); err != nil {
			return v, err
		}
	}
	if stopped != "" {
		if err := json.Unmarshal([]byte(stopped), &v.Stopped); err != nil {
			return v, err
		}
	}
	if pending != "" {
		v.Pending = &services.Pending{}
		if err := json.Unmarshal([]byte(pending), v.Pending); err != nil {
			return v, err
		}
	}
	if deploying != "" {
		v.Deploying = &services.Deploy{}
		if err := json.Unmarshal([]byte(deploying), v.Deploying); err != nil {
			return v, err
		}
	}
	return v, nil
}

// All reads every stack, by name. Stacks number in the tens.
func (r serviceRows) All(ctx context.Context) ([]services.Service, error) {
	rows, err := r.s.conn.QueryContext(ctx, "SELECT "+serviceCols+" FROM service ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []services.Service{}
	for rows.Next() {
		v, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r serviceRows) Get(ctx context.Context, name string) (services.Service, error) {
	rows, err := r.s.conn.QueryContext(ctx, r.s.q("SELECT "+serviceCols+" FROM service WHERE name = ?"), name)
	if err != nil {
		return services.Service{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return services.Service{}, err
		}
		return services.Service{}, services.ErrNotFound
	}
	return scanService(rows)
}

// Accept records an accepted plan in one transaction: the stack's row when
// it is new, in the state deploying; where its definition was imported from,
// when it was; and the plan. template and options are an older AutoPanel's
// columns: a stack leaves them empty.
func (r serviceRows) Accept(ctx context.Context, name string, isNew bool, src *services.Source, p services.Pending) error {
	plan, err := json.Marshal(p)
	if err != nil {
		return err
	}
	id, err := boxID()
	if err != nil {
		return err
	}
	now := r.s.now().Unix()
	return r.s.tx(ctx, func(tx dao.TxConn) error {
		if src != nil {
			_, err := tx.ExecContext(ctx, r.s.q("INSERT INTO stack_source(name, path, imported_at, sha256) VALUES (?, ?, ?, ?) "+
				"ON CONFLICT (name) DO UPDATE SET path = excluded.path, imported_at = excluded.imported_at, sha256 = excluded.sha256"),
				name, src.Path, src.ImportedAt.Unix(), src.SHA256)
			if err != nil {
				return err
			}
		}
		if isNew {
			_, err := tx.ExecContext(ctx, r.s.q("INSERT INTO service(name, id, template, options, state, created_at, updated_at) VALUES (?, ?, '', '{}', ?, ?, ?)"),
				name, id, string(services.Deploying), now, now)
			if err != nil && errors.Is(r.s.translate(err), dao.ErrDuplicate) {
				return services.ErrDuplicate
			} else if err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, r.s.q("UPDATE service SET pending = ?, updated_at = ? WHERE name = ?"), string(plan), now, name)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return services.ErrNotFound
		}
		return nil
	})
}

// changed runs an UPDATE or DELETE of one stack, and answers
// services.ErrNotFound when the store holds none of that name.
func (r serviceRows) changed(ctx context.Context, stmt string, args ...any) error {
	res, err := r.s.conn.ExecContext(ctx, r.s.q(stmt), args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return services.ErrNotFound
	}
	return nil
}

func (r serviceRows) SetState(ctx context.Context, name string, state services.State) error {
	return r.changed(ctx, "UPDATE service SET state = ?, updated_at = ? WHERE name = ?", string(state), r.s.now().Unix(), name)
}

func (r serviceRows) SetPending(ctx context.Context, name string, p services.Pending) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return r.changed(ctx, "UPDATE service SET pending = ?, updated_at = ? WHERE name = ?", string(b), r.s.now().Unix(), name)
}

// SetApplied records what an apply left. The pending plan goes with the same
// statement: a stack is never both applied and pending the same apply.
func (r serviceRows) SetApplied(ctx context.Context, name string, a services.Applied) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	now := r.s.now().Unix()
	return r.changed(ctx, "UPDATE service SET applied = ?, applied_at = ?, pending = '', state = ?, updated_at = ? WHERE name = ?",
		string(b), now, string(services.Deployed), now, name)
}

func (r serviceRows) SetStopped(ctx context.Context, name string, stopped []string) error {
	if stopped == nil {
		stopped = []string{}
	}
	b, err := json.Marshal(stopped)
	if err != nil {
		return err
	}
	return r.changed(ctx, "UPDATE service SET stopped = ?, updated_at = ? WHERE name = ?", string(b), r.s.now().Unix(), name)
}

func (r serviceRows) Remove(ctx context.Context, name string) error {
	return r.changed(ctx, "DELETE FROM service WHERE name = ?", name)
}

// Source is where a stack's definition was imported from.
func (r serviceRows) Source(ctx context.Context, name string) (services.Source, bool, error) {
	rows, err := r.s.conn.QueryContext(ctx, r.s.q("SELECT path, imported_at, sha256 FROM stack_source WHERE name = ?"), name)
	if err != nil {
		return services.Source{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return services.Source{}, false, rows.Err()
	}
	var src services.Source
	var at int64
	if err := rows.Scan(&src.Path, &at, &src.SHA256); err != nil {
		return services.Source{}, false, err
	}
	src.ImportedAt = time.Unix(at, 0)
	return src, true, nil
}

// deploying runs an UPDATE of the row of one stack's one deploy, and answers
// services.ErrNotThisDeploy when there is none such.
func (r serviceRows) deploying(ctx context.Context, stmt string, args ...any) error {
	res, err := r.s.conn.ExecContext(ctx, r.s.q(stmt), args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return services.ErrNotThisDeploy
	}
	return nil
}

func (r serviceRows) AdmitDeploy(ctx context.Context, stackID string, d services.Deploy) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return r.deploying(ctx, "UPDATE service SET deploying = ?, updated_at = ? WHERE id = ? AND id <> '' AND deploying = '' AND pending = '' AND state = ?",
		string(b), r.s.now().Unix(), stackID, string(services.Deployed))
}

// theDeploy holds a write to the deploy it names. Its id is random and is
// written first in the record, so the record's beginning names it.
const theDeploy = " WHERE id = ? AND id <> '' AND substr(deploying, 1, ?) = ?"

func ofDeploy(id string) (int, string) {
	head := `{"id":"` + id + `",`
	return len(head), head
}

func (r serviceRows) PlanDeploy(ctx context.Context, stackID string, d services.Deploy) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	n, head := ofDeploy(d.ID)
	return r.deploying(ctx, "UPDATE service SET deploying = ?, updated_at = ?"+theDeploy, string(b), r.s.now().Unix(), stackID, n, head)
}

func (r serviceRows) FailDeploy(ctx context.Context, stackID string, d services.Deploy) error {
	return r.PlanDeploy(ctx, stackID, d)
}

func (r serviceRows) EndDeploy(ctx context.Context, stackID, deployID string, a services.Applied) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	n, head := ofDeploy(deployID)
	return r.deploying(ctx, "UPDATE service SET applied = ?, deploying = '', updated_at = ?"+theDeploy, string(b), r.s.now().Unix(), stackID, n, head)
}

func (r serviceRows) Deploying(ctx context.Context) ([]services.Service, error) {
	all, err := r.All(ctx)
	if err != nil {
		return nil, err
	}
	out := []services.Service{}
	for _, v := range all {
		if v.Deploying != nil && v.State != services.Removing {
			out = append(out, v)
		}
	}
	return out, nil
}
