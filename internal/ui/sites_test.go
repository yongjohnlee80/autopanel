package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/site"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// fakeSites is the Sites menu's daemon, in memory. Whoever is signed in is
// root: what root owns is theirs to change.
type fakeSites struct {
	sites   []site.SiteConfigView
	status  map[string]site.Status
	nodes   map[string][]site.NodeView // a folder's nodes, by "<host>|<folder's path>"
	asks    []string                   // what was asked, never a passphrase
	listErr error                      // what Sites answers, when set
	themes  []site.Theme
	slow    chan struct{} // SiteThemes waits for it, when set
}

func (f *fakeClient) siteAsk(format string, args ...any) {
	f.site.asks = append(f.site.asks, fmt.Sprintf(format, args...))
}

func (f *fakeClient) siteAsks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.site.asks)
}

func (f *fakeClient) Sites(context.Context) ([]site.SiteView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.site.listErr != nil {
		return nil, f.site.listErr
	}
	out := []site.SiteView{}
	for _, s := range f.site.sites {
		out = append(out, site.SiteView{Host: s.Host, Documents: s.Documents})
	}
	return out, nil
}

func (f *fakeClient) siteIndex(host string) int {
	return slices.IndexFunc(f.site.sites, func(s site.SiteConfigView) bool { return s.Host == host })
}

func (f *fakeClient) SiteGet(_ context.Context, host string) (site.SiteConfigView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.siteIndex(host); i >= 0 {
		return f.site.sites[i], nil
	}
	return site.SiteConfigView{}, site.ErrNoSite
}

func (f *fakeClient) SiteStatus(_ context.Context, host string) (site.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.siteIndex(host) < 0 {
		return site.Status{}, site.ErrNoSite
	}
	return f.site.status[host], nil
}

func (f *fakeClient) SiteAdd(_ context.Context, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("add %s", host)
	switch {
	case !strings.Contains(host, ".") || host != strings.ToLower(host):
		return site.ErrBadHost
	case f.siteIndex(host) >= 0:
		return site.ErrHostTaken
	}
	f.site.sites = append(f.site.sites, site.SiteConfigView{Host: host})
	return nil
}

func (f *fakeClient) SiteRemove(_ context.Context, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("remove %s", host)
	i := f.siteIndex(host)
	if i < 0 {
		return site.ErrNoSite
	}
	f.site.sites = slices.Delete(f.site.sites, i, i+1)
	return nil
}

func (f *fakeClient) SiteSetContentHost(_ context.Context, host, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("content %s %q", host, content)
	i := f.siteIndex(host)
	switch {
	case i < 0:
		return site.ErrNoSite
	case content != "" && f.siteIndex(content) >= 0:
		return site.ErrHostTaken
	case content == "" && host == "active.example.com":
		return site.ErrNoContentHost
	}
	f.site.sites[i].ContentHost = content
	return nil
}

func (f *fakeClient) SiteSetTheme(_ context.Context, host, theme string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("theme %s %s", host, theme)
	i := f.siteIndex(host)
	if i < 0 {
		return site.ErrNoSite
	}
	f.site.sites[i].Config.Theme = theme
	for j := range f.site.themes {
		if f.site.themes[j].Sites = nil; f.site.themes[j].Name == theme {
			f.site.themes[j].Sites = []string{host}
		}
	}
	return nil
}

func (f *fakeClient) SiteThemes(context.Context) ([]site.Theme, error) {
	f.mu.Lock()
	slow := f.site.slow
	f.mu.Unlock()
	if slow != nil {
		<-slow
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.site.themes), nil
}

func (f *fakeClient) SiteThemePut(_ context.Context, name, from string) (site.Theme, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("put %s %s", name, from)
	switch {
	case slices.Contains(site.Themes, name):
		return site.Theme{}, site.ErrThemeName
	case !strings.HasSuffix(from, "/mine"):
		return site.Theme{}, site.BadTheme("README: a theme has layouts, components, styles and assets, and no folder in them")
	}
	v := site.Theme{Name: name, Files: 5, Bytes: 18642, At: 1798839036}
	f.site.themes = append(f.site.themes, v)
	return v, nil
}

