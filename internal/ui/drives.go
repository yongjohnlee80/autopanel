package ui

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// Users › Drives: the members' drives on the left; on the right the selected
// one's figures, and how the drive itself stands: on or off, its bucket, what
// is owed to it. Quota asks for a size; Devices lists a member's devices, by
// when they were added and used, and removes one; Remove drive asks for the
// member's name, since it cannot be undone. No file, folder or device is named
// here: those are the member's own.
//
// Decision: docs/decisions/drive.md#an-administrator-and-the-members-drives

// Drives is how the drive stands, and whose there are.
type Drives struct {
	On      bool
	Bucket  drive.Bucket // none: no bucket is set
	Sweep   drive.SweepState
	Members []drive.Usage // those who have used theirs
}

// drivesState is the drives panel's state.
type drivesState struct {
	model   *tuidecl.ListModel // App.drives
	devices *tuidecl.ListModel // App.driveDevices
	of      string             // whose devices the dialog shows
	list    []drive.MemberDevice
	seq     int    // the last list of devices asked for: an older answer is dropped
	asked   string // whose list that was
	opening bool   // that answer opens the dialog
	now     Drives
	read    bool
	err     error
	at      int
}

func newDrivesState() drivesState {
	return drivesState{model: tuidecl.NewListModel("key", "member", "used", "quota"), devices: tuidecl.NewListModel("key", "made", "seen", "ends")}
}

// state is the panel's part of the App singleton's state.
func (d *drivesState) state() map[string]any {
	return map[string]any{"App.drives": d.model, "App.driveDevices": d.devices, "App.drivesTitle": "", "App.driveDetail": "", "App.driveDevicesTitle": ""}
}

// openDrives is Users › Drives.
func (h *host) openDrives() error {
	h.loadDrives()
	return h.openPanel("drives")
}

// loadDrives reads the drives, off the loop.
func (h *host) loadDrives() {
	var now Drives
	h.background(func(ctx context.Context) error {
		var err error
		now, err = h.client.Drives(ctx)
		return err
	}, func(err error) {
		d := &h.drv
		d.err = err
		if err == nil {
			d.now, d.read = now, true
			rows := make([]tuidecl.Row, 0, len(now.Members))
			for _, u := range now.Members {
				rows = append(rows, tuidecl.Row{"key": u.Member, "member": u.Member, "used": bytesText(uint64(max(u.Used, 0))), "quota": bytesText(uint64(max(u.Allowed, 0)))})
			}
			d.model.Reset(rows)
			d.at = min(d.at, max(len(rows)-1, 0))
		}
		h.renderDrives()
	})
}

// renderDrives puts the drives panel's title and details on screen.
func (h *host) renderDrives() {
	d := &h.drv
	title := h.tr("autopanel.title.list.drives")
	if d.err != nil {
		title = h.trf("autopanel.title.list.failed", title, d.err.Error())
	} else if d.read {
		title = h.trf("autopanel.title.list.count", title, len(d.now.Members), time.Now().Format("15:04:05"))
	}
	_ = h.p.SetMany(map[string]any{"App.drivesTitle": title, "App.driveDetail": h.driveDetailAt(d.at)})
}

// moment is a time as the lists show it, or never for none.
func moment(t int64, never string) string {
	if t == 0 {
		return never
	}
	return time.Unix(t, 0).Format("2006-01-02 15:04")
}

