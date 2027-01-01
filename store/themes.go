package store

import (
	"context"
	"fmt"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/site"
)

// THE OWNER'S THEMES. Whoever puts a theme, removes it, or names it for a site
// takes the theme's row first, and a site's row after it. So of two at the
// same moment one waits for the other and then sees what it did: a site never
// names a theme that is gone, and a theme put again leaves no site of its
// without a build owed to it.

// holdTheme has the theme stay as it is until the transaction ends.
func (ss sites) holdTheme(ctx context.Context, tx dao.TxConn, name string) error {
	q := "SELECT 1 FROM site_theme WHERE name = ?"
	if ss.s.Engine() == dao.DialectPostgres { // SQLite has one writer at a time
		q += " FOR SHARE"
	}
	return ss.found(ctx, tx, q, name)
}

// found is nil when q answers a row, else ErrNoTheme.
func (ss sites) found(ctx context.Context, tx dao.TxConn, q string, args ...any) error {
	rows, err := tx.QueryContext(ctx, ss.s.q(q), args...)
	if err != nil {
		return err
	}
	ok := rows.Next()
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !ok {
		return site.ErrNoTheme
	}
	return nil
}

// useTheme records which of them the site names; "" for none.
func (ss sites) useTheme(ctx context.Context, tx dao.TxConn, id int64, theme string) error {
	if theme == "" {
		_, err := tx.ExecContext(ctx, ss.s.q("DELETE FROM site_theme_use WHERE site_id = ?"), id)
		return err
	}
	_, err := tx.ExecContext(ctx, ss.s.q("INSERT INTO site_theme_use(site_id, theme) VALUES (?, ?) ON CONFLICT (site_id) DO UPDATE SET theme = excluded.theme"), id, theme)
	return err
}

func (ss sites) PutTheme(ctx context.Context, t site.Theme, files []site.ThemeFile) (out site.Theme, owed []int64, err error) {
	t.At = ss.s.now().Unix()
	err = ss.s.tx(ctx, func(tx dao.TxConn) error {
		owed = nil
		if _, err := tx.ExecContext(ctx, ss.s.q("INSERT INTO site_theme(name, sha256, at) VALUES (?, ?, ?) ON CONFLICT (name) DO UPDATE SET sha256 = excluded.sha256, at = excluded.at"), t.Name, t.SHA256, t.At); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, ss.s.q("DELETE FROM site_theme_file WHERE theme = ?"), t.Name); err != nil {
			return err
		}
		for _, f := range files {
			data := f.Data
			if data == nil { // an empty file, not a missing one
				data = []byte{}
			}
			if _, err := tx.ExecContext(ctx, ss.s.q("INSERT INTO site_theme_file(theme, path, data) VALUES (?, ?, ?)"), t.Name, f.Path, data); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, ss.s.q(askBuild+" WHERE id IN (SELECT site_id FROM site_theme_use WHERE theme = ?) RETURNING id"), t.Name)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			owed = append(owed, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if t.Sites, err = ss.themeSites(ctx, tx, t.Name); err != nil {
			return err
		}
		return ss.audit(ctx, tx, "site.theme.put", "theme "+t.Name, fmt.Sprintf("%d files, %d bytes; %d site(s) to build", t.Files, t.Bytes, len(owed)))
	})
	return t, owed, err
}

// themeSites are the hosts whose configuration names the theme.
func (ss sites) themeSites(ctx context.Context, q querier, name string) ([]string, error) {
	rows, err := q.QueryContext(ctx, ss.s.q("SELECT s.host FROM site_theme_use u JOIN site s ON s.id = u.site_id WHERE u.theme = ? ORDER BY s.host"), name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		out = append(out, host)
	}
	return out, rows.Err()
}

func (ss sites) Themes(ctx context.Context) ([]site.Theme, error) {
	rows, err := ss.s.conn.QueryContext(ctx, `SELECT t.name, t.sha256, t.at, COUNT(f.path), COALESCE(SUM(LENGTH(f.data)), 0)
		FROM site_theme t LEFT JOIN site_theme_file f ON f.theme = t.name GROUP BY t.name, t.sha256, t.at ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	out := []site.Theme{}
	for rows.Next() {
		var t site.Theme
		if err := rows.Scan(&t.Name, &t.SHA256, &t.At, &t.Files, &t.Bytes); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Sites, err = ss.themeSites(ctx, ss.s.conn, out[i].Name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ThemeFiles reads the digest and the files as one: a theme put between the
// two reads would answer the one's digest with the other's files.
func (ss sites) ThemeFiles(ctx context.Context, name string) (sha string, files []site.ThemeFile, err error) {
	rows, err := ss.s.conn.QueryContext(ctx, ss.s.q("SELECT t.sha256, f.path, f.data FROM site_theme t JOIN site_theme_file f ON f.theme = t.name WHERE t.name = ? ORDER BY f.path"), name)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f site.ThemeFile
		if err := rows.Scan(&sha, &f.Path, &f.Data); err != nil {
			return "", nil, err
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(files) == 0 {
		return "", nil, site.ErrNoTheme
	}
	return sha, files, nil
}

func (ss sites) RemoveTheme(ctx context.Context, name string) error {
	return ss.s.tx(ctx, func(tx dao.TxConn) error {
		q := "SELECT 1 FROM site_theme WHERE name = ?"
		if ss.s.Engine() == dao.DialectPostgres {
			q += " FOR UPDATE"
		}
		if err := ss.found(ctx, tx, q, name); err != nil {
			return err
		}
		used, err := ss.themeSites(ctx, tx, name)
		if err != nil {
			return err
		}
		if len(used) > 0 {
			return site.ThemeUsed(used)
		}
		if _, err := tx.ExecContext(ctx, ss.s.q("DELETE FROM site_theme WHERE name = ?"), name); err != nil {
			return err
		}
		return ss.audit(ctx, tx, "site.theme.remove", "theme "+name, "")
	})
}