func (f *fakeClient) SiteThemeRemove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("give up %s", name)
	for _, v := range f.site.themes {
		if v.Name == name && len(v.Sites) > 0 {
			return fmt.Errorf("%w (a site names the theme: give the site another one first: %s)", site.ErrThemeUsed, strings.Join(v.Sites, ", "))
		}
	}
	f.site.themes = slices.DeleteFunc(f.site.themes, func(v site.Theme) bool { return v.Name == name })
	return nil
}

func (f *fakeClient) SiteNodes(_ context.Context, host, path string) ([]site.NodeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.siteIndex(host) < 0 {
		return nil, site.ErrNoSite
	}
	return slices.Clone(f.site.nodes[host+"|"+path]), nil
}

// siteNode is the node at path, in whichever folder holds it.
func (f *fakeClient) siteNode(host, path string) *site.NodeView {
	folder := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		folder = path[:i]
	}
	nodes := f.site.nodes[host+"|"+folder]
	for i := range nodes {
		if nodes[i].Path == path {
			return &nodes[i]
		}
	}
	return nil
}

func (f *fakeClient) siteSet(host, path, level string, share *[]string) (site.NodeView, error) {
	n := f.siteNode(host, path)
	switch {
	case n == nil:
		return site.NodeView{}, site.ErrNotFound
	case n.Owner != "root":
		return site.NodeView{}, site.ErrNotYours
	case level != "" && !site.ValidLevel(level):
		return site.NodeView{}, site.ErrBadLevel
	}
	if level == "" {
		level = n.Visibility
	}
	if share != nil && len(*share) > 0 {
		if level != site.Private {
			return site.NodeView{}, site.ErrBadShare
		}
		if slices.Contains(*share, "nobody") {
			return site.NodeView{}, site.ErrNoUser
		}
	}
	if level == site.Private && n.Path == "guide/intro" {
		return site.NodeView{}, site.ErrMixedLevels
	}
	n.Visibility = level
	return *n, nil
}

func (f *fakeClient) SiteFolderSet(_ context.Context, host, path, level string, share *[]string) (site.NodeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("folder-set %s %s level=%q share=%s", host, path, level, shareText(share))
	return f.siteSet(host, path, level, share)
}

func (f *fakeClient) SiteDocSet(_ context.Context, host, folder, slug, level string, share *[]string) (site.NodeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("doc-set %s %q %s level=%q share=%s", host, folder, slug, level, shareText(share))
	return f.siteSet(host, strings.Trim(folder+"/"+slug, "/"), level, share)
}

func shareText(share *[]string) string {
	if share == nil {
		return "kept"
	}
	return "[" + strings.Join(*share, ",") + "]"
}

func (f *fakeClient) SiteProtect(_ context.Context, host, path, passphrase string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("protect %s %s (%d characters)", host, path, len(passphrase))
	n := f.siteNode(host, path)
	switch {
	case n == nil:
		return site.ErrNotFound
	case n.Visibility != site.Protected:
		return site.ErrNotProtected
	case passphrase == "unbelievable1":
		return site.ErrWeakPassphrase
	}
	return nil
}

func (f *fakeClient) SiteUnprotect(_ context.Context, host, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("unprotect %s %s", host, path)
	if f.siteNode(host, path) == nil {
		return site.ErrNotFound
	}
	return nil
}

func (f *fakeClient) siteDrop(host, path string) {
	folder := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		folder = path[:i]
	}
	key := host + "|" + folder
	f.site.nodes[key] = slices.DeleteFunc(f.site.nodes[key], func(n site.NodeView) bool { return n.Path == path })
}

func (f *fakeClient) SiteFolderRemove(_ context.Context, host, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("folder-remove %s %s", host, path)
	switch {
	case f.siteNode(host, path) == nil:
		return site.ErrNotFound
	case len(f.site.nodes[host+"|"+path]) > 0:
		return site.ErrNotEmpty
	}
	f.siteDrop(host, path)
	return nil
}

func (f *fakeClient) SiteDocRemove(_ context.Context, host, folder, slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.siteAsk("doc-remove %s %q %s", host, folder, slug)
	path := strings.Trim(folder+"/"+slug, "/")
	if f.siteNode(host, path) == nil {
		return site.ErrNotFound
	}
	f.siteDrop(host, path)
	return nil
}

