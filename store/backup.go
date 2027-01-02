package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

// Backups is the backups' rows on the store.
func (s *Store) Backups() backup.Rows { return backups{s} }

type backups struct{ s *Store }

// keptRuns is how long a run's rows are kept, in seconds: longer than any copy
// by the rule there is for copies.
const keptRuns = 400 * 24 * 3600

func (b backups) AddRun(ctx context.Context, r backup.Run) error {
	_, err := b.s.conn.ExecContext(ctx, b.s.q("INSERT INTO backup_run(id, stack, began, ended, outcome, why) VALUES (?, ?, ?, ?, ?, ?)"), r.ID, r.Stack, r.Began, r.Ended, r.Outcome, r.Why)
	return err
}

func (b backups) EndRun(ctx context.Context, r backup.Run) error {
	s := b.s
	return s.tx(ctx, func(tx dao.TxConn) error {
		if _, err := tx.ExecContext(ctx, s.q("UPDATE backup_run SET ended = ?, outcome = ?, why = ? WHERE id = ?"), r.Ended, r.Outcome, r.Why, r.ID); err != nil {
			return err
		}
		// One that still tells of a service that is down is kept until it is up.
		_, err := tx.ExecContext(ctx, s.q(`DELETE FROM backup_run WHERE began < ? AND ended > 0
AND NOT EXISTS (SELECT 1 FROM backup_part p WHERE p.run = backup_run.id AND `+stillDown+")"), r.Ended-keptRuns)
		return err
	})
}

func (b backups) PutPart(ctx context.Context, p backup.Part) error {
	_, err := b.s.conn.ExecContext(ctx, b.s.q(`INSERT INTO backup_part(run, stack, ran, was, left_why, started, outcome, why, snapshot, at, bytes, files, down, without) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (run, stack) DO UPDATE SET ran = excluded.ran, was = excluded.was, left_why = excluded.left_why, started = excluded.started, outcome = excluded.outcome, why = excluded.why,
	snapshot = excluded.snapshot, at = excluded.at, bytes = excluded.bytes, files = excluded.files, down = excluded.down, without = excluded.without`),
		p.Run, p.Stack, strings.Join(p.Ran, " "), strings.Join(p.Was, " "), p.Left, flag(p.Started), p.Outcome, p.Why, p.Snapshot, p.At, p.Bytes, p.Files, p.Down, p.Without)
	return err
}

func (b backups) Open(ctx context.Context) (runs []backup.Run, parts []backup.Part, err error) {
	if runs, err = queryAll(ctx, b.s, scanRun, runColumns+" WHERE ended = 0 ORDER BY began, id"); err != nil {
		return nil, nil, err
	}
	parts, err = queryAll(ctx, b.s, scanPart, partColumns+" p WHERE outcome = '' OR "+stillDown+" ORDER BY (SELECT began FROM backup_run r WHERE r.id = p.run) DESC, run DESC, stack")
	return runs, parts, err
}

