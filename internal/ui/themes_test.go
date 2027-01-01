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
	for _, part := range []string{"The theme mine is in, 5 files", "Themes · 1 · read at", "18.2 KiB", "no site", "add it again under the same"} {
		s.WaitForText(t, part)
	}

	// A site's theme, from the sites panel.
	run(t, h, h.openSites)
	s.WaitForText(t, "Sites · 2 · read at")
	run(t, h, func() error { return h.siteTheme(0) })
	s.WaitForText(t, "of: journal, docs, mine")
	s.Keys(t, decltest.Type("none")...)
	s.Keys(t, enter)
	s.WaitForText(t, "This host has no theme of that name.")
	retype(t, s, "none", "Mine")
	s.Keys(t, enter)
	s.WaitForText(t, "blog.example.com is built with the theme mine.")
	run(t, h, func() error { return h.siteTheme(9) })
	s.WaitForText(t, "No site is selected.")

	// Used: it stays. Given up by the site, it is asked about, and goes.
	run(t, h, h.openSiteThemes)
	s.WaitFor(t, "the site that uses it", func(sc string) bool { return strings.Contains(sc, "Used by") && !strings.Contains(sc, "no site") })
	run(t, h, func() error { return h.removeSiteTheme(0) })
	s.WaitForText(t, "choose another for them first: blog.example.com")
	f.mu.Lock()
	f.site.themes[0].Sites = nil
	f.mu.Unlock()
	run(t, h, h.openSiteThemes)
	s.WaitForText(t, "no site")
	run(t, h, func() error { return h.removeSiteTheme(0) })
	s.WaitForText(t, "Remove the theme mine from this host?")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "The theme mine is removed.")
	s.WaitForText(t, "Themes · 0 · read at")
	run(t, h, func() error { return h.removeSiteTheme(0) })
	s.WaitForText(t, "No theme is selected.")

	want := []string{"put other /home/ada/other", "put journal /home/ada/mine", "put mine /home/ada/mine", "theme blog.example.com mine", "give up mine"}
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
		{fmt.Errorf("%w (a site names the theme: give the site another one first: blog.example.com)", site.ErrThemeUsed), "give the site another one first: blog.example.com"},
	} {
		if got := themeDetail(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}