// someSites are two sites, one live and one whose last build failed, and the
// first one's folders and documents.
func someSites() fakeSites {
	return fakeSites{
		sites: []site.SiteConfigView{
			{Host: "blog.example.com", ContentHost: "content.example.com", Config: site.Config{Title: "The blog"}, Documents: 6},
			{Host: "docs.example.com", Config: site.Config{Title: "Handbook"}, Documents: 1},
		},
		status: map[string]site.Status{
			"blog.example.com": {Host: "blog.example.com", Build: 7, LiveBuild: 7, State: site.BuildLive, BuiltAt: 1_800_000_000},
			"docs.example.com": {Host: "docs.example.com", Build: 4, LiveBuild: 3, State: site.BuildFailed, BuiltAt: 1_800_000_000,
				Error: "the builder: a diagram's source is over 65536 bytes"},
		},
		nodes: map[string][]site.NodeView{
			"blog.example.com|": {
				{Path: "guide", Kind: site.KindFolder, Title: "The guide", Visibility: site.Public, Owner: "root"},
				{Path: "hello", Kind: site.KindDoc, Format: site.Markdown, Visibility: site.Public, Owner: "root", Version: 2},
				{Path: "diary", Kind: site.KindDoc, Format: site.Markdown, Visibility: site.Private, Owner: "root", Version: 1},
				{Path: "offer", Kind: site.KindDoc, Format: site.XMD, Visibility: site.Protected, Owner: "root", Version: 3},
				{Path: "theirs", Kind: site.KindDoc, Format: site.Markdown, Visibility: site.Public, Owner: "ann", Version: 1},
			},
			"blog.example.com|guide": {
				{Path: "guide/intro", Kind: site.KindDoc, Format: site.Markdown, Visibility: site.Public, Owner: "root", Version: 1},
			},
			"docs.example.com|": {},
		},
	}
}

// retype clears a field holding was and types now.
func retype(t *testing.T, s *decltest.Screen, was, now string) {
	t.Helper()
	for range len(was) {
		s.Keys(t, backspace)
	}
	s.Keys(t, decltest.Type(now)...)
}

// TestTheSitesPanel: Sites › Sites lists the sites with their documents'
// count and where their builds are; the selected one's details give its
// title, its content host, the builds asked for and served, where members
// read, and the last build's failure. Add asks for a host and says why one
// is refused; Content host shows the one there is and takes an empty answer
// as none; Remove asks first; Documents opens the selected site's.
func TestTheSitesPanel(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	s.Keys(t, decltest.Alt('i'))
	s.WaitForText(t, "Documents…")
	s.Keys(t, decltest.Rune('s'))
	for _, part := range []string{"Sites · 2 · read at", "blog.example.com", "docs.example.com", "live", "failed", "The blog",
		"content.example.com", "build 7 asked for", "/s/blog.example.com/<address>/"} {
		s.WaitForText(t, part)
	}
	run(t, h, func() error { return h.siteMoved(1) })
	for _, part := range []string{"Handbook", "build 4 asked for", "The last build's failure:", "65536"} {
		s.WaitForText(t, part)
	}

	// Add: a name that is no host, one that is taken, then one that is added.
	s.Keys(t, decltest.Rune('a'))
	s.WaitForText(t, "Add a site")
	s.Keys(t, decltest.Type("shop")...)
	s.Keys(t, enter)
	s.WaitForText(t, "A host is a host name with a dot")
	retype(t, s, "shop", "docs.example.com")
	s.Keys(t, enter)
	s.WaitForText(t, "That host is taken")
	retype(t, s, "docs.example.com", "Shop.Example.com")
	s.Keys(t, enter)
	s.WaitForText(t, "shop.example.com is added")
	s.WaitForText(t, "Sites · 3 · read at")

	// Content host: the one there is, then none.
	run(t, h, func() error { return h.siteContentHost(0) })
	s.WaitForText(t, "The host that serves the html documents")
	retype(t, s, "content.example.com", "docs.example.com")
	s.Keys(t, enter)
	s.WaitForText(t, "That host is taken")
	retype(t, s, "docs.example.com", "")
	s.Keys(t, enter)
	s.WaitForText(t, "blog.example.com has no content host now")
	run(t, h, func() error { return h.siteContentHost(0) })
	s.WaitForText(t, "The host that serves the html documents")
	s.Keys(t, decltest.Type("pages.example.com")...)
	s.Keys(t, enter)
	s.WaitForText(t, "blog.example.com serves its documents that run scripts from pages.example.com")
	run(t, h, func() error { return h.siteContentHost(9) })
	s.WaitForText(t, "No site is selected.")

	// Remove asks first, and No keeps it.
	run(t, h, func() error { return h.removeSite(2) })
	s.WaitForText(t, "Remove the site shop.example.com")
	s.Keys(t, decltest.Type("n")...)
	run(t, h, func() error { return h.removeSite(2) })
	s.WaitForText(t, "Remove the site shop.example.com")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "shop.example.com is removed")
	s.WaitForText(t, "Sites · 2 · read at")

	// Documents: the selected site's.
	s.Keys(t, decltest.Rune('d'))
	s.WaitForText(t, "blog.example.com · 5 · read at")

	want := []string{"add shop", "add docs.example.com", "add shop.example.com", `content blog.example.com "docs.example.com"`,
		`content blog.example.com ""`, `content blog.example.com "pages.example.com"`, "remove shop.example.com"}
	if got := f.siteAsks(); !slices.Equal(got, want) {
		t.Fatalf("the daemon was asked\n%q, want\n%q", got, want)
	}
}

