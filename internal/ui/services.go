package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// THE STACKS — Services › Stacks, a panel of two panes. On the left each
// stack, and under it each of its containers; on the right the selected one
// whole. What a button does is to the selected row: a container's row acts on
// that service, a stack's row on the whole stack. Each change is a verb of the
// daemon's, which records it before it runs it, and the stacks are read
// again after it, and with the screen while the panel is open.
//
// A stack is added from the file browser (browse.go), and added or applied
// only after its review: what it would run, and what the policy refuses or
// warns of. A stack imported from a folder whose definition changed since is
// marked, and Update from source copies it again and opens the review.

// The reviews the panel shows, by what confirming one does.
const (
	reviewAdd   = "add"   // a new stack: services.add, or services.prepare
	reviewApply = "apply" // a registered stack: services.apply
	reviewStart = "start" // a prepared stack: services.add starts it
)

// changedMark follows the name of a stack whose definition changed since it
// was applied.
const changedMark = "*"

// stackRow is what a row of the stacks list names: a stack, and one service
// of it, or "" on the stack's own row.
type stackRow struct {
	stack   int // the stack's place in stacks.views
	service string
}

// reviewRow is what a row of the review's list names: a container, or a
// finding.
type reviewRow struct {
	container int // the container's place in the review, or -1
	finding   int // the finding's place in findingTexts, or -1
	port      int // the port's place in the review's Firewall, or -1
}

// stacks is the stacks panel's models and what they were last filled from.
type stacks struct {
	model  *tuidecl.ListModel // App.stacks: the list's rows
	logs   *tuidecl.ListModel // App.stackLogs: journal lines
	review *tuidecl.ListModel // App.reviewRows: the review's containers and findings

	views  []services.View // the stacks, as the daemon gave them
	rows   []stackRow      // the list's rows, by row
	read   bool            // the stacks have been read once
	readAt time.Time
	at     int // the row under the list's cursor

	logsOf      string // the stack the log panel shows
	logsService string // and the service of it, or "" for all
	logLines    int
	logsAt      time.Time

	reviewName   string          // the stack the review is of
	reviewMode   string          // reviewAdd, reviewApply or reviewStart
	reviewed     services.Review // the review on screen
	again        bool            // the review follows one whose definition changed
	reviewRows   []reviewRow     // the review list's rows, by row
	findingTexts []string        // the review's findings, whole, in the list's order
	findingLevel []string        // and each one's level
	reviewAt     int

	// origin is where the review on screen read the definition from, when
	// that is not the stacks' directory; the apply names it again. nextOrigin
	// is the one the review about to open takes.
	origin, nextOrigin services.Origin

	// draft: the review is of the mail setup, held by the daemon until Add
	// and start applies it (mail.setup.apply), not of a stack on disk.
	// nextDraft marks the next showReview so.
	draft, nextDraft bool
	// opens are the ports ticked to open in the firewall, by key: at first
	// those that need a rule and that AutoPanel can open.
	opens map[string]bool
}

func newStacks() stacks {
	return stacks{
		model:  tuidecl.NewListModel("key", "name", "state", "health", "deploy"),
		logs:   tuidecl.NewListModel("key", "line"),
		review: tuidecl.NewListModel("key", "kind", "name", "text"),
	}
}

// state is the stacks' part of the App singleton's state.
func (d *stacks) state() map[string]any {
	return map[string]any{
		"App.stacks":            d.model,
		"App.stackLogs":         d.logs,
		"App.reviewRows":        d.review,
		"App.stacksTitle":       "",
		"App.stacksAt":          0,
		"App.stackDetail":       "",
		"App.stackCanUpdate":    false,
		"App.stackLogsTitle":    "",
		"App.reviewTitle":       "",
		"App.reviewSummary":     "",
		"App.reviewNotice":      "",
		"App.reviewNoticeShown": false,
		"App.reviewRemoves":     "",
		"App.reviewRemovesAny":  false,
		"App.reviewDetail":      "",
		"App.reviewGo":          englishText("autopanel.button.review.apply"),
		"App.reviewAllowed":     false,
		"App.reviewNew":         false,
		"App.reviewMayPrepare":  false,
		"App.reviewOnPort":      false,
		"App.reviewToggleText":  englishText("autopanel.button.review.open"),
		"App.reviewHasCommands": false,
		"App.reviewCopyNote":    "",
		"App.reviewCopyShown":   false,
	}
}

// portsText is a container's ports on one line: "tcp 8080, udp 49152-49999".
func portsText(ports []services.PortUse) string {
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		s := p.Proto + " " + strconv.Itoa(p.From)
		if p.To != p.From {
			s += "-" + strconv.Itoa(p.To)
		}
		parts = append(parts, s)
	}
	return listText(parts)
}

