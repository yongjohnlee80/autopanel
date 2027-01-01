package store

import (
	"context"
	"errors"
	"testing"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/site"
)

func putTheme(ctx context.Context, ss site.Store, sha string) (site.Theme, []int64, error) {
	return ss.PutTheme(ctx, site.Theme{Name: "mine", Files: 1, Bytes: 3, SHA256: sha}, []site.ThemeFile{{Path: "layouts/Home.astro", Data: []byte(sha)}})
}

// TestAThemeIsKeptAndReplacedWhole, on both engines: its files are those last
// put, a site that is removed no longer uses it, and an empty file is a file.
func TestAThemeIsKeptAndReplacedWhole(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx, ss := context.Background(), s.Sites()
			blog, err := ss.AddSite(ctx, site.Site{Host: "themed.example.com", CreatedAt: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := ss.PutTheme(ctx, site.Theme{Name: "mine", SHA256: "a"}, []site.ThemeFile{{Path: "layouts/Home.astro", Data: []byte("one")}, {Path: "styles/gone.css", Data: []byte("x")}}); err != nil {
				t.Fatal(err)
			}
			if _, err := ss.SetSite(ctx, blog, `{"title":"T","theme":"mine"}`, "", "mine"); err != nil {
				t.Fatal(err)
			}
			got, owed, err := ss.PutTheme(ctx, site.Theme{Name: "mine", SHA256: "b"}, []site.ThemeFile{{Path: "layouts/Home.astro", Data: []byte("two")}, {Path: "styles/empty.css"}})
			if err != nil || len(owed) != 1 || owed[0] != blog.ID || len(got.Sites) != 1 {
				t.Fatalf("put again: %+v, %v, %v", got, owed, err)
			}
			sha, files, err := ss.ThemeFiles(ctx, "mine")
			if err != nil || sha != "b" || len(files) != 2 || string(files[0].Data) != "two" || files[1].Path != "styles/empty.css" || len(files[1].Data) != 0 {
				t.Fatalf("read back: %s, %+v, %v", sha, files, err)
			}
			if err := ss.RemoveTheme(ctx, "mine"); !errors.Is(err, site.ErrThemeUsed) {
				t.Fatalf("one in use: %v", err)
			}
			if err := ss.RemoveSite(ctx, blog.ID); err != nil {
				t.Fatal(err)
			}
			if err := ss.RemoveTheme(ctx, "mine"); err != nil {
				t.Fatalf("its site is gone: %v", err)
			}
			if _, _, err := ss.ThemeFiles(ctx, "mine"); !errors.Is(err, site.ErrNoTheme) {
				t.Fatalf("after it: %v", err)
			}
		})
	}
}