func (b backups) Last(ctx context.Context, n int, nights bool) ([]backup.Told, error) {
	runs, err := queryAll(ctx, b.s, scanRun, runColumns+" WHERE ? = 0 OR stack = '' ORDER BY began DESC, id DESC LIMIT ?", flag(nights), n)
	if err != nil {
		return nil, err
	}
	out := make([]backup.Told, len(runs))
	for i, r := range runs {
		out[i].Run = r
		if out[i].Parts, err = queryAll(ctx, b.s, scanPart, partColumns+" WHERE run = ? ORDER BY stack", r.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// stillDown is a part p whose services were stopped and not seen up again, and
// whose stack no later run stopped: that one's row says what is to be up.
const stillDown = `p.ran <> '' AND p.started = 0 AND NOT EXISTS (SELECT 1 FROM backup_part q JOIN backup_run s ON s.id = q.run
WHERE q.stack = p.stack AND q.ran <> '' AND s.began > (SELECT began FROM backup_run r WHERE r.id = p.run))`

const (
	runColumns  = "SELECT id, stack, began, ended, outcome, why FROM backup_run"
	partColumns = "SELECT run, stack, ran, was, left_why, started, outcome, why, snapshot, at, bytes, files, down, without FROM backup_part"
)

func scanRun(rows dao.Rows) (r backup.Run, err error) {
	err = rows.Scan(&r.ID, &r.Stack, &r.Began, &r.Ended, &r.Outcome, &r.Why)
	return r, err
}

func scanPart(rows dao.Rows) (p backup.Part, err error) {
	var ran, was string
	var started int64
	err = rows.Scan(&p.Run, &p.Stack, &ran, &was, &p.Left, &started, &p.Outcome, &p.Why, &p.Snapshot, &p.At, &p.Bytes, &p.Files, &p.Down, &p.Without)
	if ran != "" {
		p.Ran = strings.Split(ran, " ")
	}
	if was != "" {
		p.Was = strings.Split(was, " ")
	}
	p.Started = started != 0
	return p, err
}

func (b backups) PutRestore(ctx context.Context, r backup.Restore) error {
	paths, err := json.Marshal(r.Paths)
	if err != nil {
		return err
	}
	_, err = b.s.conn.ExecContext(ctx, b.s.q(`INSERT INTO backup_restore(id, stack, stack_id, snapshot, files, began, ended, outcome, why, down, ran, was, on_stuck, stopped, up, paths, kept) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET ended = excluded.ended, outcome = excluded.outcome, why = excluded.why, down = excluded.down, ran = excluded.ran, was = excluded.was,
	on_stuck = excluded.on_stuck, stopped = excluded.stopped, up = excluded.up, paths = excluded.paths, kept = excluded.kept`),
		r.ID, r.Stack, r.StackID, r.Snapshot, r.Files, r.Began, r.Ended, r.Outcome, r.Why, r.Down, strings.Join(r.Ran, " "), strings.Join(r.Was, " "), flag(r.OnStuck), flag(r.Stopped), flag(r.Up), string(paths), flag(r.Kept))
	return err
}

func (b backups) OpenRestores(ctx context.Context) ([]backup.Restore, error) {
	return queryAll(ctx, b.s, scanRestore, restoreColumns+" WHERE ended = 0 ORDER BY began, id")
}

func (b backups) Restores(ctx context.Context, n int) ([]backup.Restore, error) {
	return queryAll(ctx, b.s, scanRestore, restoreColumns+" ORDER BY began DESC, id DESC LIMIT ?", n)
}

func (b backups) RestoresOf(ctx context.Context, stackID string) ([]backup.Restore, error) {
	return queryAll(ctx, b.s, scanRestore, restoreColumns+" WHERE stack_id = ? ORDER BY began DESC, id DESC", stackID)
}

const restoreColumns = "SELECT id, stack, stack_id, snapshot, files, began, ended, outcome, why, down, ran, was, on_stuck, stopped, up, paths, kept FROM backup_restore"

func scanRestore(rows dao.Rows) (r backup.Restore, err error) {
	var ran, was, paths string
	var onStuck, stopped, up, kept int64
	if err := rows.Scan(&r.ID, &r.Stack, &r.StackID, &r.Snapshot, &r.Files, &r.Began, &r.Ended, &r.Outcome, &r.Why, &r.Down, &ran, &was, &onStuck, &stopped, &up, &paths, &kept); err != nil {
		return r, err
	}
	if ran != "" {
		r.Ran = strings.Split(ran, " ")
	}
	if was != "" {
		r.Was = strings.Split(was, " ")
	}
	r.OnStuck, r.Stopped, r.Up, r.Kept = onStuck != 0, stopped != 0, up != 0, kept != 0
	return r, json.Unmarshal([]byte(paths), &r.Paths)
}