// listText is parts on one line, or "-" for none.
func listText(parts []string) string {
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

// shortImage is an image's reference as the list shows it: without Docker
// Hub's prefix, which every unqualified name has, with its tag kept, and with
// a digest cut to its first 12 digits.
func shortImage(image string) string {
	image = strings.TrimPrefix(image, "docker.io/")
	image = strings.TrimPrefix(image, "library/")
	const algo = "@sha256:"
	if i := strings.Index(image, algo); i >= 0 && len(image) > i+len(algo)+12 {
		image = image[:i+len(algo)+12]
	}
	return orDash(image)
}

// shortSHA is the first 12 digits of a hash: enough to tell two reviews apart.
func shortSHA(sum string) string {
	sum = strings.TrimPrefix(sum, "sha256:")
	if len(sum) > 12 {
		return sum[:12]
	}
	return orDash(sum)
}

// unitState is a container's unit as systemd names it, "active (running)".
func unitState(c services.Container) string {
	switch {
	case c.Active == "":
		return "-"
	case c.Sub == "" || c.Sub == c.Active:
		return c.Active
	}
	return c.Active + " (" + c.Sub + ")"
}

// stackState is where a stack is, in words, when that is not "deployed"; ""
// when it is.
func stackState(w wording, v services.View) string {
	switch v.State {
	case string(services.Deployed), "":
		return ""
	case services.Incomplete:
		return w.trf("autopanel.value.stacks.incomplete", orDash(v.Step))
	case string(services.Deploying), string(services.Removing), services.Prepared, services.LegacyRow:
		return w.tr("autopanel.value.stacks." + v.State)
	}
	return v.State
}

// containerState is a container's state in a list. One a person stopped is
// "stopped", whatever systemd says of its unit: systemd may call it failed. A
// stack that is not simply deployed says so first.
func containerState(w wording, v services.View, c services.Container) string {
	state := unitState(c)
	if c.Stopped {
		state = w.tr("autopanel.value.stacks.stopped")
	}
	if of := stackState(w, v); of != "" {
		return of + " · " + state
	}
	return state
}

// sourceState says where a stack's source stands: "" for a stack that was not
// imported, or whose source is as it was imported.
func sourceState(w wording, v services.View) string {
	if v.Source == nil {
		return ""
	}
	switch v.Source.State {
	case "changed":
		return w.tr("autopanel.value.source.changed")
	case "missing":
		return w.tr("autopanel.value.source.missing")
	}
	return ""
}

// stackName is a stack's name in the list, marked when its definition
// changed since it was applied.
func stackName(v services.View) string {
	if v.Changed {
		return v.Name + changedMark
	}
	return v.Name
}

// stackRows are the stacks list's rows: each stack, its state in words and
// its source's when that changed, then each of its containers, indented.
// names says which stack and service each row is.
func stackRows(w wording, views []services.View) (rows []tuidecl.Row, names []stackRow) {
	for i, v := range views {
		state := stackState(w, v)
		if state == "" {
			state = w.tr("autopanel.value.stacks.deployed")
		}
		if src := sourceState(w, v); src != "" {
			state += " · " + src
		}
		rows = append(rows, tuidecl.Row{"key": v.Name + "/", "name": stackName(v), "state": state, "health": "", "deploy": lastDeploy(w, v)})
		names = append(names, stackRow{stack: i})
		for _, c := range v.Containers {
			rows = append(rows, tuidecl.Row{"key": v.Name + "/" + c.Service, "name": "  " + c.Service,
				"state": containerState(w, v, c), "health": orDash(c.Health), "deploy": ""})
			names = append(names, stackRow{stack: i, service: c.Service})
		}
	}
	return rows, names
}

// cpuText is the processor time a container has used, in seconds.
func cpuText(nanos uint64) string {
	if nanos == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f s", float64(nanos)/1e9)
}

// sourceLines are a stack's source facts: where it was imported from, when,
// and whether that changed since.
func sourceLines(w wording, v services.View) [][2]string {
	if v.Source == nil {
		return [][2]string{{"autopanel.label.stack.source", w.tr("autopanel.value.source.none")}}
	}
	state := w.tr("autopanel.value.source.same")
	if s := sourceState(w, v); s != "" {
		state = s
	}
	return [][2]string{
		{"autopanel.label.stack.source", v.Source.Path},
		{"autopanel.label.stack.imported", stamp(v.Source.ImportedAt)},
		{"autopanel.label.stack.sourceState", state},
	}
}

// stackDetail is the selected row whole: a container's, or its stack's.
func stackDetail(w wording, v services.View, service string) string {
	if service == "" {
		def := shortSHA(v.SHA256)
		if v.Changed {
			def = w.trf("autopanel.value.stacks.changedSince", def)
		}
		state := stackState(w, v)
		if state == "" {
			state = w.tr("autopanel.value.stacks.deployed")
		}
		lines := [][2]string{
			{"autopanel.label.stack.name", v.Name},
			{"autopanel.label.stack.state", state},
			{"autopanel.label.stack.user", orDash(v.User)},
			{"autopanel.label.stack.definition", def},
			{"autopanel.label.stack.containers", strconv.Itoa(len(v.Containers))},
		}
		deploy := lastDeploy(w, v)
		if v.Deploy != nil && v.Deploy.Why != "" {
			deploy += ": " + v.Deploy.Why
		}
		if len(v.Registries) > 0 {
			lines = append(lines, [2]string{"autopanel.label.stack.registries", strings.Join(v.Registries, ", ")})
		}
		lines = append(lines, sourceLines(w, v)...)
		return facts(w, append(lines, [2]string{"autopanel.label.stack.deploy", deploy})...)
	}
	for _, c := range v.Containers {
		if c.Service != service {
			continue
		}
		memory := "-"
		if c.MemoryBytes > 0 {
			memory = bytesText(c.MemoryBytes)
		}
		since := "-"
		if c.Since > 0 {
			since = stamp(c.Since)
		}
		lines := [][2]string{
			{"autopanel.label.stack.service", w.trf("autopanel.value.stacks.serviceOf", c.Service, v.Name)},
			{"autopanel.label.stack.image", orDash(c.Image)},
			{"autopanel.label.stack.digest", orDash(c.Digest)},
			{"autopanel.label.stack.ports", portsText(c.Ports)},
			{"autopanel.label.stack.state", containerState(w, v, c)},
			{"autopanel.label.stack.health", orDash(c.Health)},
			{"autopanel.label.stack.restarts", strconv.Itoa(c.Restarts)},
			{"autopanel.label.stack.since", since},
			{"autopanel.label.stack.cpu", cpuText(c.CPUNanos)},
			{"autopanel.label.stack.memory", memory},
		}
		return facts(w, append(lines, sourceLines(w, v)...)...)
	}
	return ""
}

// setStacks keeps a read of the stacks, by name, and shows it.
func (h *host) setStacks(views []services.View) {
	sort.SliceStable(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	h.stk.views, h.stk.read, h.stk.readAt = views, true, time.Now()
	h.wid.stacksErr = nil
	h.renderStacks()
}

// renderStacks composes the stacks' rows, title and details from the last
// read, in the UI's language now. On the loop.
func (h *host) renderStacks() {
	d := &h.stk
	if d.read {
		rows, names := stackRows(h, d.views)
		d.rows = names
		d.model.Reset(rows)
	}
	title := h.tr("autopanel.title.list.stacks")
	if h.wid.stacksErr != nil {
		title = h.trf("autopanel.title.list.failed", title, h.wid.stacksErr.Error())
	} else if d.read {
		title = h.trf("autopanel.title.list.count", title, len(d.views), d.readAt.Format("15:04:05"))
	}
	vals := map[string]any{"App.stacksTitle": title}
	for k, v := range h.stackSelection() {
		vals[k] = v
	}
	if d.logsOf != "" {
		vals["App.stackLogsTitle"] = h.logsTitle()
	}
	_ = h.p.SetMany(vals)
	h.renderStackSummary()
}

// stackSelection is the details pane and the buttons for the row under the
// list's cursor.
func (h *host) stackSelection() map[string]any {
	v, service, ok := h.stackRowAt(h.stk.at)
	if !ok {
		return map[string]any{"App.stackDetail": "", "App.stackCanUpdate": false}
	}
	return map[string]any{"App.stackDetail": stackDetail(h, v, service),
		"App.stackCanUpdate": v.Source != nil && v.Source.State == "changed"}
}

// stackMoved is the stacks list's cursor moved.
func (h *host) stackMoved(row int) error {
	h.stk.at = row
	return h.p.SetMany(h.stackSelection())
}

// loadStacks reads the stacks off the loop and shows them. A failed read is
// said in the list's title, and the rows stay as they were.
func (h *host) loadStacks() {
	var views []services.View
	h.background(func(ctx context.Context) (err error) {
		views, err = h.client.Stacks(ctx)
		return err
	}, func(err error) {
		if err != nil {
			h.wid.stacksErr = err
			h.renderStacks()
			return
		}
		h.setStacks(views)
	})
}

// openStacks opens the stacks panel and reads it.
func (h *host) openStacks() error {
	h.loadStacks()
	return h.openPanel("stacks")
}

// openStackAt is Enter on the stacks widget: the panel, on that container.
func (h *host) openStackAt(row int) error {
	if row >= 0 && row < h.wid.stacks.Len() {
		key := h.wid.stacks.Key(tuidecl.Index{Row: row})
		for i, r := range h.stk.rows {
			if r.stack < len(h.stk.views) && h.stk.views[r.stack].Name+"/"+r.service == key {
				h.stk.at = i
				_ = h.p.Set("App.stacksAt", -1) // through another value: the cursor may have moved since
				_ = h.p.Set("App.stacksAt", i)
				_ = h.p.SetMany(h.stackSelection())
			}
		}
	}
	return h.openStacks()
}

// stackRowAt is the stack at a row of the list, and the service the row is of
// ("" on a stack's own row), if there is one.
func (h *host) stackRowAt(row int) (services.View, string, bool) {
	d := &h.stk
	if row < 0 || row >= len(d.rows) || d.rows[row].stack >= len(d.views) {
		return services.View{}, "", false
	}
	return d.views[d.rows[row].stack], d.rows[row].service, true
}

// stackAt is stackRowAt, saying so when there is no stack there.
func (h *host) stackAt(row int) (services.View, string, bool) {
	v, service, ok := h.stackRowAt(row)
	if !ok {
		h.say(h.tr("autopanel.notice.stacks.none"))
	}
	return v, service, ok
}

// unitName names what a change was made to: "web/db" for one service of a
// stack, "web" for all of it.
func unitName(stack, service string) string {
	if service == "" {
		return stack
	}
	return stack + "/" + service
}

// applyStack reviews the stack at row, as it is defined now. Confirming the
// review applies it; a prepared stack's starts it.
func (h *host) applyStack(row int) error {
	v, _, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	switch v.State {
	case services.LegacyRow:
		h.say(h.trf("autopanel.notice.stacks.legacy", v.Name))
		return nil
	case services.Prepared:
		h.checkStack(v.Name, reviewStart, false)
		return nil
	}
	h.checkStack(v.Name, reviewApply, false)
	return nil
}

// updateFromSource reads the source of the stack at row again, then opens the
// review of it. Nothing is copied until that review is confirmed: the stack's
// definition, and what runs, stay as they are if the review is closed.
func (h *host) updateFromSource(row int) error {
	v, _, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	switch {
	case v.Source == nil:
		h.say(h.trf("autopanel.notice.stacks.noSource", v.Name))
		return nil
	case v.Source.State == "missing":
		h.say(h.trf("autopanel.notice.stacks.sourceMissing", v.Name, v.Source.Path))
		return nil
	case v.Source.State != "changed":
		h.say(h.trf("autopanel.notice.stacks.sourceSame", v.Name))
		return nil
	}
	name := v.Name
	h.say(h.trf("autopanel.notice.stacks.working", name))
	h.change(func(ctx context.Context) error {
		_, err := h.client.ReimportStack(ctx, name)
		return err
	}, func() {
		h.say(h.trf("autopanel.notice.stacks.reimported", name))
		h.checkStackFrom(name, reviewApply, services.Origin{Source: true}, false)
	})
	return nil
}

// checkStack asks the daemon to review a stack's definition, which changes
// nothing, and opens the review. again says that this review follows one whose
// definition changed before it was confirmed.
func (h *host) checkStack(name, mode string, again bool) {
	h.checkStackFrom(name, mode, services.Origin{}, again)
}

// checkStackFrom is checkStack for a definition read from o: a folder being
// imported, or a stack's source asked for again. Nothing of it is written
// until the review is confirmed, so closing the review leaves nothing.
func (h *host) checkStackFrom(name, mode string, o services.Origin, again bool) {
	var r services.Review
	h.background(func(ctx context.Context) (err error) {
		r, err = h.client.CheckStack(ctx, name, o)
		return err
	}, func(err error) {
		if err != nil {
			h.failed(err)
			return
		}
		h.stk.nextOrigin = o
		if err := h.showReview(name, mode, r, again); err != nil {
			h.failed(err)
		}
	})
}

// refused says whether a review has a finding that stops the apply.
func refused(r services.Review) bool {
	for _, f := range r.Findings {
		if f.Severity == services.Refused {
			return true
		}
	}
	return false
}

// findingText is a finding as a sentence in the UI's language, with the
// service it is about and its detail after it. A finding this panel has no
// message for is shown by its id.
func findingText(w wording, f services.Finding) string {
	id := "autopanel.finding.review." + f.ID
	text := w.tr(id)
	if text == id {
		text = f.ID
	}
	if f.Service != "" {
		text += " [" + f.Service + "]"
	}
	if f.Detail != "" {
		text += ": " + f.Detail
	}
	return text
}

// orderedFindings are a review's findings as the review shows them: the
// refusals first, then the warnings, each in the order the daemon gave them;
// each one's level, and its sentence.
func orderedFindings(w wording, findings []services.Finding) (levels, texts []string) {
	for _, severity := range []string{services.Refused, services.Warning} {
		level := w.tr("autopanel.value.review." + severity)
		for _, f := range findings {
			if f.Severity == severity {
				levels = append(levels, level)
				texts = append(texts, findingText(w, f))
			}
		}
	}
	return levels, texts
}

// reviewList is the review's list: each container it would run, then each
// finding, refusals first.
func reviewList(w wording, r services.Review, opens map[string]bool) (rows []tuidecl.Row, names []reviewRow, levels, texts []string) {
	kind := w.tr("autopanel.value.review.container")
	for i, c := range r.Containers {
		rows = append(rows, tuidecl.Row{"key": "c" + strconv.Itoa(i), "kind": kind, "name": c.Service, "text": shortImage(c.Image)})
		names = append(names, reviewRow{container: i, finding: -1, port: -1})
	}
	port := w.tr("autopanel.value.review.port")
	for i, p := range r.Firewall {
		rows = append(rows, tuidecl.Row{"key": "p" + strconv.Itoa(i), "kind": port, "name": p.Key, "text": firewallChoice(w, p, opens[p.Key])})
		names = append(names, reviewRow{container: -1, finding: -1, port: i})
	}
	levels, texts = orderedFindings(w, r.Findings)
	for i, t := range texts {
		rows = append(rows, tuidecl.Row{"key": "f" + strconv.Itoa(i), "kind": levels[i], "name": "", "text": t})
		names = append(names, reviewRow{container: -1, finding: i, port: -1})
	}
	return rows, names, levels, texts
}

// verdictText is a firewall verdict in the UI's language.
func verdictText(w wording, verdict string) string {
	switch verdict {
	case "allowed", "limited", "blocked", "local", "unknown":
		return w.tr("autopanel.value.firewall." + verdict)
	case "rule: nothing listens":
		return w.tr("autopanel.value.firewall.stale")
	case "":
		return "-"
	}
	return verdict
}

// firewallChoice is a port's row in a review: what will be done with it, and the
// firewall's verdict on it now.
func firewallChoice(w wording, p corefw.PortState, open bool) string {
	what := "autopanel.value.review.portLeave"
	switch {
	case !p.Managed && p.Needs:
		what = "autopanel.value.review.portByHand"
	case open:
		what = "autopanel.value.review.portOpen"
	case !p.Needs:
		what = "autopanel.value.review.portAllowed"
	}
	return w.tr(what) + " · " + verdictText(w, p.Verdict)
}

// portDetailOf is a review's port whole: its verdict now, whether it needs a
// rule and who allowed it, and, when AutoPanel will not open it, the
// commands that would, with the provider's line and a test from elsewhere.
func portDetailOf(w wording, p corefw.PortState, open bool) string {
	by := w.tr("autopanel.value.firewall.byNobody")
	switch p.By {
	case "":
	case "other":
		by = w.tr("autopanel.value.firewall.byOther")
	default:
		by = p.By
	}
	needs := w.tr("autopanel.value.review.no")
	if p.Needs {
		needs = w.tr("autopanel.value.review.yes")
	}
	now := verdictText(w, p.Verdict)
	if p.Why != "" {
		now += " (" + p.Why + ")"
	}
	out := facts(w,
		[2]string{"autopanel.label.firewall.port", p.Key},
		[2]string{"autopanel.label.firewall.now", now},
		[2]string{"autopanel.label.firewall.needs", needs},
		[2]string{"autopanel.label.firewall.allowedBy", by},
		[2]string{"autopanel.label.firewall.opening", firewallChoice(w, p, open)})
	if len(p.Commands) > 0 {
		out += "\n\n" + w.tr("autopanel.notice.firewall.byHand") + "\n  " + strings.Join(p.Commands, "\n  ")
	}
	if p.Needs || len(p.Commands) > 0 {
		out += "\n\n" + w.tr("autopanel.notice.firewall.provider")
		if proto, port, ok := strings.Cut(p.Key, "/"); ok && proto == "tcp" && !strings.Contains(port, "-") && !strings.Contains(port, ":") {
			out += "\n" + w.trf("autopanel.notice.firewall.test", "nc -vz <server> "+port)
		}
	}
	return out
}

// plannedDetail is a container a review would run, whole.
func plannedDetail(w wording, c services.Planned) string {
	user := c.User
	if user == "" {
		user = w.tr("autopanel.value.review.imageUser")
	}
	memory := w.tr("autopanel.value.review.noMemoryLimit")
	if c.Memory > 0 {
		memory = bytesText(uint64(c.Memory))
	}
	yes := func(b bool) string {
		if b {
			return w.tr("autopanel.value.review.yes")
		}
		return w.tr("autopanel.value.review.no")
	}
	return facts(w,
		[2]string{"autopanel.label.review.service", c.Service},
		[2]string{"autopanel.label.review.image", orDash(c.Image)},
		[2]string{"autopanel.label.review.user", user},
		[2]string{"autopanel.label.review.network", orDash(c.Network)},
		[2]string{"autopanel.label.review.ports", listText(c.Ports)},
		[2]string{"autopanel.label.review.mounts", listText(c.Mounts)},
		[2]string{"autopanel.label.review.memory", memory},
		[2]string{"autopanel.label.review.readOnly", yes(c.ReadOnly)},
		[2]string{"autopanel.label.review.restart", orDash(c.Restart)},
		[2]string{"autopanel.label.review.dependsOn", listText(c.DependsOn)},
		[2]string{"autopanel.label.review.capAdd", listText(c.CapAdd)},
		[2]string{"autopanel.label.review.capDrop", listText(c.CapDrop)})
}

// reviewDetailAt is the review list's row whole.
func (h *host) reviewDetailAt(row int) string {
	d := &h.stk
	if row < 0 || row >= len(d.reviewRows) {
		return ""
	}
	r := d.reviewRows[row]
	if r.container >= 0 && r.container < len(d.reviewed.Containers) {
		return plannedDetail(h, d.reviewed.Containers[r.container])
	}
	if r.finding >= 0 && r.finding < len(d.findingTexts) {
		return facts(h, [2]string{"autopanel.label.review.level", d.findingLevel[r.finding]}) + "\n\n" + d.findingTexts[r.finding]
	}
	if r.port >= 0 && r.port < len(d.reviewed.Firewall) {
		p := d.reviewed.Firewall[r.port]
		return portDetailOf(h, p, d.opens[p.Key])
	}
	return ""
}

// reviewPort is the review's port under the cursor, if the row is one.
func (h *host) reviewPort() (corefw.PortState, bool) {
	d := &h.stk
	if d.reviewAt < 0 || d.reviewAt >= len(d.reviewRows) {
		return corefw.PortState{}, false
	}
	r := d.reviewRows[d.reviewAt]
	if r.port < 0 || r.port >= len(d.reviewed.Firewall) {
		return corefw.PortState{}, false
	}
	return d.reviewed.Firewall[r.port], true
}

// reviewToggle is "Open it" on a review's port: ticked, the apply opens it in
// the firewall; unticked, the firewall is left as it is. A port AutoPanel
// cannot open here is given as commands instead, and cannot be ticked.
func (h *host) reviewToggle() error {
	p, ok := h.reviewPort()
	if !ok || !p.Managed {
		return nil
	}
	h.stk.opens[p.Key] = !h.stk.opens[p.Key]
	return h.renderReview()
}

// reviewCopy copies the selected port's commands to the clipboard.
func (h *host) reviewCopy() error {
	p, ok := h.reviewPort()
	if !ok || len(p.Commands) == 0 {
		return nil
	}
	note := h.tr("autopanel.notice.firewall.noClipboard")
	if app := h.p.App(); app != nil && app.CopyToClipboard(strings.Join(p.Commands, "\n")+"\n") {
		note = h.tr("autopanel.notice.firewall.copied")
	}
	return h.p.SetMany(map[string]any{"App.reviewCopyNote": note, "App.reviewCopyShown": true})
}

// reviewOpens are the review's ticked ports, in its order.
func (h *host) reviewOpens() []corefw.Want {
	var out []corefw.Want
	for _, p := range h.stk.reviewed.Firewall {
		if p.Managed && h.stk.opens[p.Key] {
			out = append(out, p.Want)
		}
	}
	return out
}

// showReview fills the review dialog with r and opens it. A refused stack's
// buttons that would apply it are disabled, and the dialog says why.
func (h *host) showReview(name, mode string, r services.Review, again bool) error {
	d := &h.stk
	d.reviewName, d.reviewMode, d.reviewed, d.again, d.reviewAt = name, mode, r, again, 0
	d.draft, d.nextDraft = d.nextDraft, false
	d.origin, d.nextOrigin = d.nextOrigin, services.Origin{}
	d.opens = map[string]bool{}
	for _, p := range r.Firewall {
		d.opens[p.Key] = p.Managed && p.Needs
	}
	_ = h.p.SetMany(map[string]any{"App.reviewCopyNote": "", "App.reviewCopyShown": false})
	if err := h.renderReview(); err != nil {
		return err
	}
	return h.p.Call("reviewDialog", "open")
}

// renderReview composes the review on screen, in the UI's language now.
func (h *host) renderReview() error {
	d := &h.stk
	if d.reviewName == "" {
		return nil
	}
	r := d.reviewed
	rows, names, levels, texts := reviewList(h, r, d.opens)
	d.reviewRows, d.findingLevel, d.findingTexts = names, levels, texts
	d.review.Reset(rows)
	allowed := !refused(r)
	var notice []string
	if d.again {
		notice = append(notice, h.tr("autopanel.notice.review.changed"))
	}
	if !allowed {
		notice = append(notice, h.tr("autopanel.notice.review.refused"))
	}
	return h.p.SetMany(merge(map[string]any{
		"App.reviewTitle":       h.trf("autopanel.title.review."+d.reviewMode, d.reviewName),
		"App.reviewSummary":     h.trf("autopanel.value.review.summary", shortSHA(r.SHA256), len(r.Files), len(r.Containers)),
		"App.reviewNotice":      strings.Join(notice, " "),
		"App.reviewNoticeShown": len(notice) > 0,
		"App.reviewRemoves":     h.trf("autopanel.value.review.removes", strings.Join(r.Removes, ", ")),
		"App.reviewRemovesAny":  len(r.Removes) > 0,
		"App.reviewDetail":      h.reviewDetailAt(d.reviewAt),
		"App.reviewGo":          h.tr("autopanel.button.review." + d.reviewMode),
		"App.reviewAllowed":     allowed,
		"App.reviewNew":         d.reviewMode == reviewAdd,
		"App.reviewMayPrepare":  allowed && d.reviewMode == reviewAdd && !d.draft,
	}, h.reviewPortState()))
}

// reviewPortState is what the review's buttons for the selected port show.
func (h *host) reviewPortState() map[string]any {
	p, ok := h.reviewPort()
	toggle := "autopanel.button.review.open"
	if ok && h.stk.opens[p.Key] {
		toggle = "autopanel.button.review.leave"
	}
	return map[string]any{
		"App.reviewOnPort":      ok && p.Managed,
		"App.reviewToggleText":  h.tr(toggle),
		"App.reviewHasCommands": ok && len(p.Commands) > 0,
	}
}

// reviewMoved is the review list's cursor moved: the right pane shows that
// row whole.
func (h *host) reviewMoved(row int) error {
	h.stk.reviewAt = row
	vals := h.reviewPortState()
	vals["App.reviewDetail"], vals["App.reviewCopyShown"] = h.reviewDetailAt(row), false
	return h.p.SetMany(vals)
}

// merge is a with b's keys added.
func merge(a, b map[string]any) map[string]any {
	for k, v := range b {
		a[k] = v
	}
	return a
}

// reviewAccept is the review confirmed: the stack is added and started,
// applied, or started, as the review said it would be.
func (h *host) reviewAccept() error {
	if h.stk.draft {
		if !refused(h.stk.reviewed) {
			var open []int
			for _, w := range h.reviewOpens() {
				open = append(open, w.From)
			}
			h.runMailSetup(h.stk.reviewed.SHA256, open)
		}
		return nil
	}
	verb := "add" // a new stack, and a prepared one's start
	if h.stk.reviewMode == reviewApply {
		verb = "apply"
	}
	h.runReviewed(verb, "autopanel.notice.stacks."+h.stk.reviewMode+"Done")
	return nil
}

// reviewPrepare is "Prepare only" on a new stack's review: its user, files
// and images are put in place, and nothing is started.
func (h *host) reviewPrepare() error {
	if h.stk.reviewMode != reviewAdd || h.stk.draft {
		return nil
	}
	h.runReviewed("prepare", "autopanel.notice.stacks.prepareDone")
	return nil
}

// runReviewed runs verb on the reviewed stack, off the loop, giving the
// daemon the hash of the review that was on screen. The dialog has closed.
// When the definition changed since, nothing was done: it is reviewed again,
// and the new review says so. Any other end is said on the status bar, and
// the stacks are read again: an apply that failed half-way left a row.
func (h *host) runReviewed(verb, done string) {
	name, mode, r, open, o := h.stk.reviewName, h.stk.reviewMode, h.stk.reviewed, h.reviewOpens(), h.stk.origin
	if name == "" || refused(r) {
		return
	}
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return
	}
	h.busy = true
	h.say(h.trf("autopanel.notice.stacks.working", name))
	h.background(func(ctx context.Context) error { return h.client.ApplyStack(ctx, verb, name, r.SHA256, open, o) }, func(err error) {
		h.busy = false
		switch {
		case errors.Is(err, services.ErrChanged):
			h.say(h.tr("autopanel.notice.review.changed"))
			h.checkStackFrom(name, mode, o, true)
			return
		case err != nil:
			h.failed(err)
		default:
			h.say(h.trf(done, name))
		}
		h.loadStacks()
	})
}

// stackChange runs one change of a stack off the loop, says how it ended, and
// reads the stacks again either way.
func (h *host) stackChange(done, name string, call func(ctx context.Context) error) {
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return
	}
	h.busy = true
	h.background(call, func(err error) {
		h.busy = false
		if err != nil {
			h.failed(err)
		} else {
			h.say(h.trf(done, name))
		}
		h.loadStacks()
	})
}

