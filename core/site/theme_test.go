package site_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/site"
)

func themeFiles(home string) []site.ThemeFile {
	return []site.ThemeFile{{Path: "layouts/Home.astro", Data: []byte(home)}, {Path: "assets/mark.png", Data: []byte(flowPNG)}}
}

func (f *buildFixture) theme(t *testing.T, name, home string) (site.Theme, error) {
	t.Helper()
	f.m.SetThemeReader(func(dir string) ([]site.ThemeFile, error) {
		if dir != "/srv/theme" {
			t.Errorf("read %s", dir)
		}
		return themeFiles(home), nil
	})
	return call[site.Theme](t, f.m, "user:root", "site.theme.put", site.ThemePut{Name: name, From: "/srv/theme"})
}

func (f *buildFixture) configure(t *testing.T, host, yaml string) error {
	t.Helper()
	_, err := call[site.SiteConfigView](t, f.m, "user:root", "site.set", site.SiteSet{Host: host, Config: &yaml})
	return err
}

// TestAThemeFromItsFolderToAPage: put, named by a site, read back, and given to
// the builds of its public pages; a held document's build is given none. Put
// again it is built again, for the sites that name it and no other.
func TestAThemeFromItsFolderToAPage(t *testing.T) {
	f := buildSetup(t)
	if _, err := call[site.SiteView](t, f.m, "user:root", "site.add", site.SiteAsk{Host: "other.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); !errors.Is(err, site.ErrNoTheme) {
		t.Fatalf("a theme this host does not have: %v", err)
	}
	if v, err := call[site.SiteConfigView](t, f.m, "user:root", "site.get", site.SiteAsk{Host: "blog.example.com"}); err != nil || v.Config.Theme != "journal" {
		t.Fatalf("after the refusal: %+v, %v", v, err)
	}
	put, err := f.theme(t, "mine", "one")
	if err != nil || put.Files != 2 || put.Bytes != int64(3+len(flowPNG)) || len(put.SHA256) != 64 || len(put.Sites) != 0 {
		t.Fatalf("put: %+v, %v", put, err)
	}
	f.put(t, "hello", "public", "# Hello")
	f.put(t, "diary", "private", "# Diary")
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); err != nil {
		t.Fatal(err)
	}
	if v, err := call[site.SiteConfigView](t, f.m, "user:root", "site.get", site.SiteAsk{Host: "blog.example.com"}); err != nil || v.Config.Theme != "mine" {
		t.Fatalf("read back: %+v, %v", v, err)
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	given := func() (public, held []string) {
		for _, job := range f.pipe.jobs {
			got := job["theme/layouts/Home.astro"] + "+" + job["theme/assets/mark.png"]
			if strings.Contains(job["build.json"], `"held":true`) {
				held = append(held, got)
			} else {
				public = append(public, got)
			}
		}
		f.pipe.jobs = nil
		return public, held
	}
	if public, held := given(); len(public) != 1 || public[0] != "one+"+flowPNG || len(held) != 1 || held[0] != "+" {
		t.Fatalf("the public job was given %q, the held one %q", public, held)
	}

	// The same files again: nothing to build but the asking. Others: the public pages, and no held one.
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	if public, held := given(); len(public)+len(held) != 0 {
		t.Fatalf("the same theme again: %q, %q", public, held)
	}
	put, err = f.theme(t, "mine", "two")
	if err != nil || len(put.Sites) != 1 || put.Sites[0] != "blog.example.com" {
		t.Fatalf("put again: %+v, %v", put, err)
	}
	// As a core that stopped here finds it at its next start: owed, by the store alone.
	if owed, err := f.st.Sites().Owed(f.ctx); err != nil || len(owed) != 1 || owed[0].Host != "blog.example.com" {
		t.Fatalf("owed: %+v, %v", owed, err)
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	if public, held := given(); len(public) != 1 || public[0] != "two+"+flowPNG || len(held) != 0 {
		t.Fatalf("put again: %q, %q", public, held)
	}
}

// TestAThemePutWhileABuildRunsIsBuilt: the build that runs ends with the theme it
// was given, and another is owed.
func TestAThemePutWhileABuildRunsIsBuilt(t *testing.T) {
	f := buildSetup(t)
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	f.put(t, "hello", "public", "# Hello")
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); err != nil {
		t.Fatal(err)
	}
	f.pipe.onRun = func() {
		f.pipe.onRun = nil
		if _, err := f.theme(t, "mine", "two"); err != nil {
			t.Error(err)
		}
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.pipe.public["theme/layouts/Home.astro"]; got != "one" || len(f.pipe.published) != 1 {
		t.Fatalf("the build that ran had %q", got)
	}
	if s := f.status(t); s.State != site.BuildWaiting {
		t.Fatalf("nothing is owed: %+v", s)
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.pipe.public["theme/layouts/Home.astro"]; got != "two" {
		t.Fatalf("the next one had %q", got)
	}
}

func TestAThemeInUseIsNotRemoved(t *testing.T) {
	f := buildSetup(t)
	remove := func() error {
		_, err := call[struct{}](t, f.m, "user:root", "site.theme.remove", site.ThemeAsk{Name: "mine"})
		return err
	}
	if err := remove(); !errors.Is(err, site.ErrNoTheme) {
		t.Fatalf("one there is none of: %v", err)
	}
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); err != nil {
		t.Fatal(err)
	}
	if err := remove(); !errors.Is(err, site.ErrThemeUsed) || !strings.Contains(err.Error(), "blog.example.com") {
		t.Fatalf("one in use: %v", err)
	}
	if list, err := call[[]site.Theme](t, f.m, "user:root", "site.theme.list", struct{}{}); err != nil || len(list) != 1 || list[0].Files != 2 || list[0].Bytes != int64(3+len(flowPNG)) || len(list[0].Sites) != 1 {
		t.Fatalf("the list: %+v, %v", list, err)
	}
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: docs\n"); err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if list, err := call[[]site.Theme](t, f.m, "user:root", "site.theme.list", struct{}{}); err != nil || len(list) != 0 {
		t.Fatalf("after it: %+v, %v", list, err)
	}
}

// TestWhatIsNoTheme: refused whole, and the theme that was there stays.
func TestWhatIsNoTheme(t *testing.T) {
	f := buildSetup(t)
	before, err := f.theme(t, "mine", "one")
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, files ...site.ThemeFile) error {
		f.m.SetThemeReader(func(string) ([]site.ThemeFile, error) { return files, nil })
		_, err := call[site.Theme](t, f.m, "user:root", "site.theme.put", site.ThemePut{Name: name, From: "/srv/theme"})
		return err
	}
	home := site.ThemeFile{Path: "layouts/Home.astro"}
	for _, name := range []string{"", "journal", "docs", "Mine", "-mine", "a b", "../mine", strings.Repeat("a", 33)} {
		if err := put(name, home); !errors.Is(err, site.ErrThemeName) {
			t.Errorf("the name %q: %v", name, err)
		}
	}
	many := []site.ThemeFile{home}
	for i := range site.MaxThemeFiles {
		many = append(many, site.ThemeFile{Path: "styles/" + strings.Repeat("a", i%90+1) + string(rune('a'+i/90)) + ".css"})
	}
	big := make([]byte, site.MaxThemeFile)
	for what, files := range map[string][]site.ThemeFile{
		"no layout":                      {{Path: "styles/a.css"}},
		"nothing":                        nil,
		"a layout of another name":       {home, {Path: "layouts/Search.astro"}},
		"a path outside its folders":     {home, {Path: "pages/index.astro"}},
		"a path above it":                {home, {Path: "layouts/../../x.astro"}},
		"a folder in a folder":           {home, {Path: "styles/deep/a.css"}},
		"a file at its root":             {home, {Path: "astro.config.mjs"}},
		"a script among what is served":  {home, {Path: "assets/x.js"}},
		"a stylesheet among the layouts": {home, {Path: "layouts/a.css"}},
		"a hidden file":                  {home, {Path: "styles/.a.css"}},
		"the same file twice":            {home, home},
		"one file too many":              many,
		"a file that is too large":       {home, {Path: "assets/a.png", Data: append(big, 0)}},
		"too much in all":                {home, {Path: "assets/a.png", Data: big}, {Path: "assets/b.png", Data: big}, {Path: "assets/c.png", Data: big}, {Path: "assets/d.png", Data: big}, {Path: "assets/e.png", Data: big}, {Path: "assets/f.png", Data: []byte{0}}},
	} {
		if err := put("mine", files...); !errors.Is(err, site.ErrThemeBad) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := put("full", many[:site.MaxThemeFiles]...); err != nil {
		t.Errorf("as many as there may be: %v", err)
	}
	list, err := call[[]site.Theme](t, f.m, "user:root", "site.theme.list", struct{}{})
	if err != nil || len(list) != 2 || list[1].SHA256 != before.SHA256 {
		t.Errorf("the themes after it: %+v, %v", list, err)
	}
}

// TestAThemesFailureNamesNoFolderOfTheHost: a build's error is read by whoever may
// read the site.
func TestAThemesFailureNamesNoFolderOfTheHost(t *testing.T) {
	f := buildSetup(t)
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	f.put(t, "hello", "public", "# Hello")
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: mine\n"); err != nil {
		t.Fatal(err)
	}
	f.pipe.noTheme = errors.New("open /var/lib/panel/site/work: no space left on device")
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err == nil {
		t.Fatal("the build passed")
	}
	if s := f.status(t); s.State != site.BuildFailed || !strings.Contains(s.Error, "the theme's ") || strings.Contains(s.Error, "/var/lib") {
		t.Fatalf("the status: %+v", s)
	}
}

