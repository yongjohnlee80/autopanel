package ui

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"

	"github.com/yongjohnlee80/autopanel/core/site"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// Sites › Sites: the sites on the left, the selected one on the right: where
// its builds are, its content host, what it holds. An administrator's.
//
// Sites › Documents: a site's folders and documents, a folder at a time, with
// each one's level; the selected one's details say who reads it and where.
// What is changed here is what its owner may change without publishing it
// again: its level, its share list, its passphrase. A document's text is
// published from AutoDoc, never typed here.
//
// Decision: docs/decisions/site.md

// siteRow is a site as the panel shows it: what site.list says of it, and
// what site.get and site.status add.
type siteRow struct {
	site.SiteView
	content string      // its content host, "" for none
	title   string      // its configured title
	theme   string      // the theme its configuration names
	status  site.Status // where its builds are
}

// sitesState is the two panels' state.
type sitesState struct {
	model *tuidecl.ListModel // App.sites
	list  []siteRow
	read  bool
	err   error
	at    int

	docs     *tuidecl.ListModel // App.siteDocs
	host     string             // the site whose documents are shown
	path     string             // the folder shown; "" is the site's root
	nodes    []site.NodeView
	docsRead bool
	docsErr  error
	docAt    int
}

func newSitesState() sitesState {
	return sitesState{
		model: tuidecl.NewListModel("key", "host", "documents", "state"),
		docs:  tuidecl.NewListModel("key", "name", "level", "owner"),
	}
}

func (s *sitesState) state() map[string]any {
	return map[string]any{
		"App.sites":         s.model,
		"App.sitesTitle":    "",
		"App.siteDetail":    "",
		"App.siteDocs":      s.docs,
		"App.siteDocsTitle": "",
		"App.siteDocDetail": "",
	}
}

// --- the sites -------------------------------------------------------------------

// openSites is Sites › Sites.
func (h *host) openSites() error {
	h.loadSites()
	return h.openPanel("sites")
}

// loadSites reads the sites, and of each its configuration and where its
// builds are, off the loop.
func (h *host) loadSites() {
	var rows []siteRow
	h.background(func(ctx context.Context) error {
		list, err := h.client.Sites(ctx)
		if err != nil {
			return err
		}
		for _, v := range list {
			row := siteRow{SiteView: v}
			if cfg, err := h.client.SiteGet(ctx, v.Host); err == nil {
				row.content, row.title, row.theme = cfg.ContentHost, cfg.Config.Title, cfg.Config.Theme
			}
			if st, err := h.client.SiteStatus(ctx, v.Host); err == nil {
				row.status = st
			}
			rows = append(rows, row)
		}
		return nil
	}, func(err error) {
		s := &h.sit
		s.err = err
		if err == nil {
			s.list, s.read = rows, true
			out := make([]tuidecl.Row, 0, len(rows))
			for _, r := range rows {
				out = append(out, tuidecl.Row{"key": r.Host, "host": r.Host, "documents": strconv.Itoa(r.Documents), "state": h.siteStateWord(r.status)})
			}
			s.model.Reset(out)
		}
		h.renderSites()
	})
}

// siteStateWord is where a site's builds are, in a word for the list.
func (h *host) siteStateWord(st site.Status) string {
	switch st.State {
	case site.BuildWaiting, site.BuildBuilding, site.BuildLive, site.BuildFailed, "down":
		return h.tr("autopanel.value.sites." + st.State)
	}
	return h.tr("autopanel.value.sites.none")
}

// renderSites puts the sites panel's title and details on screen.
func (h *host) renderSites() {
	s := &h.sit
	title := h.tr("autopanel.title.list.sites")
	switch {
	case errors.Is(s.err, auth.ErrForbidden):
		title = h.trf("autopanel.title.list.failed", title, h.tr("autopanel.notice.sites.forbidden"))
	case s.err != nil:
		title = h.trf("autopanel.title.list.failed", title, s.err.Error())
	case s.read:
		title = h.trf("autopanel.title.list.count", title, len(s.list), time.Now().Format("15:04:05"))
	}
	_ = h.p.SetMany(map[string]any{"App.sitesTitle": title, "App.siteDetail": h.siteDetailAt(s.at)})
}

func (h *host) siteAt(row int) (siteRow, bool) {
	if row < 0 || row >= len(h.sit.list) {
		return siteRow{}, false
	}
	return h.sit.list[row], true
}

