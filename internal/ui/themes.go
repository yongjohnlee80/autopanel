package ui

import (
	"context"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/core/site"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// Sites › Themes: the owner's themes this host keeps, with the sites that use
// each. Add takes a folder of the host from the file browser (browse.go), and
// a theme added again under its name replaces the one there. A site's theme is
// chosen in Sites › Sites. An administrator's.
//
// Decision: docs/decisions/site.md#a-theme-is-the-hosts-and-a-site-names-it

// themesState is the panel's state.
type themesState struct {
	model *tuidecl.ListModel // App.siteThemes
	list  []site.Theme
	read  bool
	err   error
	at    int

	choices *tuidecl.ListModel // App.siteThemeChoices: the themes a site may have
	names   []string           // the same, by name
	of      string             // the site that is asked about
}

func newThemesState() themesState {
	return themesState{model: tuidecl.NewListModel("key", "name", "files", "size", "sites"), choices: tuidecl.NewListModel("key", "mark", "name", "whose")}
}

func (t *themesState) state() map[string]any {
	return map[string]any{"App.siteThemes": t.model, "App.siteThemesTitle": "", "App.siteThemeDetail": "",
		"App.siteThemeChoices": t.choices, "App.siteThemeAsk": "", "App.siteThemeAt": 0}
}

// openSiteThemes is Sites › Themes.
func (h *host) openSiteThemes() error {
	h.loadSiteThemes()
	return h.openPanel("siteThemes")
}

func (h *host) loadSiteThemes() {
	var list []site.Theme
	h.background(func(ctx context.Context) (err error) {
		list, err = h.client.SiteThemes(ctx)
		return err
	}, func(err error) {
		t := &h.thm
		t.err = err
		if err == nil {
			t.list, t.read = list, true
			t.at = max(0, min(t.at, len(list)-1))
			out := make([]tuidecl.Row, 0, len(list))
			for _, v := range list {
				out = append(out, tuidecl.Row{"key": v.Name, "name": v.Name, "files": strconv.Itoa(v.Files), "size": bytesText(uint64(max(v.Bytes, 0))), "sites": strconv.Itoa(len(v.Sites))})
			}
			t.model.Reset(out)
		}
		h.renderSiteThemes()
	})
}

func (h *host) renderSiteThemes() {
	t := &h.thm
	title := h.tr("autopanel.title.list.themes")
	switch {
	case errors.Is(t.err, auth.ErrForbidden):
		title = h.trf("autopanel.title.list.failed", title, h.tr("autopanel.notice.themes.forbidden"))
	case t.err != nil:
		title = h.trf("autopanel.title.list.failed", title, t.err.Error())
	case t.read:
		title = h.trf("autopanel.title.list.count", title, len(t.list), time.Now().Format("15:04:05"))
	}
	_ = h.p.SetMany(map[string]any{"App.siteThemesTitle": title, "App.siteThemeDetail": h.siteThemeDetailAt(t.at)})
}

func (h *host) siteThemeAt(row int) (site.Theme, bool) {
	if row < 0 || row >= len(h.thm.list) {
		return site.Theme{}, false
	}
	return h.thm.list[row], true
}

func (h *host) siteThemeDetailAt(row int) string {
	v, ok := h.siteThemeAt(row)
	if !ok {
		return h.tr("autopanel.label.themes.empty")
	}
	sites := h.tr("autopanel.value.themes.unused")
	if len(v.Sites) > 0 {
		sites = strings.Join(v.Sites, ", ")
	}
	return v.Name + "\n\n" + facts(h,
		[2]string{"autopanel.label.themes.files", h.trf("autopanel.value.themes.files", v.Files, bytesText(uint64(max(v.Bytes, 0))))},
		[2]string{"autopanel.label.themes.at", minute(v.At)},
		[2]string{"autopanel.label.themes.sites", sites}) + "\n\n" + h.tr("autopanel.label.themes.again")
}

// siteThemeMoved is the list's cursor moved.
func (h *host) siteThemeMoved(row int) error {
	h.thm.at = row
	return h.p.Set("App.siteThemeDetail", h.siteThemeDetailAt(row))
}

// themeErr is why a theme's verb was refused, in the panel's words; what is
// wrong in a folder, or which sites use a theme, is the daemon's to say.
func (h *host) themeErr(err error) string {
	detail := themeDetail(err)
	switch {
	case errors.Is(err, site.ErrThemeName):
		return h.tr("autopanel.notice.themes.badName")
	case errors.Is(err, site.ErrThemeBad):
		return h.trf("autopanel.notice.themes.bad", detail)
	case errors.Is(err, site.ErrThemeUsed):
		return h.trf("autopanel.notice.themes.used", detail)
	case errors.Is(err, site.ErrNoTheme):
		return h.tr("autopanel.notice.themes.noSuch")
	case errors.Is(err, auth.ErrForbidden):
		return h.tr("autopanel.notice.themes.forbidden")
	}
	return h.trf("autopanel.notice.app.error", err.Error())
}

// themeDetail is what the daemon said beside the error: after the message its
// code names, which the client keeps in brackets behind the error (app/ui.go).
// Of a theme that is used it is the sites alone.
func themeDetail(err error) string {
	said := err.Error()
	if _, in, ok := strings.Cut(said, " ("); ok && strings.HasSuffix(in, ")") {
		said = strings.TrimSuffix(in, ")")
	} else if _, after, ok := strings.Cut(said, ": "); ok { // "site: "
		said = after
	}
	if errors.Is(err, site.ErrThemeUsed) {
		if i := strings.LastIndex(said, ": "); i >= 0 {
			return said[i+2:]
		}
		return said
	}
	_, detail, ok := strings.Cut(said, ": ")
	if !ok {
		return said
	}
	return detail
}

// addSiteTheme is Add in the themes panel: the file browser, for a theme.
func (h *host) addSiteTheme() error { return h.openBrowser(browseTheme) }

// themeFolder is the folder a theme is taken from: the one shown when it is
// laid out as a theme is, else the one under the cursor, else the one shown.
func themeFolder(l services.Listing, rows []browseRow, at int) string {
	laidOut := slices.ContainsFunc(l.Entries, func(e services.Entry) bool { return e.Kind == "dir" && e.Name == "layouts" })
	if !laidOut && at >= 0 && at < len(rows) && !rows[at].up && rows[at].entry.Kind == "dir" {
		return path.Join(l.Path, rows[at].entry.Name)
	}
	return l.Path
}

// takeTheme asks the theme's name, its folder's first, and puts it in.
func (h *host) takeTheme(from string) error {
	return h.prompt("autopanel.title.prompt.themeAdd", "autopanel.label.prompt.themeAdd", strings.ToLower(path.Base(from)), func(name string) error {
		if name = strings.TrimSpace(name); name == "" {
			name = strings.ToLower(path.Base(from))
		}
		if h.busy {
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		var got site.Theme
		h.background(func(ctx context.Context) (err error) {
			got, err = h.client.SiteThemePut(ctx, name, from)
			return err
		}, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.themeErr(err))
				return
			}
			h.promptDone()
			_ = h.p.Call("browseDialog", "close")
			h.say(h.trf("autopanel.notice.themes.added", got.Name, got.Files, len(got.Sites)))
			h.loadSiteThemes()
		})
		return nil
	})
}

