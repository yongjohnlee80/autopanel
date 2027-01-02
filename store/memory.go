package store

import (
	"context"
	"strconv"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/memory"
)

// Memory is the memory history's Store on the store.
func (s *Store) Memory() memory.Store { return memories{s} }

type memories struct{ s *Store }

// The settings the history's two places are kept under.
const (
	memoryRound  = "memory.round"  // when the last round was
	memoryCursor = "memory.cursor" // where the journal was read to
	memoryRead   = "memory.read"   // when it was
)

// queryAll reads every row of stmt with scan.
func queryAll[T any](ctx context.Context, s *Store, scan func(dao.Rows) (T, error), stmt string, args ...any) ([]T, error) {
	rows, err := s.conn.QueryContext(ctx, s.q(stmt), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (m memories) Bases(ctx context.Context) ([]memory.Base, int64, error) {
	at, _, err := m.s.Setting(ctx, memoryRound)
	if err != nil {
		return nil, 0, err
	}
	last, _ := strconv.ParseInt(at, 10, 64) // unreadable: there was no round
	bases, err := queryAll(ctx, m.s, func(r dao.Rows) (b memory.Base, err error) {
		var cgroup string
		if err = r.Scan(&b.Component, &b.Boot, &cgroup, &b.Invocation, &b.Began, &b.At, &b.Peak, &b.Killed, &b.Held, &b.Ceiling, &b.High); err == nil {
			b.Cgroup, err = strconv.ParseUint(cgroup, 10, 64)
		}
		return b, err
	}, "SELECT component, boot, cgroup, invocation, began, at, peak, killed, held, ceiling, high FROM memory_base")
	return bases, last, err
}

func (m memories) Round(ctx context.Context, at int64, rows []memory.Reading, late []memory.Late, bases []memory.Base) error {
	s := m.s
	return s.tx(ctx, func(tx dao.TxConn) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO memory_hour(component, hour, peak, sampled, working, swap, killed, held) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (component, hour) DO UPDATE SET
	peak = CASE WHEN excluded.peak > memory_hour.peak THEN excluded.peak ELSE memory_hour.peak END,
	sampled = CASE WHEN excluded.sampled > memory_hour.sampled THEN excluded.sampled ELSE memory_hour.sampled END,
	working = CASE WHEN excluded.working > memory_hour.working THEN excluded.working ELSE memory_hour.working END,
	swap = CASE WHEN excluded.swap > memory_hour.swap THEN excluded.swap ELSE memory_hour.swap END,
	killed = memory_hour.killed + excluded.killed, held = memory_hour.held + excluded.held`),
				r.Component, r.Hour, r.Peak, flag(r.Sampled), r.Working, r.Swap, r.Killed, r.Held); err != nil {
				return err
			}
		}
		for _, l := range late {
			if _, err := tx.ExecContext(ctx, s.q("INSERT INTO memory_late(component, since, until, killed, held) VALUES (?, ?, ?, ?, ?)"),
				l.Component, l.Since, l.Until, l.Killed, l.Held); err != nil {
				return err
			}
		}
		for _, b := range bases {
			if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO memory_base(component, boot, cgroup, invocation, began, at, peak, killed, held, ceiling, high) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (component) DO UPDATE SET boot = excluded.boot, cgroup = excluded.cgroup, invocation = excluded.invocation, began = excluded.began,
	at = excluded.at, peak = excluded.peak, killed = excluded.killed, held = excluded.held, ceiling = excluded.ceiling, high = excluded.high`),
				b.Component, b.Boot, strconv.FormatUint(b.Cgroup, 10), b.Invocation, b.Began, b.At, b.Peak, b.Killed, b.Held, b.Ceiling, b.High); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, s.q(keepSetting), memoryRound, strconv.FormatInt(at, 10), s.now().Unix())
		return err
	})
}

func (m memories) Cursor(ctx context.Context) (string, int64, error) {
	c, _, err := m.s.Setting(ctx, memoryCursor)
	if err != nil {
		return "", 0, err
	}
	at, _, err := m.s.Setting(ctx, memoryRead)
	read, _ := strconv.ParseInt(at, 10, 64) // unreadable: it never was
	return c, read, err
}