func (h *host) siteDetailAt(row int) string {
	r, ok := h.siteAt(row)
	if !ok {
		return h.tr("autopanel.label.sites.empty")
	}
	content := h.tr("autopanel.value.sites.noContent")
	if r.content != "" {
		content = r.content
	}
	state := h.siteStateWord(r.status)
	if r.status.Build > 0 {
		state += ", " + h.trf("autopanel.value.sites.build", r.status.Build, r.status.LiveBuild)
	}
	pairs := [][2]string{
		{"autopanel.label.sites.title", orDash(r.title)},
		{"autopanel.label.sites.content", content},
		{"autopanel.label.sites.theme", orDash(r.theme)},
		{"autopanel.label.sites.documents", strconv.Itoa(r.Documents)},
		{"autopanel.label.sites.state", state},
	}
	if r.status.BuiltAt > 0 {
		pairs = append(pairs, [2]string{"autopanel.label.sites.built", minute(r.status.BuiltAt)})
	}
	pairs = append(pairs, [2]string{"autopanel.label.sites.reading", h.trf("autopanel.value.sites.reading", r.Host)})
	out := r.Host + "\n\n" + facts(h, pairs...)
	if r.status.Error != "" {
		out += "\n\n" + h.tr("autopanel.label.sites.error") + "\n" + r.status.Error
	}
	return out
}

// siteMoved is the sites list's cursor moved.
func (h *host) siteMoved(row int) error {
	h.sit.at = row
	return h.p.Set("App.siteDetail", h.siteDetailAt(row))
}

// siteErr is why a site's verb was refused, in the panel's words.
func (h *host) siteErr(err error) string {
	switch {
	case errors.Is(err, site.ErrBadHost):
		return h.tr("autopanel.notice.sites.badHost")
	case errors.Is(err, site.ErrHostTaken), errors.Is(err, site.ErrSiteExists):
		return h.tr("autopanel.notice.sites.hostTaken")
	case errors.Is(err, site.ErrNoContentHost):
		return h.tr("autopanel.notice.sites.contentInUse")
	case errors.Is(err, site.ErrNoSite):
		return h.tr("autopanel.notice.sites.noSuch")
	case errors.Is(err, auth.ErrForbidden):
		return h.tr("autopanel.notice.sites.forbidden")
	}
	return h.trf("autopanel.notice.app.error", err.Error())
}

// addSite is Add in the sites panel: a host name is asked, and the site made.
func (h *host) addSite() error {
	return h.prompt("autopanel.title.prompt.siteAdd", "autopanel.label.prompt.siteAdd", "", func(text string) error {
		name := strings.ToLower(strings.TrimSpace(text))
		if h.busy {
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.SiteAdd(ctx, name) }, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.siteErr(err))
				return
			}
			h.promptDone()
			h.say(h.trf("autopanel.notice.sites.added", name))
			h.loadSites()
		})
		return nil
	})
}

// siteContentHost is Content host in the sites panel: the host html
// documents that run their scripts are served from; empty takes it away.
func (h *host) siteContentHost(row int) error {
	r, ok := h.siteAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.sites.none"))
		return nil
	}
	return h.prompt("autopanel.title.prompt.siteContent", "autopanel.label.prompt.siteContent", r.content, func(text string) error {
		content := strings.ToLower(strings.TrimSpace(text))
		if h.busy {
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.SiteSetContentHost(ctx, r.Host, content) }, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.siteErr(err))
				return
			}
			h.promptDone()
			if content == "" {
				h.say(h.trf("autopanel.notice.sites.contentCleared", r.Host))
			} else {
				h.say(h.trf("autopanel.notice.sites.contentSet", r.Host, content))
			}
			h.loadSites()
		})
		return nil
	})
}

// removeSite asks before removing the site at row with all it holds.
func (h *host) removeSite(row int) error {
	r, ok := h.siteAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.sites.none"))
		return nil
	}
	return h.ask("autopanel.title.confirm.removeSite", h.trf("autopanel.question.sites.remove", r.Host, r.Documents), func() error {
		h.change(func(ctx context.Context) error { return h.client.SiteRemove(ctx, r.Host) }, func() {
			h.say(h.trf("autopanel.notice.sites.removed", r.Host))
			if h.sit.host == r.Host {
				h.sit.host, h.sit.path, h.sit.nodes, h.sit.docsRead = "", "", nil, false
				h.sit.docs.Reset(nil)
				h.renderSiteDocs()
			}
			h.loadSites()
		})
		return nil
	})
}

// --- a site's folders and documents ----------------------------------------------