// TestASitesThemeAlone: the configuration's theme is changed, and the rest of it
// stays as it was.
func TestASitesThemeAlone(t *testing.T) {
	f := buildSetup(t)
	if err := f.configure(t, "blog.example.com", "title: Notes\ntheme: docs\nlook:\n  accent: \"#aa3300\"\n"); err != nil {
		t.Fatal(err)
	}
	set := func(theme string) (site.SiteConfigView, error) {
		return call[site.SiteConfigView](t, f.m, "user:root", "site.set", site.SiteSet{Host: "blog.example.com", Theme: &theme})
	}
	for _, name := range []string{"", "mine", "Not A Name"} {
		if _, err := set(name); err == nil {
			t.Errorf("%q was taken", name)
		}
	}
	if _, err := f.theme(t, "mine", "one"); err != nil {
		t.Fatal(err)
	}
	v, err := set("mine")
	if err != nil || v.Config.Theme != "mine" || v.Config.Title != "Notes" || v.Config.Look.Accent != "#aa3300" {
		t.Fatalf("%+v, %v", v, err)
	}
	if list, err := call[[]site.Theme](t, f.m, "user:root", "site.theme.list", struct{}{}); err != nil || len(list) != 1 || len(list[0].Sites) != 1 {
		t.Fatalf("its use: %+v, %v", list, err)
	}
}

// TestTwoChangesOfASiteAreBothKept: a theme and a content host are set at the same
// moment, each over the site as it was read. Neither undoes the other.
func TestTwoChangesOfASiteAreBothKept(t *testing.T) {
	f := buildSetup(t)
	for i := range 20 {
		theme, content := []string{"docs", "journal"}[i%2], fmt.Sprintf("content%d.example.com", i)
		errs := make(chan error, 2)
		for _, p := range []site.SiteSet{{Host: "blog.example.com", Theme: &theme}, {Host: "blog.example.com", ContentHost: &content}} {
			go func() {
				_, err := call[site.SiteConfigView](t, f.m, "user:root", "site.set", p)
				errs <- err
			}()
		}
		if err := errors.Join(<-errs, <-errs); err != nil {
			t.Fatal(err)
		}
		if v, err := call[site.SiteConfigView](t, f.m, "user:root", "site.get", site.SiteAsk{Host: "blog.example.com"}); err != nil || v.Config.Theme != theme || v.ContentHost != content {
			t.Fatalf("round %d: %s and %s, want %s and %s: %v", i, v.Config.Theme, v.ContentHost, theme, content, err)
		}
	}
}