// TestTheDocumentsPanel: Sites › Documents shows a site's folders and
// documents a folder at a time, each with its level and its owner; the
// selected one's details say who reads it and where. Open goes into a
// folder and Up comes back. Level, Share, Passphrase and Remove ask, say why
// they are refused in the dialog that asked, and change one thing each; a
// passphrase is never on screen, and never where the test can read it.
func TestTheDocumentsPanel(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openSites)
	s.WaitForText(t, "Sites · 2 · read at")
	run(t, h, func() error { return h.openSiteDocsAt(0) })
	for _, part := range []string{"blog.example.com · 5 · read at", "guide/", "hello", "diary", "offer", "theirs", "private", "protected", "ann",
		"folder", "public: anyone reads it", "The guide", "https://blog.example.com/guide/"} {
		s.WaitForText(t, part)
	}
	run(t, h, func() error { return h.siteDocMoved(2) })
	for _, part := range []string{"document (md)", "private: its owner", "/s/blog.example.com/diary/"} {
		s.WaitForText(t, part)
	}
	run(t, h, func() error { return h.siteDocMoved(3) })
	for _, part := range []string{"document (xmd)", "protected: whoever gives", "https://blog.example.com/offer/"} {
		s.WaitForText(t, part)
	}

	// Into the folder and back; a document has nothing in it, and the root has nothing above.
	run(t, h, func() error { return h.siteDocMoved(0) })
	s.Keys(t, decltest.Rune('o'))
	s.WaitForText(t, "blog.example.com/guide · 1 · read at")
	s.WaitForText(t, "intro")
	s.Keys(t, decltest.Rune('o'))
	s.WaitForText(t, "guide/intro is a document: there is nothing in it to open.")
	// Under a public folder a private document is refused, in the prompt.
	run(t, h, func() error { return h.siteDocLevel(0) })
	s.WaitForText(t, "One of: public, protected, internal, private")
	retype(t, s, "public", "private")
	s.Keys(t, enter)
	s.WaitForText(t, "cannot be above or below")
	s.Keys(t, escape)
	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "blog.example.com · 5 · read at")
	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "This is the site's root.")

	// Level: no level, then one; a folder's goes to the folder's verb; another's is not theirs.
	run(t, h, func() error { return h.siteDocLevel(2) })
	s.WaitForText(t, "One of: public, protected, internal, private")
	retype(t, s, "private", "secret")
	s.Keys(t, enter)
	s.WaitForText(t, "A level is public, protected, internal or private.")
	retype(t, s, "secret", "Internal")
	s.Keys(t, enter)
	s.WaitForText(t, "diary is internal now")
	run(t, h, func() error { return h.siteDocMoved(2) })
	s.WaitForText(t, "internal: every member")
	run(t, h, func() error { return h.siteDocLevel(0) })
	s.WaitForText(t, "One of: public, protected, internal, private")
	retype(t, s, "public", "protected")
	s.Keys(t, enter)
	s.WaitForText(t, "guide is protected now")
	run(t, h, func() error { return h.siteDocLevel(4) })
	s.WaitForText(t, "One of: public, protected, internal, private")
	retype(t, s, "public", "private")
	s.Keys(t, enter)
	s.WaitForText(t, "Only its owner changes theirs.")
	s.Keys(t, escape)

	// Share: a private one's alone; a name that is no user; then a list, then nobody.
	run(t, h, func() error { return h.siteDocShare(2) })
	s.WaitForText(t, "Members' names, separated by commas")
	s.Keys(t, decltest.Type("ann")...)
	s.Keys(t, enter)
	s.WaitForText(t, "Only a private folder or document")
	s.Keys(t, escape)
	run(t, h, func() error { return h.siteDocLevel(2) })
	s.WaitForText(t, "One of: public, protected, internal, private")
	retype(t, s, "internal", "private")
	s.Keys(t, enter)
	s.WaitForText(t, "diary is private now")
	run(t, h, func() error { return h.siteDocShare(2) })
	s.WaitForText(t, "Members' names, separated by commas")
	s.Keys(t, decltest.Type("ann, nobody")...)
	s.Keys(t, enter)
	s.WaitForText(t, "A name in the list is no enabled user.")
	retype(t, s, "ann, nobody", " ann ,bob,, ")
	s.Keys(t, enter)
	s.WaitForText(t, "diary is shared with ann, bob")
	run(t, h, func() error { return h.siteDocShare(2) })
	s.WaitForText(t, "Members' names, separated by commas")
	s.Keys(t, enter)
	s.WaitForText(t, "diary is shared with nobody now")

	// Passphrase: a protected one's alone; too short, a common one, then one that is set.
	run(t, h, func() error { return h.siteDocProtect(1) })
	s.WaitForText(t, "Only a protected folder or document has a passphrase")
	run(t, h, func() error { return h.siteDocProtect(3) })
	s.WaitForText(t, "The passphrase that opens offer on the site")
	s.Keys(t, decltest.Type("short")...)
	s.Keys(t, enter)
	s.WaitForText(t, "a passphrase is 12 characters at least")
	retype(t, s, "short", "unbelievable1")
	s.Keys(t, enter)
	s.WaitFor(t, "the daemon's refusal", func(string) bool {
		return slices.Contains(f.siteAsks(), "protect blog.example.com offer (13 characters)")
	})
	retype(t, s, "unbelievable1", "a passphrase for the offer")
	s.Keys(t, enter)
	s.WaitForText(t, "offer has its passphrase. Whoever gives it on the site reads it.")
	if screen := s.String(); strings.Contains(screen, "a passphrase for the offer") || strings.Contains(screen, "unbelievable1") {
		t.Fatalf("a passphrase is on screen:\n%s", screen)
	}

	// No passphrase asks first.
	run(t, h, func() error { return h.siteDocUnprotect(1) })
	s.WaitForText(t, "Only a protected folder or document has a passphrase")
	run(t, h, func() error { return h.siteDocUnprotect(3) })
	s.WaitForText(t, "Remove the passphrase of offer?")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "offer has no passphrase now: nobody is let in")

	// Remove: a folder that holds something stays; a document goes.
	run(t, h, func() error { return h.siteDocRemove(0) })
	s.WaitForText(t, "Remove the folder guide?")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "A folder is removed only when it is empty.")
	run(t, h, func() error { return h.siteDocRemove(1) })
	s.WaitForText(t, "Remove the document hello?")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "hello is removed")
	s.WaitForText(t, "blog.example.com · 4 · read at")
	run(t, h, func() error { return h.siteDocRemove(9) })
	s.WaitForText(t, "Nothing is selected.")

	want := []string{
		`doc-set blog.example.com "guide" intro level="private" share=kept`,
		`doc-set blog.example.com "" diary level="secret" share=kept`, // never sent: the panel refuses it first
	}
	got := f.siteAsks()
	if slices.Contains(got, want[1]) {
		t.Fatalf("a level that is none was sent to the daemon: %q", got)
	}
	for _, ask := range []string{
		want[0],
		`doc-set blog.example.com "" diary level="internal" share=kept`,
		`folder-set blog.example.com guide level="protected" share=kept`,
		`doc-set blog.example.com "" theirs level="private" share=kept`,
		`doc-set blog.example.com "" diary level="" share=[ann]`,
		`doc-set blog.example.com "" diary level="" share=[ann,bob]`,
		`doc-set blog.example.com "" diary level="" share=[]`,
		"protect blog.example.com offer (26 characters)",
		"unprotect blog.example.com offer",
		"folder-remove blog.example.com guide",
		`doc-remove blog.example.com "" hello`,
	} {
		if !slices.Contains(got, ask) {
			t.Errorf("the daemon was not asked %q; it was asked\n%q", ask, got)
		}
	}
	for _, ask := range got {
		if strings.Contains(ask, "a passphrase for the offer") {
			t.Fatalf("a passphrase where the test can read it: %q", ask)
		}
	}
}