// openSiteDocsAt is Documents in the sites panel: the selected site's.
func (h *host) openSiteDocsAt(row int) error {
	r, ok := h.siteAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.sites.none"))
		return nil
	}
	return h.showSiteDocs(r.Host)
}

// openSiteDocs is Sites › Documents. It shows the site the documents panel
// last showed, or the sites panel's selected one; with neither, it asks for
// the site's host: whoever may publish need not be allowed to list the sites.
func (h *host) openSiteDocs() error {
	if h.sit.host != "" {
		return h.showSiteDocs(h.sit.host)
	}
	if r, ok := h.siteAt(h.sit.at); ok {
		return h.showSiteDocs(r.Host)
	}
	return h.prompt("autopanel.title.prompt.siteHost", "autopanel.label.prompt.siteHost", "", func(text string) error {
		name := strings.ToLower(strings.TrimSpace(text))
		if name == "" {
			h.promptRefused(h.tr("autopanel.notice.sites.badHost"))
			return nil
		}
		h.promptDone()
		return h.showSiteDocs(name)
	})
}

func (h *host) showSiteDocs(name string) error {
	s := &h.sit
	if s.host != name {
		s.host, s.path, s.docAt, s.nodes, s.docsRead = name, "", 0, nil, false
		s.docs.Reset(nil)
	}
	h.loadSiteDocs()
	return h.openPanel("siteDocs")
}

// loadSiteDocs reads the folder shown, off the loop.
func (h *host) loadSiteDocs() {
	s := &h.sit
	name, at := s.host, s.path
	if name == "" {
		h.renderSiteDocs()
		return
	}
	var nodes []site.NodeView
	h.background(func(ctx context.Context) error {
		var err error
		nodes, err = h.client.SiteNodes(ctx, name, at)
		return err
	}, func(err error) {
		if s.host != name || s.path != at {
			return // another folder was opened meanwhile
		}
		s.docsErr = err
		if err == nil {
			s.nodes, s.docsRead = nodes, true
			rows := make([]tuidecl.Row, 0, len(nodes))
			for _, n := range nodes {
				rows = append(rows, tuidecl.Row{"key": n.Path, "name": nodeName(n), "level": n.Visibility, "owner": n.Owner})
			}
			s.docs.Reset(rows)
			if s.docAt >= len(nodes) {
				s.docAt = max(len(nodes)-1, 0)
			}
		}
		h.renderSiteDocs()
	})
}

// nodeName is a node's own name in its folder: a folder's ends in a slash.
func nodeName(n site.NodeView) string {
	name := n.Path
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	if n.Kind == site.KindFolder {
		name += "/"
	}
	return name
}

// renderSiteDocs puts the documents panel's title and details on screen.
func (h *host) renderSiteDocs() {
	s := &h.sit
	where := s.host
	if s.path != "" {
		where += "/" + s.path
	}
	title := h.tr("autopanel.title.list.siteDocs")
	switch {
	case s.host == "":
	case s.docsErr != nil:
		title = h.trf("autopanel.title.list.failed", where, h.siteDocErr(s.docsErr, where))
	case s.docsRead:
		title = h.trf("autopanel.title.list.count", where, len(s.nodes), time.Now().Format("15:04:05"))
	default:
		title = where
	}
	_ = h.p.SetMany(map[string]any{"App.siteDocsTitle": title, "App.siteDocDetail": h.siteDocDetailAt(s.docAt)})
}

func (h *host) siteDocAt(row int) (site.NodeView, bool) {
	if row < 0 || row >= len(h.sit.nodes) {
		return site.NodeView{}, false
	}
	return h.sit.nodes[row], true
}

func (h *host) siteDocDetailAt(row int) string {
	n, ok := h.siteDocAt(row)
	if !ok {
		return h.tr("autopanel.label.docs.empty")
	}
	kind := h.tr("autopanel.value.docs.folder")
	if n.Kind != site.KindFolder {
		kind = h.trf("autopanel.value.docs.doc", n.Format)
	}
	read := "autopanel.value.docs.readHeld"
	switch n.Visibility {
	case site.Public:
		read = "autopanel.value.docs.readPublic"
	case site.Protected:
		read = "autopanel.value.docs.readProtected"
	}
	pairs := [][2]string{
		{"autopanel.label.docs.address", n.Path},
		{"autopanel.label.docs.kind", kind},
		{"autopanel.label.docs.level", h.tr(levelMessage(n.Visibility))},
		{"autopanel.label.docs.owner", orDash(n.Owner)},
	}
	if n.Title != "" {
		pairs = append(pairs, [2]string{"autopanel.label.docs.titleOf", n.Title})
	}
	if n.Kind != site.KindFolder {
		pairs = append(pairs, [2]string{"autopanel.label.docs.version", strconv.FormatInt(n.Version, 10)})
	}
	pairs = append(pairs, [2]string{"autopanel.label.docs.read", h.trf(read, h.sit.host, n.Path)})
	return nodeName(n) + "\n\n" + facts(h, pairs...)
}