func (m memories) Journal(ctx context.Context, at int64, f memory.Found) error {
	s := m.s
	return s.tx(ctx, func(tx dao.TxConn) error {
		for _, k := range f.Kills {
			// Asked before this one is there: is it its component's first in the
			// hour? One that is killed at each start makes hundreds.
			n, err := counted(ctx, s, tx, "SELECT count(*) FROM memory_kill WHERE component = ? AND at >= ? AND at < ?",
				k.Component, k.At-k.At%3600, k.At-k.At%3600+3600)
			if err != nil {
				return err
			}
			if n >= memory.Most {
				continue
			}
			res, err := tx.ExecContext(ctx, s.q("INSERT INTO memory_kill(entry, component, invocation, at) VALUES (?, ?, ?, ?) ON CONFLICT (entry) DO NOTHING"),
				k.Entry, k.Component, k.Invocation, k.At)
			if err != nil {
				return err
			}
			if added, err := res.RowsAffected(); err != nil {
				return err
			} else if added == 0 || n > 0 {
				continue
			}
			ceiling, err := counted(ctx, s, tx, "SELECT ceiling FROM memory_base WHERE component = ?", k.Component) // 0: none, or no round read it
			if err != nil {
				return err
			}
			detail := ""
			if ceiling > 0 {
				detail = "ceiling " + strconv.FormatInt(ceiling>>20, 10) + " MiB"
			}
			subject := k.Component
			if stack, service, _, ok := memory.Parts(k.Component); ok {
				subject = "stack " + stack + ", service " + service
			}
			if _, err := tx.ExecContext(ctx, s.q("INSERT INTO audit(at, actor, action, subject, detail) VALUES (?, ?, 'sys.memory.killed', ?, ?)"),
				k.At, audit.Actor(ctx), subject, detail); err != nil {
				return err
			}
		}
		for _, e := range f.Ends {
			// Those for memory are counted by themselves: none is left out for
			// the many that end as they should.
			of := "<>"
			if e.Result == memory.ForMemory {
				of = "="
			}
			n, err := counted(ctx, s, tx, "SELECT count(*) FROM memory_end WHERE component = ? AND ended >= ? AND ended < ? AND result "+of+" ?",
				e.Component, e.End-e.End%3600, e.End-e.End%3600+3600, memory.ForMemory)
			if err != nil {
				return err
			}
			if n >= memory.Most {
				continue
			}
			if _, err := tx.ExecContext(ctx, s.q("INSERT INTO memory_end(invocation, component, began, ended, result) VALUES (?, ?, ?, ?, ?) ON CONFLICT (invocation) DO NOTHING"),
				e.Invocation, e.Component, e.Began, e.End, e.Result); err != nil {
				return err
			}
		}
		if g := f.Gap; g != nil {
			if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO memory_gap(since, until) VALUES (?, ?)
ON CONFLICT (since) DO UPDATE SET until = CASE WHEN excluded.until > memory_gap.until THEN excluded.until ELSE memory_gap.until END`), g.Since, g.Until); err != nil {
				return err
			}
		}
		for _, kv := range [][2]string{{memoryCursor, f.Cursor}, {memoryRead, strconv.FormatInt(at, 10)}} {
			if _, err := tx.ExecContext(ctx, s.q(keepSetting), kv[0], kv[1], s.now().Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func counted(ctx context.Context, s *Store, tx dao.TxConn, stmt string, args ...any) (n int64, err error) {
	rows, err := tx.QueryContext(ctx, s.q(stmt), args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if rows.Next() {
		err = rows.Scan(&n)
	}
	if err != nil {
		return 0, err
	}
	return n, rows.Err()
}

func (m memories) History(ctx context.Context, component string, since int64) (h memory.History, err error) {
	s, of, args := m.s, "", []any{since}
	if component != "" {
		of, args = " AND component = ?", []any{since, component}
	}
	if h.Hours, err = queryAll(ctx, s, func(r dao.Rows) (v memory.Reading, err error) {
		var sampled int
		err = r.Scan(&v.Component, &v.Hour, &v.Peak, &sampled, &v.Working, &v.Swap, &v.Killed, &v.Held)
		v.Sampled = sampled != 0
		return v, err
	}, "SELECT component, hour, peak, sampled, working, swap, killed, held FROM memory_hour WHERE hour >= ?"+of+" ORDER BY hour, component", args...); err != nil {
		return h, err
	}
	if h.Late, err = queryAll(ctx, s, func(r dao.Rows) (v memory.Late, err error) {
		err = r.Scan(&v.Component, &v.Since, &v.Until, &v.Killed, &v.Held)
		return v, err
	}, "SELECT component, since, until, killed, held FROM memory_late WHERE until >= ?"+of+" ORDER BY since, component", args...); err != nil {
		return h, err
	}
	if h.Kills, err = queryAll(ctx, s, func(r dao.Rows) (v memory.Kill, err error) {
		err = r.Scan(&v.Component, &v.Invocation, &v.At, &v.Entry)
		return v, err
	}, "SELECT component, invocation, at, entry FROM memory_kill WHERE at >= ?"+of+" ORDER BY at, entry", args...); err != nil {
		return h, err
	}
	if h.Ends, err = queryAll(ctx, s, func(r dao.Rows) (v memory.Ended, err error) {
		err = r.Scan(&v.Component, &v.Invocation, &v.Began, &v.End, &v.Result)
		return v, err
	}, "SELECT component, invocation, began, ended, result FROM memory_end WHERE ended >= ?"+of+" ORDER BY ended, invocation", args...); err != nil {
		return h, err
	}
	h.Gaps, err = queryAll(ctx, s, func(r dao.Rows) (v memory.Gap, err error) {
		err = r.Scan(&v.Since, &v.Until)
		return v, err
	}, "SELECT since, until FROM memory_gap WHERE until >= ? ORDER BY since", since)
	return h, err
}

func (m memories) Prune(ctx context.Context, before int64) error {
	return m.s.tx(ctx, func(tx dao.TxConn) error {
		for _, stmt := range []string{
			"DELETE FROM memory_hour WHERE hour < ?", "DELETE FROM memory_late WHERE until < ?", "DELETE FROM memory_base WHERE at < ?",
			"DELETE FROM memory_kill WHERE at < ?", "DELETE FROM memory_end WHERE ended < ?", "DELETE FROM memory_gap WHERE until < ?",
		} {
			if _, err := tx.ExecContext(ctx, m.s.q(stmt), before); err != nil {
				return err
			}
		}
		return nil
	})
}