// removeSiteTheme asks before removing the theme at row. One that a site uses
// is refused by the daemon, which names the sites.
func (h *host) removeSiteTheme(row int) error {
	v, ok := h.siteThemeAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.themes.none"))
		return nil
	}
	return h.ask("autopanel.title.confirm.removeTheme", h.trf("autopanel.question.themes.remove", v.Name), func() error {
		if h.busy {
			h.say(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.SiteThemeRemove(ctx, v.Name) }, func(err error) {
			h.busy = false
			if err != nil {
				h.say(h.themeErr(err))
			} else {
				h.say(h.trf("autopanel.notice.themes.removed", v.Name))
			}
			h.loadSiteThemes()
		})
		return nil
	})
}

// siteTheme is Theme in the sites panel: the kit's themes and this host's in a
// list, the site's own marked. They are read first; a question opened while
// they are is the newer one, and this is dropped.
func (h *host) siteTheme(row int) error {
	r, ok := h.siteAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.sites.none"))
		return nil
	}
	h.asked++
	asked := h.asked
	var own []site.Theme
	h.background(func(ctx context.Context) (err error) {
		own, err = h.client.SiteThemes(ctx)
		return err
	}, func(err error) {
		switch {
		case asked != h.asked:
			return
		case err != nil:
			h.say(h.themeErr(err))
			return
		}
		t := &h.thm
		t.of, t.names = r.Host, slices.Clone(site.Themes)
		for _, v := range own {
			t.names = append(t.names, v.Name)
		}
		rows, at := make([]tuidecl.Row, 0, len(t.names)), 0
		for i, name := range t.names {
			mark, whose := "", h.tr("autopanel.value.themes.kit")
			if i >= len(site.Themes) {
				whose = h.tr("autopanel.value.themes.own")
			}
			if name == r.theme {
				mark, at = "●", i
			}
			rows = append(rows, tuidecl.Row{"key": name, "mark": mark, "name": name, "whose": whose})
		}
		t.choices.Reset(rows)
		_ = h.p.SetMany(map[string]any{"App.siteThemeAsk": h.trf("autopanel.label.prompt.siteTheme", r.Host), "App.siteThemeAt": -1})
		_ = h.p.Set("App.siteThemeAt", at)
		if err := h.p.Call("siteThemeDialog", "open"); err != nil {
			h.failed(err)
		}
	})
	return nil
}

// siteThemeChosen is a theme taken in that list.
func (h *host) siteThemeChosen(row int) error {
	t := &h.thm
	if row < 0 || row >= len(t.names) {
		return nil
	}
	of, name := t.of, t.names[row]
	_ = h.p.Call("siteThemeDialog", "close")
	h.change(func(ctx context.Context) error { return h.client.SiteSetTheme(ctx, of, name) }, func() {
		h.say(h.trf("autopanel.notice.themes.set", of, name))
		h.loadSites()
		h.loadSiteThemes() // who uses which
	})
	return nil
}