// stackUnit starts, stops or restarts what is at row: the row's service, or
// the whole stack on its own row. A stop asks first.
func (h *host) stackUnit(action string, row int) error {
	v, service, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	name := v.Name
	if action == "stop" {
		// The stop of one service stops the ones that depend on it too. Which
		// those are the list does not say, so the question names no service.
		question := h.trf("autopanel.question.stacks.stopStack", name)
		if service != "" {
			question = h.trf("autopanel.question.stacks.stopService", name, service)
		}
		return h.ask("autopanel.title.confirm.stop", question, func() error {
			h.stackChange("autopanel.notice.stacks.stopDone", unitName(name, service), func(ctx context.Context) error {
				return h.client.StackUnit(ctx, "stop", name, service)
			})
			return nil
		})
	}
	h.stackChange("autopanel.notice.stacks."+action+"Done", unitName(name, service), func(ctx context.Context) error {
		return h.client.StackUnit(ctx, action, name, service)
	})
	return nil
}

// pullStack deploys what is at row: the row's service, or the whole stack on
// its own row. A stack whose last deploy was not put back is asked about first:
// it takes no other until that one has ended.
func (h *host) pullStack(row int) error {
	v, service, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return nil
	}
	name := v.Name
	if d := v.Deploy; d != nil && d.Outcome == services.DeployNotBack {
		resolve := func(keep bool) func() error {
			return func() error {
				h.deployStack(name, func(ctx context.Context) (services.DeployView, error) {
					return h.client.ResolveDeploy(ctx, name, keep)
				})
				return nil
			}
		}
		return h.askOr("autopanel.title.confirm.resolveDeploy", h.trf("autopanel.question.stacks.resolveDeploy", name, orDash(d.Why)),
			"autopanel.button.confirm.keepUnits", resolve(true), resolve(false))
	}
	h.deployStack(unitName(name, service), func(ctx context.Context) (services.DeployView, error) {
		return h.client.DeployStack(ctx, name, service)
	})
	return nil
}

