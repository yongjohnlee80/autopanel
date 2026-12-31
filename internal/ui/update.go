package ui

import (
	"context"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// UPDATE — System › Update…: which AutoPanel runs, whether a newer one is
// released, and the one line that upgrades. The panel says the line; it does
// not run it. The line is compiled in: nothing a notice says is shown as a
// command. Only an admin is told, by the daemon and so here: the status bar
// gains a word, and nothing blinks or asks.
//
// Decision: docs/decisions/updates.md#a-host-asks-once-a-day-and-says-nothing-of-itself

// UpdateLine is what an administrator runs to upgrade, as the README has it.
const UpdateLine = "curl -fsSL https://raw.githubusercontent.com/yongjohnlee80/autopanel/main/install.sh | sudo sh"

// updateEvery is how often the panel asks the daemon what it knows. The
// daemon itself asks for a release once a day.
const updateEvery = time.Hour

// UpdateInfo is what the daemon knows of a newer release.
type UpdateInfo struct {
	Running   string
	Newest    string // "" when no notice was ever read
	Newer     bool
	Published int64
	CheckedAt int64
	Error     string // why the last check brought nothing: unreachable, none, unsigned, malformed or no_key
	Check     bool   // the daily check is on
}

// updateState is the session's.
type updateState struct {
	info   *UpdateInfo
	readAt time.Time
}

// updateReasons are the sentences for the daemon's words.
var updateReasons = map[string]string{
	"unreachable": "autopanel.notice.update.unreachable",
	"none":        "autopanel.notice.update.none",
	"unsigned":    "autopanel.notice.update.unsigned",
	"malformed":   "autopanel.notice.update.malformed",
	"no_key":      "autopanel.notice.update.noKey",
}

// updateDue reports whether the panel's poll should ask: for an admin alone.
func (h *host) updateDue() bool {
	return h.me.Role == auth.RoleAdmin && time.Since(h.upd.readAt) >= updateEvery
}

// setUpdate keeps what the daemon said and puts it on screen.
func (h *host) setUpdate(u UpdateInfo) {
	h.upd.info = &u
	h.renderUpdate()
	if h.status != nil {
		h.renderStatusLine(*h.status)
	}
}

// updateKnown reports whether the daemon knows of a newer release.
func (h *host) updateKnown() bool { return h.upd.info != nil && h.upd.info.Newer }

// openUpdate is System › Update…: what is known is read first.
func (h *host) openUpdate() error {
	return h.updateCall(h.client.UpdateInfo, func() { _ = h.p.Call("updateDialog", "open") })
}

// updateAsk is Ask now.
func (h *host) updateAsk() error { return h.updateCall(h.client.UpdateCheck, nil) }

// updateToggle turns the daily check on or off.
func (h *host) updateToggle() error {
	on := h.upd.info == nil || !h.upd.info.Check
	return h.updateCall(func(ctx context.Context) (UpdateInfo, error) { return h.client.UpdateSet(ctx, on) }, nil)
}

func (h *host) updateCall(ask func(context.Context) (UpdateInfo, error), then func()) error {
	if h.busy {
		h.say(h.tr("autopanel.notice.app.busy"))
		return nil
	}
	h.busy = true
	var u UpdateInfo
	h.background(func(ctx context.Context) (err error) {
		u, err = ask(ctx)
		return err
	}, func(err error) {
		h.busy = false
		if err != nil {
			h.failed(err)
			return
		}
		h.upd.readAt = time.Now()
		h.setUpdate(u)
		if then != nil {
			then()
		}
	})
	return nil
}

// updateCopy is Copy the line.
func (h *host) updateCopy() error {
	note := h.tr("autopanel.notice.update.noClipboard")
	if app := h.p.App(); app != nil && app.CopyToClipboard(UpdateLine) {
		note = h.tr("autopanel.notice.update.copied")
	}
	return h.p.SetMany(map[string]any{"App.updateNote": note, "App.updateNoteShown": true})
}

// renderUpdate puts what is known in the dialog, in the UI's language now.
func (h *host) renderUpdate() {
	u := h.upd.info
	if u == nil {
		return
	}
	day := func(at int64) string { return time.Unix(at, 0).Format("2006-01-02") }
	lines := []string{h.trf("autopanel.label.update.running", plainLine(orDash(u.Running)))}
	switch {
	case u.Newest == "":
		lines = append(lines, h.tr("autopanel.label.update.unknown"))
	case u.Newer:
		lines = append(lines, h.trf("autopanel.label.update.newer", plainLine(u.Newest), day(u.Published)))
	default:
		lines = append(lines, h.trf("autopanel.label.update.same", plainLine(u.Newest), day(u.Published)))
	}
	if u.CheckedAt > 0 {
		lines = append(lines, h.trf("autopanel.label.update.asked", time.Unix(u.CheckedAt, 0).Format("2006-01-02 15:04")))
	}
	why, toggle := updateReasons[u.Error], "autopanel.button.update.off"
	if !u.Check {
		why, toggle = "autopanel.label.update.off", "autopanel.button.update.on"
	}
	if why != "" {
		lines = append(lines, h.tr(why))
	}
	_ = h.p.SetMany(map[string]any{
		"App.updateText":   strings.Join(lines, "\n"),
		"App.updateNewer":  u.Newer,
		"App.updateLine":   UpdateLine,
		"App.updateToggle": h.tr(toggle),
		"App.updateCheck":  u.Check,
		"App.updateNote":   "", "App.updateNoteShown": false,
	})
}