// driveDetailAt is the member at row, and then the drive itself, which is
// said with no member too.
func (h *host) driveDetailAt(row int) string {
	d := &h.drv
	if !d.read {
		return ""
	}
	out := h.tr("autopanel.value.drives.none")
	if row >= 0 && row < len(d.now.Members) {
		u := d.now.Members[row]
		out = u.Member + "\n\n" + facts(h,
			[2]string{"autopanel.label.drives.used", bytesText(uint64(max(u.Used, 0)))},
			[2]string{"autopanel.label.drives.quota", bytesText(uint64(max(u.Allowed, 0)))},
			[2]string{"autopanel.label.drives.trash", bytesText(uint64(max(u.Trash, 0)))},
			[2]string{"autopanel.label.drives.kept", bytesText(uint64(max(u.Kept, 0)))},
			[2]string{"autopanel.label.drives.nodes", strconv.FormatInt(u.Nodes, 10)})
	}
	on, bucket := h.tr("autopanel.value.drives.off"), h.tr("autopanel.value.drives.noBucket")
	if d.now.On {
		on = h.tr("autopanel.value.drives.on")
	}
	if b := d.now.Bucket; b.Name != "" {
		bucket = b.Name
	}
	s := d.now.Sweep
	owed, sweep := h.tr("autopanel.value.drives.nothing"), h.tr("autopanel.value.drives.notYet")
	if s.Owed > 0 {
		owed = strconv.FormatInt(s.Owed, 10)
	}
	if s.Late > 0 {
		owed = h.trf("autopanel.value.drives.late", s.Owed, s.Late)
	}
	switch why := map[string]string{drive.WhyKeepsOld: "whyKeepsOld", drive.WhyBucket: "whyBucket", drive.WhyCore: "whyCore", drive.WhyTime: "whyTime"}[s.Why]; {
	case s.Tried == 0:
	case why != "":
		sweep = moment(s.Tried, "") + ": " + h.tr("autopanel.value.drives."+why)
	default:
		sweep = moment(s.Tried, "")
	}
	pairs := [][2]string{{"autopanel.label.drives.state", on}, {"autopanel.label.drives.bucket", bucket}, {"autopanel.label.drives.endpoint", orDash(d.now.Bucket.Endpoint)},
		{"autopanel.label.drives.owed", owed}, {"autopanel.label.drives.sweep", sweep}}
	if len(s.Astray) > 0 {
		pairs = append(pairs, [2]string{"autopanel.label.drives.astray", strings.Join(s.Astray, ", ")})
	}
	return out + "\n\n" + h.tr("autopanel.title.pane.driveItself") + "\n\n" + facts(h, pairs...)
}

// driveMoved is the drives list's cursor moved.
func (h *host) driveMoved(row int) error {
	h.drv.at = row
	return h.p.Set("App.driveDetail", h.driveDetailAt(row))
}

// driveAt is the drive at row, or false with a word that none is selected.
func (h *host) driveAt(row int) (drive.Usage, bool) {
	if row < 0 || row >= len(h.drv.now.Members) {
		h.say(h.tr("autopanel.notice.drives.none"))
		return drive.Usage{}, false
	}
	return h.drv.now.Members[row], true
}

// driveSize reads a size as a person writes one: "50 GB", "1.5TiB", "800 MB".
// Each step is 1,024 of the one before, as the panel shows them. A number with
// no unit is no size: it could be bytes or gigabytes.
func driveSize(text string) (int64, bool) {
	text = strings.TrimSpace(text)
	i := strings.IndexFunc(text, func(r rune) bool { return !unicode.IsDigit(r) && r != '.' })
	if i <= 0 {
		return 0, false
	}
	n, err := strconv.ParseFloat(text[:i], 64)
	unit := strings.ToUpper(strings.TrimSpace(text[i:]))
	power := strings.Index("BKMGT", strings.TrimSuffix(strings.TrimSuffix(unit, "B"), "I"))
	switch {
	case unit == "B":
		power = 0
	case power <= 0 || len(strings.TrimSuffix(strings.TrimSuffix(unit, "B"), "I")) != 1:
		return 0, false
	}
	bytes := n * math.Pow(1024, float64(power))
	if err != nil || bytes > 1<<50 {
		return 0, false
	}
	return int64(bytes), true
}

// setDriveQuota is Quota in the drives panel.
func (h *host) setDriveQuota(row int) error {
	u, ok := h.driveAt(row)
	if !ok {
		return nil
	}
	was := bytesText(uint64(max(u.Allowed, 0)))
	return h.prompt("autopanel.title.prompt.driveQuota", "autopanel.label.prompt.driveQuota", was, func(text string) error {
		allowed, ok := driveSize(text)
		if strings.TrimSpace(text) == was {
			allowed, ok = u.Allowed, true // it is shown rounded: left as it is, it stays exactly
		}
		switch {
		case !ok:
			h.promptRefused(h.tr("autopanel.notice.drives.size"))
			return nil
		case h.busy:
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.SetDriveQuota(ctx, u.Member, allowed) }, func(err error) {
			h.busy = false
			switch {
			case errors.Is(err, drive.ErrQuotaInUse):
				h.promptRefused(h.tr("autopanel.notice.drives.inUse"))
			case err != nil:
				h.promptRefused(h.trf("autopanel.notice.app.error", err.Error()))
			default:
				h.promptDone()
				h.say(h.trf("autopanel.notice.drives.quota", u.Member, bytesText(uint64(allowed))))
				h.loadDrives()
			}
		})
		return nil
	})
}