// deployLook is the time between two looks at a deploy under way.
var deployLook = time.Second

// deployFails are the reads in a row that may fail before the panel stops
// watching a deploy.
const deployFails = 30

// deployStack begins a deploy and says how it ended. The panel is held only
// until it is admitted: from there it is the core's, and the list says how it
// stands.
func (h *host) deployStack(what string, begin func(ctx context.Context) (services.DeployView, error)) {
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return
	}
	h.busy = true
	h.say(h.trf("autopanel.notice.stacks.deploying", what))
	var d services.DeployView
	h.background(func(ctx context.Context) (err error) {
		d, err = begin(ctx)
		return err
	}, func(err error) {
		h.busy = false
		h.loadStacks()
		if err != nil {
			h.failed(err)
			return
		}
		h.background(func(ctx context.Context) (err error) {
			failed := 0
			tick := time.NewTicker(deployLook)
			defer tick.Stop()
			for d.Outcome == services.DeployRunning {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-tick.C:
				}
				// The deploy goes on without the panel: a read that fails, as
				// while the core starts again, is tried again for a while.
				now, err := h.client.StackDeploy(ctx, d.Name, d.ID)
				if err == nil {
					d, failed = now, 0
				} else if failed++; failed >= deployFails {
					return err
				}
			}
			return nil
		}, func(err error) {
			h.loadStacks()
			if err != nil {
				h.failed(err)
				return
			}
			h.say(h.trf("autopanel.notice.stacks."+deployKey(d), what, d.Why))
		})
	})
}

