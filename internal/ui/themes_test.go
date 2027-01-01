package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/core/site"
)

// TestTheThemesPanel: Sites › Themes takes a theme from a folder of the host,
// says why a folder is none or a name is not taken, in the dialog that asked,
// and lists it with the sites that use it. A site's theme is chosen in Sites ›
// Sites, of the kit's and this host's. One that is used is not given up.
func TestTheThemesPanel(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	s.Keys(t, decltest.Alt('i'))
	s.WaitForText(t, "Documents…")
	s.Keys(t, decltest.Rune('t'))
	s.WaitForText(t, "No themes of your own yet.")
	s.WaitForText(t, "Themes · 0 · read at")

	s.Keys(t, decltest.Rune('a'))
	s.WaitForText(t, "Add a theme: choose its folder")
	run(t, h, func() error { return h.takeTheme("/home/ada/other") })
	s.WaitForText(t, "The theme's name: lower-case letters")
	s.Keys(t, enter)
	s.WaitForText(t, "The folder is no theme: README: a theme has layouts")
	run(t, h, func() error { return h.takeTheme("/home/ada/mine") })
	retype(t, s, "mine", "journal")
	s.Keys(t, enter)
	s.WaitForText(t, "and not journal or docs")
	retype(t, s, "journal", "")
	s.Keys(t, enter) // its folder's name
	for _, part := range []string{"Theme mine added: 5 files, 0 sites to rebuild", "Themes · 1 · read at", "18.2 KiB", "no site", "add it again under the same"} {
		s.WaitForText(t, part)
	}

	// A site's theme, from the sites panel.
	run(t, h, h.openSites)
	s.WaitForText(t, "Sites · 2 · read at")
	run(t, h, func() error { return h.siteTheme(0) })
	for _, part := range []string{"The theme that lays out blog.example.com's pages", "journal", "docs", "mine", "this host"} {
		s.WaitForText(t, part)
	}
	s.Keys(t, decltest.Rune('j'), decltest.Rune('j'), enter) // the third
	s.WaitForText(t, "blog.example.com is built with the theme mine.")
	run(t, h, func() error { return h.siteTheme(9) })
	s.WaitForText(t, "No site is selected.")

	// Used: the daemon says by whom, and it stays. Given up by the site, it goes.
	run(t, h, h.openSiteThemes)
	s.WaitFor(t, "the site that uses it", func(sc string) bool { return strings.Contains(sc, "Used by") && !strings.Contains(sc, "no site") })
	remove := func() {
		run(t, h, func() error { return h.removeSiteTheme(0) })
		s.WaitForText(t, "Remove the theme mine from this host?")
		s.Keys(t, decltest.Type("y")...)
	}
	remove()
	s.WaitForText(t, "choose another for them first: blog.example.com")
	run(t, h, func() error { return h.siteThemeChosen(1) })
	s.WaitForText(t, "no site") // the open panel is read again
	remove()
	s.WaitForText(t, "The theme mine is removed.")
	s.WaitForText(t, "Themes · 0 · read at")
	run(t, h, func() error { return h.removeSiteTheme(0) })
	s.WaitForText(t, "No theme is selected.")

	want := []string{"put other /home/ada/other", "put journal /home/ada/mine", "put mine /home/ada/mine", "theme blog.example.com mine", "give up mine", "theme blog.example.com docs", "give up mine"}
	if got := f.siteAsks(); !slices.Equal(got, want) {
		t.Fatalf("the daemon was asked\n%q, want\n%q", got, want)
	}
}

// TestWhichFolderATheme: the one shown, when it is laid out as a theme, though
// the cursor is on one of its own; else the one under the cursor.
func TestWhichFolderATheme(t *testing.T) {
	dir := func(name string) services.Entry { return services.Entry{Name: name, Kind: "dir"} }
	home := services.Listing{Path: "/home/ada", Entries: []services.Entry{dir("mine"), {Name: "a.txt", Kind: "file"}}}
	mine := services.Listing{Path: "/home/ada/mine", Entries: []services.Entry{dir("assets"), dir("layouts")}}
	for _, c := range []struct {
		l    services.Listing
		at   int
		want string
	}{{home, 0, "/home/ada"}, {home, 1, "/home/ada/mine"}, {home, 2, "/home/ada"}, {home, 9, "/home/ada"}, {mine, 1, "/home/ada/mine"}, {mine, 2, "/home/ada/mine"}} {
		if got := themeFolder(c.l, browseRows(c.l), c.at); got != c.want {
			t.Errorf("%s at %d: %s, want %s", c.l.Path, c.at, got, c.want)
		}
	}
}

// TestWhatIsWrongWithATheme: the daemon's own words on it, as the store says them
// and as the client has them from the wire.
func TestWhatIsWrongWithATheme(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{site.BadTheme("assets/a.js: assets holds .png"), "assets/a.js: assets holds .png"},
		{fmt.Errorf("%w (the folder is no theme: assets/a.js: assets holds .png)", site.ErrThemeBad), "assets/a.js: assets holds .png"},
		{fmt.Errorf("%w (a site names the theme: give the site another one first: blog.example.com)", site.ErrThemeUsed), "blog.example.com"},
	} {
		if got := themeDetail(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

// TestALateListOfThemesOpensNothingOverANewerQuestion: the themes are still being
// read when another question is asked. That one keeps what is typed in it.
func TestALateListOfThemesOpensNothingOverANewerQuestion(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	f.site.slow = make(chan struct{})
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openSites)
	s.WaitForText(t, "Sites · 2 · read at")
	run(t, h, func() error { return h.siteTheme(0) })
	run(t, h, h.addSite)
	s.WaitForText(t, "Add a site")
	s.Keys(t, decltest.Type("shop.example.com")...)
	s.WaitForText(t, "shop.example.com")
	close(f.site.slow)
	run(t, h, func() error { h.loadSiteThemes(); return nil }) // asked after it, so that its answer has come
	s.WaitFor(t, "the later answer", func(string) bool { return onLoop(h, func() bool { return h.thm.read }) })
	if sc := s.String(); strings.Contains(sc, "The theme that lays out") || !strings.Contains(sc, "shop.example.com") {
		t.Fatalf("the newer question is gone:\n%s", sc)
	}
	s.Keys(t, enter)
	s.WaitForText(t, "shop.example.com is added")
}

// TestTheBrowserTakesAFolderForWhatItWasOpenedFor: Import adds a stack or a theme,
// by the menu that opened the browser, one after the other.
func TestTheBrowserTakesAFolderForWhatItWasOpenedFor(t *testing.T) {
	f := withStacks()
	f.site = someSites()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	for range 2 {
		run(t, h, h.addSiteTheme)
		s.WaitForText(t, "Add a theme: choose its folder")
		s.WaitForText(t, "blog/")
		run(t, h, h.browseImport)
		s.WaitForText(t, "The theme's name: lower-case letters")
		s.Keys(t, escape, escape)
		gone(t, s, "Add a theme: choose its folder")
		run(t, h, h.addStack)
		s.WaitForText(t, "Add a stack: choose its folder")
		s.WaitForText(t, "blog/")
		s.Keys(t, decltest.Rune('j'))
		waitFact(t, s, "Kind", "Folder that holds a compose.yaml: Import takes it")
		run(t, h, h.browseImport)
		s.WaitForText(t, "Import a stack")
		s.Keys(t, escape, escape)
		gone(t, s, "Add a stack: choose its folder")
	}
}
