package ui

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"
	"github.com/yongjohnlee80/golib/tui/widget/core"

	"github.com/yongjohnlee80/autopanel/core/mail"
)

// THE DOCK — the menu bar's corner, as AutoDoc's: an icon for each widget of
// the main screen, then one for each panel that is open, hidden or not. A
// click hides what is shown and shows what is hidden; a hidden one's icon is
// dimmed. Hidden is golib's window minimize: a panel keeps what it holds and
// its Closed hook does not run; a widget gives its tile to the ones beside it
// and is not read while hidden.
//
// The widgets tile the main screen (golib's TileManager): each is a TilePanel
// at an edge, at a size, which Alt-drags move and resize. Where each is, is
// kept for the session (App.<widget>Edge and App.<widget>Size), so a theme's
// reload keeps it; the daemon's preferences hold only the theme and the
// language.
//
// Decision: docs/decisions/ui.md#the-dock-replaces-the-taskbar

// panelSpec is a panel the menus open: its window key, its id in Main.qml,
// the view in it that takes the keyboard, its dock icon and its title's
// message.
type panelSpec struct {
	key, id, view, icon, title string
}

// panelSpecs are the panels, in the dock's order.
var panelSpecs = []panelSpec{
	{"stacks", "stacksPanel", "stacksTable", "▥", "autopanel.title.panel.stacks"},
	{"routes", "routesPanel", "routesTable", "⇄", "autopanel.title.panel.routes"},
	{"domains", "domainsPanel", "domainsTable", "◎", "autopanel.title.panel.domains"},
	{"forwards", "forwardsPanel", "forwardsTable", "⇉", "autopanel.title.panel.forwards"},
	{"tunnels", "tunnelsPanel", "tunnelsTable", "⇄", "autopanel.title.panel.tunnels"},
	{"sites", "sitesPanel", "sitesTable", "◈", "autopanel.title.panel.sites"},
	{"siteThemes", "siteThemesPanel", "siteThemesTable", "◐", "autopanel.title.panel.themes"},
	{"siteDocs", "siteDocsPanel", "siteDocsTable", "▤", "autopanel.title.panel.siteDocs"},
	{"users", "usersPanel", "usersTable", "☻", "autopanel.title.panel.users"},
	{"drives", "drivesPanel", "drivesTable", "▣", "autopanel.title.panel.drives"},
	{"tokens", "tokensPanel", "tokensTable", "⚿", "autopanel.title.panel.tokens"},
	{"mailDomains", "mailDomainsPanel", "mailDomainsTable", "✉", "autopanel.title.panel.mailDomains"},
	{"mailAccounts", "mailAccountsPanel", "mailAccountsTable", "☺", "autopanel.title.panel.mailAccounts"},
	{"mailServer", "mailServerPanel", "mailServerTable", "⚙", "autopanel.title.panel.mailServer"},
	{"certList", "certListPanel", "certListTable", "❖", "autopanel.title.panel.certs"},
	{"metrics", "metricsPanel", "metricsTable", "∿", "autopanel.title.panel.metrics"},
	{"audit", "auditPanel", "auditTable", "☰", "autopanel.title.panel.audit"},
	{"logins", "loginsPanel", "loginsTable", "⊙", "autopanel.title.panel.logins"},
	{"ports", "portsPanel", "portsTable", "⊞", "autopanel.title.panel.ports"},
	{"memory", "memoryPanel", "memoryTable", "▥", "autopanel.title.panel.memory"},
	{"firewall", "firewallPanel", "firewallTable", "▦", "autopanel.title.panel.firewall"},
	{"checks", "checksPanel", "checksTable", "✓", "autopanel.title.panel.checks"},
	{"stackLogs", "stackLogsPanel", "stackLogsTable", "¶", "autopanel.title.panel.stackLog"},
	{"terminal", "terminalPanel", "terminalView", "❯", "autopanel.title.panel.terminal"},
}