// deployKey is the last part of the ids that say a deploy's outcome.
func deployKey(d services.DeployView) string {
	switch d.Outcome {
	case services.DeployRunning:
		return "deployRunning"
	case services.DeployStayed:
		return "deployStayed"
	case services.DeployUnchanged:
		if d.Why != "" {
			return "deployFailed"
		}
		return "deployUnchanged"
	case services.DeployBack:
		return "deployBack"
	case services.DeployKept:
		return "deployKept"
	}
	return "deployNotBack"
}

// lastDeploy is how a stack's last deploy stands, in a word or two; "-" for a
// stack that had none.
func lastDeploy(w wording, v services.View) string {
	if v.Deploy == nil {
		return "-"
	}
	return w.tr("autopanel.value.stacks." + deployKey(*v.Deploy))
}

// registryOf asks for the credential the images of the stack at row are pulled
// from a private registry with: the registry, the user, and the secret in the
// dialog that shows none of it. One it has already can be taken away instead.
func (h *host) registryOf(row int) error {
	v, _, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	name, first := v.Name, ""
	for _, c := range v.Containers {
		if r, _, found := strings.Cut(c.Image, "/"); found && (first == "" || first == "docker.io") {
			first = r
		}
	}
	if len(v.Registries) > 0 {
		first = v.Registries[0]
	}
	return h.prompt("autopanel.title.prompt.registry", "autopanel.label.prompt.registry", first, func(text string) error {
		registry := strings.ToLower(strings.TrimSpace(text))
		if !services.ValidRegistry(registry) {
			h.promptRefused(h.tr("autopanel.notice.stacks.badRegistry"))
			return nil
		}
		h.promptDone()
		if !slices.Contains(v.Registries, registry) {
			return h.registryUser(name, registry)
		}
		return h.askOr("autopanel.title.prompt.registry", h.trf("autopanel.question.stacks.registry", name, registry), "autopanel.button.confirm.forget",
			func() error {
				h.stackChange("autopanel.notice.stacks.registryGone", registry, func(ctx context.Context) error {
					return h.client.RemoveRegistry(ctx, name, registry)
				})
				return nil
			}, func() error { return h.registryUser(name, registry) })
	})
}