// levelMessage is the message that says what a level means.
func levelMessage(level string) string {
	switch level {
	case site.Public:
		return "autopanel.value.docs.levelPublic"
	case site.Protected:
		return "autopanel.value.docs.levelProtected"
	case site.Internal:
		return "autopanel.value.docs.levelInternal"
	}
	return "autopanel.value.docs.levelPrivate"
}

// siteDocMoved is the documents list's cursor moved.
func (h *host) siteDocMoved(row int) error {
	h.sit.docAt = row
	return h.p.Set("App.siteDocDetail", h.siteDocDetailAt(row))
}

// siteDocOpen is Open: into the folder at row. A document has nothing in it.
func (h *host) siteDocOpen(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	if n.Kind != site.KindFolder {
		h.say(h.trf("autopanel.notice.docs.notAFolder", n.Path))
		return nil
	}
	s := &h.sit
	s.path, s.docAt, s.nodes, s.docsRead = n.Path, 0, nil, false
	s.docs.Reset(nil)
	h.loadSiteDocs()
	return nil
}

// siteDocUp is Up: the folder above the one shown.
func (h *host) siteDocUp() error {
	s := &h.sit
	if s.path == "" {
		h.say(h.tr("autopanel.notice.docs.atRoot"))
		return nil
	}
	parent := ""
	if i := strings.LastIndexByte(s.path, '/'); i >= 0 {
		parent = s.path[:i]
	}
	s.path, s.docAt, s.nodes, s.docsRead = parent, 0, nil, false
	s.docs.Reset(nil)
	h.loadSiteDocs()
	return nil
}

// siteDocErr is why a folder's or a document's verb was refused, in the
// panel's words; name is what it was asked of.
func (h *host) siteDocErr(err error, name string) string {
	switch {
	case errors.Is(err, site.ErrNotYours):
		return h.trf("autopanel.notice.docs.notYours", name)
	case errors.Is(err, site.ErrBadLevel):
		return h.tr("autopanel.notice.docs.badLevel")
	case errors.Is(err, site.ErrMixedLevels):
		return h.tr("autopanel.notice.docs.mixed")
	case errors.Is(err, site.ErrActiveHeld):
		return h.tr("autopanel.notice.docs.activeHeld")
	case errors.Is(err, site.ErrBadShare):
		return h.tr("autopanel.notice.docs.badShare")
	case errors.Is(err, site.ErrNoUser):
		return h.tr("autopanel.notice.docs.noUser")
	case errors.Is(err, site.ErrWeakPassphrase):
		return h.tr("autopanel.notice.docs.weakPassphrase")
	case errors.Is(err, site.ErrNotProtected):
		return h.tr("autopanel.notice.docs.notProtected")
	case errors.Is(err, site.ErrNotEmpty):
		return h.tr("autopanel.notice.docs.notEmpty")
	case errors.Is(err, site.ErrNotFound):
		return h.trf("autopanel.notice.docs.gone", name)
	}
	return h.siteErr(err)
}

// docKey names a document for the client: its folder's path and its slug.
func docKey(n site.NodeView) (folder, slug string) {
	if i := strings.LastIndexByte(n.Path, '/'); i >= 0 {
		return n.Path[:i], n.Path[i+1:]
	}
	return "", n.Path
}

// setNode changes the level or share list of a folder or a document of the
// site name. It runs off the loop, so the site is given to it: the one on
// screen may be another by the time it runs.
func (h *host) setNode(ctx context.Context, name string, n site.NodeView, level string, share *[]string) error {
	if n.Kind == site.KindFolder {
		_, err := h.client.SiteFolderSet(ctx, name, n.Path, level, share)
		return err
	}
	folder, slug := docKey(n)
	_, err := h.client.SiteDocSet(ctx, name, folder, slug, level, share)
	return err
}