// panelOf is the panel of a window key.
func panelOf(key string) (panelSpec, bool) {
	i := slices.IndexFunc(panelSpecs, func(s panelSpec) bool { return s.key == key })
	if i < 0 {
		return panelSpec{}, false
	}
	return panelSpecs[i], true
}

// widgetSpec is a widget of the main screen: its tile's id in Main.qml (its
// key), the view in it that takes the keyboard ("" for none), its dock icon,
// its title's message, its App.<name>* sources' name, and where it is tiled
// first: its edge and its size, a percent of its row across that edge.
type widgetSpec struct {
	id, view, icon, title, name string
	edge                        string
	size                        int
	// row is the id in Main.qml of the row it stands in.
	row string
	// away: the widget starts hidden, its icon in the dock: the screen a
	// small terminal shows is full without it.
	away bool
}

// widgetSpecs are the widgets, in the dock's order: as the screen reads, top
// down. Main.qml declares their tiles in the order they take the screen.
var widgetSpecs = []widgetSpec{
	{"hostWidget", "", "◫", "autopanel.title.widget.host", "host", "left", 33, "rowOne", false},
	{"stacksWidget", "stackSummaryTable", "▦", "autopanel.title.widget.stacks", "stacksWidget", "left", 33, "rowOne", false},
	{"networkWidget", "networkTable", "⇅", "autopanel.title.widget.network", "network", "left", 33, "rowTwo", false},
	{"trafficWidget", "trafficTable", "↯", "autopanel.title.widget.traffic", "traffic", "left", 33, "rowTwo", false},
	{"certsWidget", "certsTable", "✓", "autopanel.title.widget.certs", "certs", "left", 33, "rowOne", false},
	{"portsWidget", "portSummaryTable", "⊡", "autopanel.title.widget.ports", "ports", "left", 33, "rowTwo", false},
	{"activityWidget", "activityTable", "≡", "autopanel.title.widget.activity", "activity", "left", 67, "rowThree", false},
	{"mailWidget", "mailQueueTable", "✉", "autopanel.title.widget.mail", "mailWidget", "left", 33, "rowThree", true},
	{"newsWidget", "", "¶", "autopanel.title.widget.news", "news", "left", 33, "rowThree", true},
}

// widgetRows are the main screen's rows, top down: each a tile manager of its
// own in Main.qml, so that every tile of it is of one height and, until a
// border is dragged, of one width. The last widget shown in a row fills it.
var widgetRows = []string{"rowOne", "rowTwo", "rowThree"}

// widgetOf is the widget of a tile's id.
func widgetOf(id string) (widgetSpec, bool) {
	i := slices.IndexFunc(widgetSpecs, func(s widgetSpec) bool { return s.id == id })
	if i < 0 {
		return widgetSpec{}, false
	}
	return widgetSpecs[i], true
}

// tilePlace is where a widget is tiled now: its edge and its size.
type tilePlace struct {
	edge string
	size float64
}

func defaultPlaces() map[string]tilePlace {
	m := make(map[string]tilePlace, len(widgetSpecs))
	for _, w := range widgetSpecs {
		m[w.id] = tilePlace{edge: w.edge, size: float64(w.size)}
	}
	return m
}

// layoutState is the widgets' places and whether each is shown, as sources.
func (h *host) layoutState() map[string]any {
	s := map[string]any{}
	for _, w := range widgetSpecs {
		p := h.place[w.id]
		s["App."+w.name+"Edge"] = p.edge
		s["App."+w.name+"Size"] = p.size
		s["App."+w.name+"Shown"] = !w.away
	}
	for _, row := range widgetRows {
		s["App."+row+"Size"] = 100 / float64(len(widgetRows))
	}
	return s
}