// removeDrive is Remove drive: the member's name is typed, for every file of
// theirs goes for good.
func (h *host) removeDrive(row int) error {
	u, ok := h.driveAt(row)
	if !ok {
		return nil
	}
	return h.prompt("autopanel.title.prompt.driveRemove", "autopanel.label.prompt.driveRemove", "", func(text string) error {
		switch {
		case strings.TrimSpace(text) != u.Member:
			h.promptRefused(h.trf("autopanel.notice.drives.name", u.Member))
			return nil
		case h.busy:
			h.promptRefused(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.RemoveDrive(ctx, u.Member) }, func(err error) {
			h.busy = false
			if err != nil {
				h.promptRefused(h.trf("autopanel.notice.app.error", err.Error()))
				return
			}
			h.promptDone()
			h.say(h.trf("autopanel.notice.drives.removed", u.Member))
			h.loadDrives()
		})
		return nil
	})
}

// openDriveDevices is Devices: the selected member's, in a dialog.
func (h *host) openDriveDevices(row int) error {
	u, ok := h.driveAt(row)
	if ok {
		h.loadDriveDevices(u.Member, true)
	}
	return nil
}

// loadDriveDevices reads a member's devices into the dialog; open opens it.
func (h *host) loadDriveDevices(member string, open bool) {
	// A second read of the same member takes over the first one's opening.
	h.drv.opening = open || h.drv.opening && h.drv.asked == member
	h.drv.asked = member
	h.drv.seq++
	seq := h.drv.seq
	var list []drive.MemberDevice
	h.background(func(ctx context.Context) error {
		var err error
		list, err = h.client.DriveDevices(ctx, member)
		return err
	}, func(err error) {
		if seq != h.drv.seq {
			return // another member's were asked for
		}
		d := &h.drv
		open := d.opening
		d.opening = false
		if err != nil {
			h.failed(err)
			return
		}
		d.of, d.list = member, list
		rows := make([]tuidecl.Row, 0, len(list))
		for _, v := range list {
			rows = append(rows, tuidecl.Row{"key": strconv.FormatInt(v.ID, 10), "made": moment(v.Made, "-"), "seen": moment(v.Seen, h.tr("autopanel.value.drives.never")), "ends": moment(v.Ends, "-")})
		}
		d.devices.Reset(rows)
		_ = h.p.Set("App.driveDevicesTitle", h.trf("autopanel.title.list.driveDevices", member, len(list)))
		if open {
			if err := h.p.Call("driveDevicesDialog", "open"); err != nil {
				h.failed(err)
			}
		}
	})
}

// removeDriveDevice asks before the device at row of the dialog is ended.
func (h *host) removeDriveDevice(row int) error {
	d := &h.drv
	if row < 0 || row >= len(d.list) {
		h.say(h.tr("autopanel.notice.drives.noDevice"))
		return nil
	}
	member, v := d.of, d.list[row]
	return h.ask("autopanel.title.confirm.driveDevice", h.trf("autopanel.question.drives.device", member, moment(v.Made, "-")), func() error {
		if h.busy {
			h.say(h.tr("autopanel.notice.app.busy"))
			return nil
		}
		h.busy = true
		h.background(func(ctx context.Context) error { return h.client.RemoveDriveDevice(ctx, member, v.ID) }, func(err error) {
			h.busy = false
			if err != nil {
				h.failed(err)
			} else {
				h.say(h.trf("autopanel.notice.drives.device", member))
			}
			if h.drv.asked == member { // else another member's are on screen, or on their way
				h.loadDriveDevices(member, false)
			}
		})
		return nil
	})
}
