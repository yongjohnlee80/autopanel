package ui

import (
	"slices"
	"testing"

	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

const gib = int64(1) << 30

func withDrives() *fakeClient {
	f := newFakeClient()
	f.drives = Drives{On: true, Bucket: drive.Bucket{Name: "my-drive", Endpoint: "https://s3.example.com"},
		Sweep:   drive.SweepState{Owed: 4, Late: 1, Astray: []string{"min"}, Found: drive.Found{Tried: 1_800_000_000, Why: drive.WhyBucket}},
		Members: []drive.Usage{{Member: "ana", Allowed: 10 * gib, Used: 3 * gib, Trash: gib, Kept: gib / 2, Nodes: 412}, {Member: "min", Allowed: 5 * gib, Used: 1 << 20, Nodes: 3}}}
	f.driveDevs = map[string][]drive.MemberDevice{"ana": {{ID: 7, Made: 1_800_000_000}, {ID: 9, Made: 1_800_000_000, Seen: 1_800_600_000, Ends: 1_900_000_000}}}
	return f
}

// TestTheDrivesPanel: Users › Drives lists the members' drives with the
// selected one's figures and how the drive itself stands. Quota takes a size,
// and says one that is none or too small; Devices lists a member's and ends
// one; Remove drive wants the member's name typed.
func TestTheDrivesPanel(t *testing.T) {
	f := withDrives()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openDrives)
	for _, part := range []string{"Members\u2019 drives · 2 · read at", "ana", "3.0 GiB", "10.0 GiB", "412", "512.0 MiB", "The drive itself", "my-drive", "https://s3.example.com",
		"4, and 1 of them", "bucket refused or did not", "Figures don\u2019t add up"} {
		s.WaitForText(t, part)
	}
	asks := func(want ...string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.driveAsks, want) {
			t.Fatalf("the daemon was asked %q, want %q", f.driveAsks, want)
		}
	}
	clear := func(n int) {
		for range n {
			s.Keys(t, backspace)
		}
	}

	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "What may this drive hold?")
	clear(len("10.0 GiB"))
	s.Keys(t, decltest.Type("20")...)
	s.Keys(t, enter)
	s.WaitForText(t, "Give a size with its unit")
	clear(2)
	s.Keys(t, decltest.Type("1 GB")...)
	s.Keys(t, enter)
	s.WaitForText(t, "already holds more than that")
	asks()
	clear(4)
	s.Keys(t, decltest.Type("20 GB")...)
	s.Keys(t, enter)
	s.WaitForText(t, "ana may keep 20.0 GiB now")
	asks("quota ana 21474836480")

	s.Keys(t, decltest.Rune('v'))
	s.WaitForText(t, "Devices of ana · 2")
	s.WaitForText(t, "never")
	s.Keys(t, decltest.Rune('r'))
	s.WaitForText(t, "Remove this device?")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "Devices of ana · 1")
	asks("quota ana 21474836480", "device ana 7")
	s.Keys(t, escape)
	gone(t, s, "Devices of ana")

	s.Keys(t, decltest.Rune('r'))
	s.WaitForText(t, "Remove this drive for good")
	s.Keys(t, decltest.Type("min")...)
	s.Keys(t, enter)
	s.WaitForText(t, "That is not ana. Nothing was removed")
	asks("quota ana 21474836480", "device ana 7")
	clear(3)
	s.Keys(t, decltest.Type("ana")...)
	s.Keys(t, enter)
	s.WaitForText(t, "The drive of ana was removed")
	s.WaitForText(t, "Members\u2019 drives · 1 · read at")
	asks("quota ana 21474836480", "device ana 7", "remove ana")
}

// TestADeviceRemovedLate: a removal that ends once another dialog was asked for
// leaves that one alone, whether its list is there or still on its way; asked
// for again meanwhile, the same member's still opens, without the device.
func TestADeviceRemovedLate(t *testing.T) {
	for _, c := range []struct {
		name, next, want string
		row              int
		held             bool
	}{
		{"another member's is open", "min", "Devices of min · 1", 1, false},
		{"another member's is on its way", "min", "Devices of min · 1", 1, true},
		{"the same member's is on its way", "ana", "Devices of ana · 1", 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := withDrives()
			f.driveDevs["min"] = []drive.MemberDevice{{ID: 11, Made: 1_800_000_000}}
			end, list := make(chan struct{}), make(chan struct{})
			f.driveHold = map[string]chan struct{}{"end": end}
			h, s := startHost(t, f)
			s.WaitForText(t, "CA LE staging")
			run(t, h, h.openDrives)
			s.WaitForText(t, "412")
			s.Keys(t, decltest.Rune('v'))
			s.WaitForText(t, "Devices of ana · 2")
			s.Keys(t, decltest.Rune('r'))
			s.WaitForText(t, "Remove this device?")
			s.Keys(t, decltest.Type("y")...)
			gone(t, s, "Remove this device?")
			s.Keys(t, escape)
			gone(t, s, "Devices of ana")

			if c.held {
				f.mu.Lock()
				f.driveHold[c.next] = list
				f.mu.Unlock()
			}
			run(t, h, func() error { return h.openDriveDevices(c.row) })
			if !c.held {
				s.WaitForText(t, c.want)
			}
			close(end)
			for busy := true; busy; { // the dialog may cover the notice
				run(t, h, func() error { busy = h.busy; return nil })
			}
			close(list)
			s.WaitForText(t, c.want)
			run(t, h, func() error {
				if h.drv.asked != c.next || h.drv.of != c.next || len(h.drv.list) != 1 {
					t.Errorf("the dialog is %s's with %d devices, and %s's were asked for last; want %s's", h.drv.of, len(h.drv.list), h.drv.asked, c.next)
				}
				return nil
			})
		})
	}
}

// TestADriveThatIsOff: with no bucket and nobody's drive the panel says so, and
// its buttons have nothing to act on.
func TestADriveThatIsOff(t *testing.T) {
	h, s := startHost(t, newFakeClient())
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openDrives)
	for _, part := range []string{"No member has used a drive yet.", "off", "none is set", "nothing", "not since the start"} {
		s.WaitForText(t, part)
	}
	for _, key := range "uvr" {
		s.Keys(t, decltest.Rune(key))
		s.WaitForText(t, "Select a drive first")
	}
}

// TestADrivesSize: as a person writes one; a number alone is none.
func TestADrivesSize(t *testing.T) {
	for text, want := range map[string]int64{"50 GB": 50 * gib, "50gb": 50 * gib, " 1.5 TiB ": 1536 * gib, "800M": 800 << 20, "10.0 GiB": 10 * gib, "512 KB": 512 << 10, "0 GB": 0, "900 B": 900} {
		if got, ok := driveSize(text); !ok || got != want {
			t.Errorf("%q: %d, %v; want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "50", "GB", "-1 GB", "1.2.3 GB", "5 XB", "5 GBB", "5 I", "5 IB", "5 GMB", "9999999 TB", "5 GB more"} {
		if got, ok := driveSize(text); ok {
			t.Errorf("%q is taken for %d", text, got)
		}
	}
}