// widgetDocked is a widget's tile re-docked, or swapped: its new edge, kept.
func (h *host) widgetDocked(id, edge string) error {
	w, ok := widgetOf(id)
	if !ok {
		return fmt.Errorf("no widget %q", id)
	}
	p := h.place[id]
	p.edge = edge
	h.place[id] = p
	return h.p.Set("App."+w.name+"Edge", edge)
}

// widgetResized is a widget's border dragged: its new size, kept.
func (h *host) widgetResized(id string, size float64) error {
	w, ok := widgetOf(id)
	if !ok {
		return fmt.Errorf("no widget %q", id)
	}
	h.rowDragged[w.row] = true
	p := h.place[id]
	p.size = size
	h.place[id] = p
	return h.p.Set("App."+w.name+"Size", size)
}

// resetLayout is View › Reset the layout: every widget where it starts, and
// shown or hidden as at the start, Mail by whether it is set up. The widgets
// are built again: a tile manager keeps the order two tiles were swapped to,
// whatever its document says. It reloads the layout, so it runs after the
// handler that asked, as showTheme does.
func (h *host) resetLayout() error {
	h.p.Post(func() {
		layout := withTheme(h.layout, h.theme)
		bare, err := withoutWidgets(layout)
		if err == nil {
			_, err = h.p.Reload(bare)
		}
		if err != nil { // the screen and what is known of it are as they were
			h.failed(err)
			return
		}
		h.place, h.rowDragged = defaultPlaces(), map[string]bool{}
		if _, err := h.p.Reload(layout); err != nil {
			// The screen has no widgets now. A reload after one that failed
			// part-way builds the whole document afresh.
			if _, again := h.p.Reload(layout); again != nil {
				h.failed(errors.Join(err, again))
				return
			}
		}
		if err := h.p.SetMany(h.layoutState()); err != nil {
			h.failed(err)
			return
		}
		h.hideAway()
		h.mailWidgetByHand, h.mailWidgetOffered = false, h.mailWidgetDue
		if h.mailWidgetDue {
			_ = h.p.Call(mailWidgetID, "toggle")
			h.tidyRows()
		}
		h.refreshDock()
		_ = h.panelLeft()
		h.pollNow()
	})
	return nil
}

// widgetsBegin and widgetsEnd are Main.qml's marks around the widgets.
const (
	widgetsBegin = "// <widgets>\n"
	widgetsEnd   = "// </widgets>\n"
)

// withoutWidgets is the layout without what stands between its two marks. A
// layout without exactly one of each, in order, is refused, unchanged.
func withoutWidgets(layout []byte) ([]byte, error) {
	from, to := bytes.Index(layout, []byte(widgetsBegin)), bytes.Index(layout, []byte(widgetsEnd))
	if from < 0 || to < from || bytes.Count(layout, []byte(widgetsBegin)) != 1 || bytes.Count(layout, []byte(widgetsEnd)) != 1 {
		return nil, errors.New("the layout does not mark its widgets")
	}
	return slices.Concat(layout[:from+len(widgetsBegin)], layout[to:]), nil
}

// hideAway hides the widgets that start hidden. Once, when the screen is
// made.
func (h *host) hideAway() {
	for _, w := range widgetSpecs {
		if w.away && !h.hidden(w.id) {
			_ = h.p.Call(w.id, "toggle")
		}
	}
	h.tidyRows()
}

// mailWidgetID and activityID are the two widgets the rows treat apart.
const (
	mailWidgetID = "mailWidget"
	activityID   = "activityWidget"
)