func (h *host) registryUser(name, registry string) error {
	return h.prompt("autopanel.title.prompt.registry", "autopanel.label.prompt.registryUser", "", func(text string) error {
		user := strings.TrimSpace(text)
		if user == "" || strings.Contains(user, ":") {
			h.promptRefused(h.tr("autopanel.notice.stacks.badRegistryUser"))
			return nil
		}
		h.promptDone()
		err := h.askSecret(h.tr("autopanel.title.prompt.registry"), h.trf("autopanel.label.prompt.registrySecret", user, registry), func(secret string) {
			h.background(func(ctx context.Context) error { return h.client.SetRegistry(ctx, name, registry, user, secret) }, func(err error) {
				h.busy = false
				h.secretAnswered(err, func() {
					h.say(h.trf("autopanel.notice.stacks.registrySet", registry, name))
					h.loadStacks()
				})
			})
		})
		// It is the registry's to say what its secrets are like.
		h.secretShort, h.secretMin, h.secretMax = "autopanel.notice.stacks.badRegistrySecret", 1, 8192
		return err
	})
}

// removeStack asks before removing the stack at row: No, Remove, or Remove
// with its directory.
func (h *host) removeStack(row int) error {
	v, _, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	name := v.Name
	remove := func(purge bool) func() error {
		return func() error {
			done := "autopanel.notice.stacks.removeDone"
			if purge {
				done = "autopanel.notice.stacks.purgeDone"
			}
			h.stackChange(done, name, func(ctx context.Context) error { return h.client.RemoveStack(ctx, name, purge) })
			return nil
		}
	}
	question := h.trf("autopanel.question.stacks.remove", name, orDash(v.User))
	if v.Tokens > 0 {
		question += " " + h.trf("autopanel.question.stacks.removeTokens", v.Tokens)
	}
	return h.askOr("autopanel.title.confirm.removeStack", question,
		"autopanel.button.confirm.purge", remove(true), remove(false))
}