// TestDocumentsAsksForTheSiteWhenTheSitesAreNotListed: whoever may publish
// need not be allowed to list the sites. The sites panel then says so, and
// Documents asks for the site's host; a host that is no site is said in the
// panel's title.
func TestDocumentsAsksForTheSiteWhenTheSitesAreNotListed(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	f.site.listErr = auth.ErrForbidden
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openSites)
	s.WaitForText(t, "Sites · the read failed: only an") // the title is cut at the pane's width
	s.WaitForText(t, "No site yet.")
	run(t, h, func() error { return h.openSiteDocsAt(0) })
	s.WaitForText(t, "No site is selected.")
	s.Keys(t, decltest.Rune('q'))
	gone(t, s, "No site yet.") // the menu is the main screen's: the panel is closed first

	s.Keys(t, decltest.Alt('i'))
	s.WaitForText(t, "Documents…")
	s.Keys(t, decltest.Rune('d'))
	s.WaitForText(t, "Documents of a site")
	s.Keys(t, enter)
	s.WaitForText(t, "A host is a host name with a dot")
	s.Keys(t, decltest.Type("Blog.Example.com")...)
	s.Keys(t, enter)
	s.WaitForText(t, "blog.example.com · 5 · read at")
	s.Keys(t, decltest.Rune('q'))
	gone(t, s, "blog.example.com · 5 · read at") // else what follows finds the panel that was there

	// The same site again without asking; another, which is none.
	run(t, h, h.openSiteDocs)
	s.WaitForText(t, "blog.example.com · 5 · read at")
	run(t, h, func() error { return h.showSiteDocs("nowhere.example.com") })
	s.WaitForText(t, "nowhere.example.com · the read failed")
	s.WaitForText(t, "Nothing here that you may see.")
}