// tidyRows fits the main screen to what is shown. A row with no widget shown
// is hidden, and the rows shown share the height evenly. The widgets shown in
// a row share its width evenly, but Activity, which takes two parts of three
// beside one other. A row whose border was moved by hand keeps its widths.
func (h *host) tidyRows() {
	sizes := map[string]any{}
	var rows []string
	for _, row := range widgetRows {
		var shown []widgetSpec
		for _, w := range widgetSpecs {
			if w.row == row && !h.hidden(w.id) {
				shown = append(shown, w)
			}
		}
		if h.hidden(row) == (len(shown) > 0) {
			_ = h.p.Call(row, "toggle")
		}
		if len(shown) == 0 {
			continue
		}
		rows = append(rows, row)
		if h.rowDragged[row] {
			continue
		}
		for _, w := range shown {
			size := 100 / float64(len(shown))
			if len(shown) == 2 && row == "rowThree" && shown[0].id == activityID {
				size = 200.0 / 3
				if w.id != activityID {
					size = 100.0 / 3
				}
			}
			p := h.place[w.id]
			p.size = size
			h.place[w.id] = p
			sizes["App."+w.name+"Size"] = size
		}
	}
	for _, row := range rows {
		sizes["App."+row+"Size"] = 100 / float64(len(rows))
	}
	_ = h.p.SetMany(sizes)
}

// mailIsSetUp reports whether st says that mail is set up and running.
func mailIsSetUp(st mail.Status) bool { return st.SetUp && st.Bootstrapped != 0 }

// mailSaid takes what the daemon said of mail, whichever read asked:
// it is what Reset the layout goes by. The Mail widget shows by itself once
// mail is set up. It does so once: a person who showed or hid it by hand,
// before or after, has it stay as they left it until Reset. Its callers drop
// the answers of an earlier session.
func (h *host) mailSaid(st mail.Status) {
	if !h.signedIn {
		return
	}
	h.mailWidgetDue = mailIsSetUp(st)
	if h.mailWidgetByHand || h.mailWidgetOffered || !h.mailWidgetDue {
		return
	}
	h.mailWidgetOffered = true
	if !h.hidden(mailWidgetID) || h.p.Call(mailWidgetID, "toggle") != nil {
		return
	}
	h.tidyRows()
	h.refreshDock()
	h.pollNow()
}

// hidden reports whether the window of a panel or a widget is hidden in the
// dock: minimized.
func (h *host) hidden(id string) bool {
	if h.p == nil {
		return false
	}
	c, ok := h.p.Find(id)
	if !ok {
		return false
	}
	w, ok := c.(interface{ WindowBehavior() *core.WindowCore })
	return ok && w.WindowBehavior() != nil && w.WindowBehavior().State().Minimized
}

// shown reports whether a widget is on the screen: signed in, and not hidden.
func (h *host) shown(id string) bool { return h.signedIn && !h.hidden(id) }

// panelShown reports whether a panel is open and not hidden.
func (h *host) panelShown(key string) bool {
	s, ok := panelOf(key)
	return ok && h.panelOpen[key] && !h.hidden(s.id)
}

// refreshDock lists the dock again: the widgets, then the open panels; and
// checks each widget's row of the View menu while it is shown.
func (h *host) refreshDock() {
	if h.p == nil {
		return
	}
	var rows []tuidecl.Row
	checks := map[string]any{}
	for _, w := range widgetSpecs {
		hid := h.hidden(w.id)
		rows = append(rows, tuidecl.Row{"key": w.id, "icon": w.icon, "title": h.tr(w.title), "hidden": hid})
		checks["App."+w.name+"Shown"] = !hid
	}
	for _, s := range panelSpecs {
		if h.panelOpen[s.key] {
			rows = append(rows, tuidecl.Row{"key": s.key, "icon": s.icon, "title": h.tr(s.title), "hidden": h.hidden(s.id)})
		}
	}
	h.dock.Reset(rows)
	_ = h.p.SetMany(checks)
}

// goDock is a dock icon's click: a widget shown is hidden, a hidden one shown;
// a panel shown is hidden and the keyboard goes back to the screen, a hidden
// one is shown and takes the keyboard.
func (h *host) goDock(key string) error {
	if w, ok := widgetOf(key); ok {
		return h.toggleWidget(w)
	}
	s, ok := panelOf(key)
	if !ok {
		return fmt.Errorf("no dock entry %q", key)
	}
	if h.panelShown(key) {
		if err := h.p.Call(s.id, "minimize"); err != nil {
			return err
		}
		h.refreshDock()
		return h.panelLeft()
	}
	return h.openPanel(key)
}