// siteDocLevel is Level: one of the four is asked, and set.
func (h *host) siteDocLevel(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	name := h.sit.host // the site the question is asked of
	return h.prompt("autopanel.title.prompt.siteLevel", "autopanel.label.prompt.siteLevel", n.Visibility, func(text string) error {
		level := strings.ToLower(strings.TrimSpace(text))
		if !site.ValidLevel(level) {
			h.promptRefused(h.tr("autopanel.notice.docs.badLevel"))
			return nil
		}
		if h.busy {
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.setNode(ctx, name, n, level, nil) }, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.siteDocErr(err, n.Path))
				return
			}
			h.promptDone()
			h.say(h.trf("autopanel.notice.docs.levelSet", n.Path, level))
			h.loadSiteDocs()
		})
		return nil
	})
}

// siteDocShare is Share: the members a private folder or document is shared
// with, by name; none shares it with nobody.
func (h *host) siteDocShare(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	name := h.sit.host // the site the question is asked of
	return h.prompt("autopanel.title.prompt.siteShare", "autopanel.label.prompt.siteShare", "", func(text string) error {
		names := []string{}
		for _, part := range strings.Split(text, ",") {
			if part = strings.TrimSpace(part); part != "" {
				names = append(names, part)
			}
		}
		if h.busy {
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.setNode(ctx, name, n, "", &names) }, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.siteDocErr(err, n.Path))
				return
			}
			h.promptDone()
			if len(names) == 0 {
				h.say(h.trf("autopanel.notice.docs.shareCleared", n.Path))
			} else {
				h.say(h.trf("autopanel.notice.docs.shareSet", n.Path, strings.Join(names, ", ")))
			}
			h.loadSiteDocs()
		})
		return nil
	})
}

// siteDocProtect is Passphrase: the passphrase that opens a protected folder
// or document is asked, never shown, and set.
func (h *host) siteDocProtect(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	if n.Visibility != site.Protected {
		h.say(h.tr("autopanel.notice.docs.notProtected"))
		return nil
	}
	name := h.sit.host
	err := h.askSecret(h.tr("autopanel.title.prompt.sitePassphrase"), h.trf("autopanel.label.prompt.sitePassphrase", n.Path), func(pass string) {
		h.background(func(ctx context.Context) error { return h.client.SiteProtect(ctx, name, n.Path, pass) }, func(err error) {
			h.busy = false
			if err != nil {
				_ = h.p.SetMany(map[string]any{"App.secretError": h.siteDocErr(err, n.Path), "App.secretErrorShown": true})
				return
			}
			h.secretAnswered(nil, func() { h.say(h.trf("autopanel.notice.docs.protected", n.Path)) })
		})
	})
	h.secretShort = "autopanel.notice.docs.weakPassphrase"
	return err
}

// siteDocUnprotect asks before taking a protected node's passphrase away.
func (h *host) siteDocUnprotect(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	if n.Visibility != site.Protected {
		h.say(h.tr("autopanel.notice.docs.notProtected"))
		return nil
	}
	name := h.sit.host
	return h.ask("autopanel.title.confirm.unprotect", h.trf("autopanel.question.docs.unprotect", n.Path), func() error {
		h.siteDocChange(n, func(ctx context.Context) error { return h.client.SiteUnprotect(ctx, name, n.Path) }, func() {
			h.say(h.trf("autopanel.notice.docs.unprotected", n.Path))
		})
		return nil
	})
}

// siteDocRemove asks before removing the folder or the document at row.
func (h *host) siteDocRemove(row int) error {
	n, ok := h.siteDocAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.docs.none"))
		return nil
	}
	name := h.sit.host
	question := h.trf("autopanel.question.docs.removeDoc", n.Path)
	if n.Kind == site.KindFolder {
		question = h.trf("autopanel.question.docs.removeFolder", n.Path)
	}
	return h.ask("autopanel.title.confirm.removeNode", question, func() error {
		h.siteDocChange(n, func(ctx context.Context) error {
			if n.Kind == site.KindFolder {
				return h.client.SiteFolderRemove(ctx, name, n.Path)
			}
			folder, slug := docKey(n)
			return h.client.SiteDocRemove(ctx, name, folder, slug)
		}, func() {
			h.say(h.trf("autopanel.notice.docs.removed", n.Path))
			h.loadSiteDocs()
		})
		return nil
	})
}

// siteDocChange runs a change of n off the loop and says why it was refused,
// in the panel's words; done runs when it was made.
func (h *host) siteDocChange(n site.NodeView, call func(ctx context.Context) error, done func()) {
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return
	}
	h.busy = true
	h.background(call, func(err error) {
		h.busy = false
		if err != nil {
			if expired(err) {
				h.failed(err)
				return
			}
			h.say(h.siteDocErr(err, n.Path))
			return
		}
		done()
	})
}