// TestALevelGoesToTheSiteItWasAskedOf: Level and Share ask about a node of
// the site on screen and send the answer off the loop. The answer goes to
// the site the question was asked of, whatever site is on screen by then:
// with another site shown that has the same paths, the first site's nodes
// change and the other's are asked nothing.
func TestALevelGoesToTheSiteItWasAskedOf(t *testing.T) {
	f := newFakeClient()
	f.site = someSites()
	f.site.nodes["docs.example.com|"] = []site.NodeView{
		{Path: "guide", Kind: site.KindFolder, Visibility: site.Private, Owner: "root"},
		{Path: "diary", Kind: site.KindDoc, Format: site.Markdown, Visibility: site.Private, Owner: "root", Version: 1},
	}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	for _, c := range []struct {
		ask    func() error
		answer string
		sent   string // what the client is asked
		said   string
	}{
		{func() error { return h.siteDocShare(2) }, "ann", `doc-set blog.example.com "" diary level="" share=[ann]`, "diary is shared with ann"},
		{func() error { return h.siteDocLevel(2) }, "internal", `doc-set blog.example.com "" diary level="internal" share=kept`, "diary is internal now"},
		{func() error { return h.siteDocLevel(0) }, "internal", `folder-set blog.example.com guide level="internal" share=kept`, "guide is internal now"},
	} {
		run(t, h, func() error { return h.showSiteDocs("blog.example.com") })
		s.WaitForText(t, "blog.example.com · 5 · read at")
		run(t, h, c.ask) // the question, of the blog's node
		run(t, h, func() error { return h.showSiteDocs("docs.example.com") })
		s.WaitFor(t, "the other site's documents, behind the question", func(string) bool {
			return onLoop(h, func() bool { return h.sit.host == "docs.example.com" && h.sit.docsRead })
		})
		run(t, h, func() error { return h.prompted(c.answer) }) // the answer, with the other site on screen
		s.WaitFor(t, c.sent, func(string) bool { return slices.Contains(f.siteAsks(), c.sent) })
		s.WaitForText(t, c.said)
	}
	for _, ask := range f.siteAsks() {
		if strings.Contains(ask, "-set docs.example.com") {
			t.Errorf("the other site was asked: %s", ask)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.site.nodes["docs.example.com|"] {
		if n.Visibility != site.Private {
			t.Errorf("the other site's %s is %s now", n.Path, n.Visibility)
		}
	}
}