// toggleWidget hides a widget that is shown, and shows one that is hidden,
// reading it at once.
func (h *host) toggleWidget(w widgetSpec) error {
	if err := h.p.Call(w.id, "toggle"); err != nil {
		return err
	}
	if w.id == mailWidgetID {
		h.mailWidgetByHand = true
	}
	h.tidyRows()
	h.refreshDock()
	if !h.hidden(w.id) {
		h.pollNow()
	} else {
		h.panelLeft()
	}
	return nil
}

// toggleWidgetNamed is View › a widget's row.
func (h *host) toggleWidgetNamed(id string) error {
	w, ok := widgetOf(id)
	if !ok {
		return fmt.Errorf("no widget %q", id)
	}
	return h.toggleWidget(w)
}

// openPanel shows a panel and gives its view the keyboard: restored when it
// was hidden, opened otherwise.
func (h *host) openPanel(key string) error {
	s, ok := panelOf(key)
	if !ok {
		return fmt.Errorf("no panel %q", key)
	}
	restored := false
	for _, e := range h.minimized.Entries() {
		if e.Key == key {
			restored = e.Restore()
			break
		}
	}
	if !restored {
		if err := h.p.Call(s.id, "open"); err != nil {
			return err
		}
	}
	h.raise(key)
	h.refreshDock()
	return h.p.Call(s.view, "forceActiveFocus")
}

// raise moves key to the end of the panels open: the one the keyboard goes
// back to when another closes.
func (h *host) raise(key string) {
	h.lastPanel = append(slices.DeleteFunc(h.lastPanel, func(k string) bool { return k == key }), key)
}

// panelOpened and panelClosed follow a panel; the dock lists it while it is
// open. Closed, the keyboard goes back to the screen.
func (h *host) panelOpened(key string) error {
	if _, ok := panelOf(key); !ok {
		return fmt.Errorf("no panel %q", key)
	}
	h.panelOpen[key] = true
	h.raise(key)
	h.refreshDock()
	return nil
}

func (h *host) panelClosed(key string) error {
	if _, ok := panelOf(key); !ok {
		return fmt.Errorf("no panel %q", key)
	}
	delete(h.panelOpen, key)
	h.lastPanel = slices.DeleteFunc(h.lastPanel, func(k string) bool { return k == key })
	h.refreshDock()
	return h.panelLeft()
}

// panelChanged is a panel's completed window operation. A hidden panel has
// left the screen, as a closed one has; a move, a resize, a maximize or a
// restore keeps the keyboard where it is.
func (h *host) panelChanged(key, operation string) error {
	h.refreshDock()
	if operation == "minimize" {
		return h.panelLeft()
	}
	return nil
}

// panelLeft gives the keyboard back once a panel has closed or hidden: to the
// panel opened last that is still shown, else to the first widget shown that
// has a view. Posted: the handler runs while the panel is still closing.
func (h *host) panelLeft() error {
	h.p.Post(func() {
		for i := len(h.lastPanel) - 1; i >= 0; i-- {
			if s, ok := panelOf(h.lastPanel[i]); ok && h.panelShown(s.key) && h.p.Call(s.view, "forceActiveFocus") == nil {
				return
			}
		}
		for _, w := range widgetSpecs {
			if w.view != "" && !h.hidden(w.id) && h.p.Call(w.view, "forceActiveFocus") == nil {
				return
			}
		}
	})
	return nil
}

// toggleStatusBar is View › Status bar.
func (h *host) toggleStatusBar() error {
	h.statusShown = !h.statusShown
	_ = h.p.Set("App.statusShown", !h.statusShown) // through the other value: the menu checked it already
	return h.p.Set("App.statusShown", h.statusShown)
}