// logsTitle says whose lines the log panel shows, how many, and when they
// were read.
func (h *host) logsTitle() string {
	d := &h.stk
	return h.trf("autopanel.title.list.journal", unitName(d.logsOf, d.logsService), d.logLines, d.logsAt.Format("15:04:05"))
}

// loadLogs reads the newest journal lines of a stack, or of one service of
// it, and shows them, oldest first.
func (h *host) loadLogs(name, service string) {
	var lines []string
	h.background(func(ctx context.Context) (err error) {
		lines, err = h.client.StackLogs(ctx, name, service)
		return err
	}, func(err error) {
		if err != nil {
			_ = h.p.Set("App.stackLogsTitle", h.trf("autopanel.title.list.failed", unitName(name, service), err.Error()))
			return
		}
		rows := make([]tuidecl.Row, 0, len(lines))
		for i, l := range lines {
			rows = append(rows, tuidecl.Row{"key": strconv.Itoa(i), "line": l})
		}
		h.stk.logs.Reset(rows)
		h.stk.logsOf, h.stk.logsService, h.stk.logLines, h.stk.logsAt = name, service, len(lines), time.Now()
		_ = h.p.Set("App.stackLogsTitle", h.logsTitle())
	})
}

// openLogs opens the log panel on the service at row, or on the whole stack
// on its own row.
func (h *host) openLogs(row int) error {
	v, service, ok := h.stackAt(row)
	if !ok {
		return nil
	}
	if v.Name != h.stk.logsOf || service != h.stk.logsService {
		h.stk.logs.Reset(nil) // never one service's lines under another's name
	}
	h.loadLogs(v.Name, service)
	return h.openPanel("stackLogs")
}

// reloadLogs is Reload in the log panel: read the same lines again.
func (h *host) reloadLogs() error {
	if h.stk.logsOf != "" {
		h.loadLogs(h.stk.logsOf, h.stk.logsService)
	}
	return nil
}