// TestASettingMeetsAThemesChange: a site is being given a theme, and the theme is
// removed or put again at that moment. The one that comes second waits for the
// first, and then sees what it did. PostgreSQL only: SQLite has one writer.
func TestASettingMeetsAThemesChange(t *testing.T) {
	s, ok := engines(t)[dao.DialectPostgres]
	if !ok {
		t.Skip("PostgreSQL only: set AUTOPANEL_TEST_POSTGRES_DSN")
	}
	ctx, ss := context.Background(), s.Sites()
	// setting begins to give the site the theme, and is held, by its site's row, when it has the theme's.
	setting := func(t *testing.T, host string) (id int64, release func() error) {
		v, err := ss.AddSite(ctx, site.Site{Host: host, CreatedAt: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := putTheme(ctx, ss, "one"); err != nil {
			t.Fatal(err)
		}
		held, err := s.conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := held.ExecContext(ctx, "SELECT 1 FROM site WHERE id = $1 FOR UPDATE", v.ID); err != nil {
			t.Fatal(err)
		}
		set := make(chan error, 1)
		go func() {
			_, err := ss.SetSite(ctx, v, `{"title":"T","theme":"mine"}`, "", "mine")
			set <- err
		}()
		waitsForALock(t, s, "UPDATE site SET config")
		return v.ID, func() error { return errors.Join(held.Rollback(), <-set) }
	}
	t.Run("removed", func(t *testing.T) {
		id, release := setting(t, "removed.example.com")
		removed := make(chan error, 1)
		go func() { removed <- ss.RemoveTheme(ctx, "mine") }()
		waitsForALock(t, s, "SELECT 1 FROM site_theme")
		if err := release(); err != nil {
			t.Fatal(err)
		}
		if err := <-removed; !errors.Is(err, site.ErrThemeUsed) {
			t.Errorf("the removal, after the setting: %v", err)
		}
		if err := ss.RemoveSite(ctx, id); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("put again", func(t *testing.T) {
		id, release := setting(t, "again.example.com")
		type answer struct {
			owed []int64
			err  error
		}
		put := make(chan answer, 1)
		go func() { _, owed, err := putTheme(ctx, ss, "two"); put <- answer{owed, err} }()
		waitsForALock(t, s, "INSERT INTO site_theme")
		if err := release(); err != nil {
			t.Fatal(err)
		}
		if a := <-put; a.err != nil || len(a.owed) != 1 || a.owed[0] != id {
			t.Errorf("the site that was being given it is owed no build: %+v", a)
		}
		if err := ss.RemoveSite(ctx, id); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the removal first", func(t *testing.T) {
		v, err := ss.AddSite(ctx, site.Site{Host: "late.example.com", CreatedAt: 1})
		if err != nil {
			t.Fatal(err)
		}
		removal, err := s.conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := removal.ExecContext(ctx, "DELETE FROM site_theme WHERE name = 'mine'"); err != nil {
			t.Fatal(err)
		}
		set := make(chan error, 1)
		go func() {
			_, err := ss.SetSite(ctx, v, `{"title":"T","theme":"mine"}`, "", "mine")
			set <- err
		}()
		waitsForALock(t, s, "SELECT 1 FROM site_theme")
		if err := removal.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-set; !errors.Is(err, site.ErrNoTheme) {
			t.Errorf("the setting, after the removal: %v", err)
		}
		if got, err := ss.SiteByID(ctx, v.ID); err != nil || got.Config == `{"title":"T","theme":"mine"}` {
			t.Errorf("the site names a theme that is gone: %+v, %v", got, err)
		}
	})
}

// TestABuildThatFailsLeavesTheNextOneOwed: a theme is put again as an older build
// ends in failure. The newer build is still owed, which a core that starts anew
// knows by the store alone. PostgreSQL only: SQLite has one writer.
func TestABuildThatFailsLeavesTheNextOneOwed(t *testing.T) {
	s, ok := engines(t)[dao.DialectPostgres]
	if !ok {
		t.Skip("PostgreSQL only: set AUTOPANEL_TEST_POSTGRES_DSN")
	}
	ctx, ss := context.Background(), s.Sites()
	v, err := ss.AddSite(ctx, site.Site{Host: "fails.example.com", CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	n, err := ss.AskBuild(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss.StartBuild(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	asking, err := s.conn.Begin(ctx) // as PutTheme asks, before its commit
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = asking.Rollback() }() // a failure here leaves nobody waiting
	if _, err := asking.ExecContext(ctx, askBuild+" WHERE id = $1", v.ID); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := ss.FinishBuild(ctx, v.ID, n, "the theme does not build", 2)
		ended <- err
	}()
	waitsForALock(t, s, "SELECT id, host, content_host")
	if err := asking.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if owed, err := ss.Owed(ctx); err != nil || len(owed) != 1 || owed[0].Build != n+1 || owed[0].BuildState != site.BuildWaiting {
		t.Fatalf("owed: %+v, %v", owed, err)
	}
}

// TestASiteIsSetOverWhatWasRead: a change worked out over an older configuration
// or content host writes nothing, on both engines.
func TestASiteIsSetOverWhatWasRead(t *testing.T) {
	for name, s := range engines(t) {
		t.Run(name, func(t *testing.T) {
			ctx, ss := context.Background(), s.Sites()
			was, err := ss.AddSite(ctx, site.Site{Host: "set.example.com", CreatedAt: 1})
			if err != nil {
				t.Fatal(err)
			}
			now, err := ss.SetSite(ctx, was, `{"title":"one"}`, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ss.SetSite(ctx, was, `{"title":"two"}`, "", ""); !errors.Is(err, site.ErrSiteChanged) {
				t.Errorf("over an older configuration: %v", err)
			}
			if _, err := ss.SetSite(ctx, now, now.Config, "content.example.com", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := ss.SetSite(ctx, now, `{"title":"two"}`, "", ""); !errors.Is(err, site.ErrSiteChanged) {
				t.Errorf("over an older content host: %v", err)
			}
			if got, err := ss.SiteByID(ctx, was.ID); err != nil || got.Config != `{"title":"one"}` || got.ContentHost != "content.example.com" {
				t.Errorf("after both: %+v, %v", got, err)
			}
		})
	}
}
