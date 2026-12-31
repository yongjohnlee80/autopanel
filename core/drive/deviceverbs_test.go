package drive_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

func TestTheDeviceVerbs(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		sw := &lever{on: true}
		m := drive.NewModule(r.d, callers{"ann": {ID: ann}, "bob": {ID: r.who("bob")}, "adm": {ID: r.admin("adm")}}, sw)
		docs := r.mkdir("ann", 0, "Docs")

		// no passphrase, no device
		for pass, want := range map[string]error{"": drive.ErrPassphrase, "a guess": drive.ErrPassphrase, "again": drive.ErrWait} {
			if made, err := call[drive.MadeDevice](t, m, "ann", "drive.device.add", drive.DeviceAsk{Name: "laptop", Passphrase: pass}); !errors.Is(err, want) || made.Secret != "" {
				t.Errorf("%q: %+v, %v", pass, made.DeviceView, err)
			}
		}
		for _, days := range []int64{-1, 3651} {
			if _, err := call[drive.MadeDevice](t, m, "ann", "drive.device.add", drive.DeviceAsk{Name: "laptop", Days: days, Passphrase: "a passphrase"}); !errors.Is(err, module.ErrInvalidParams) {
				t.Errorf("%d days: %v", days, err)
			}
		}
		if list, err := call[[]drive.DeviceView](t, m, "ann", "drive.device.list", nil); err != nil || list == nil || len(list) != 0 {
			t.Fatalf("devices before the first: %v, %v", list, err)
		}

		made, err := call[drive.MadeDevice](t, m, "ann", "drive.device.add", drive.DeviceAsk{Name: "Ann's laptop", Folder: docs, Write: true, Days: 2, Passphrase: "a passphrase"})
		r.must(err)
		want := drive.DeviceView{ID: made.ID, Name: "Ann's laptop", Folder: docs, Write: true, Made: r.now(), Ends: r.now() + 2*86400}
		if made.DeviceView != want || made.User != "ann" {
			t.Fatalf("made %+v for %q", made.DeviceView, made.User)
		}
		if who, by, err := r.d.SignIn(r.ctx, made.User, made.Secret); err != nil || who != ann || by.Device != made.ID {
			t.Fatalf("what was shown does not sign in: %v", err)
		}
		want.Seen, want.In = r.now(), "Docs"
		if list, err := call[[]drive.DeviceView](t, m, "ann", "drive.device.list", nil); err != nil || len(list) != 1 || list[0] != want {
			t.Fatalf("devices: %+v, %v", list, err)
		}

		// another member sees none of it, and ends none of it
		if list, err := call[[]drive.DeviceView](t, m, "bob", "drive.device.list", nil); err != nil || len(list) != 0 {
			t.Errorf("another member's list: %+v, %v", list, err)
		}
		if _, err := call[struct{}](t, m, "bob", "drive.device.revoke", drive.DeviceAsk{ID: made.ID}); !errors.Is(err, drive.ErrNoDevice) {
			t.Errorf("another member's device revoked: %v", err)
		}

		// an administrator sees that it is there, and not the member's words
		held, err := call[[]map[string]any](t, m, "adm", "drive.member.devices", drive.DeviceAsk{Name: "ann"})
		if err != nil || len(held) != 1 || len(held[0]) != 4 || held[0]["name"] != nil || held[0]["folder"] != nil {
			t.Errorf("a member's devices, to an administrator: %v, %v", held, err)
		}
		if _, err := call[[]drive.MemberDevice](t, m, "adm", "drive.member.devices", drive.DeviceAsk{Name: "nobody"}); !errors.Is(err, drive.ErrNoMember) {
			t.Errorf("nobody's devices: %v", err)
		}
		if _, err := call[struct{}](t, m, "adm", "drive.member.device.revoke", drive.DeviceAsk{Name: "bob", ID: made.ID}); !errors.Is(err, drive.ErrNoDevice) {
			t.Errorf("a device revoked as another member's: %v", err)
		}

		// off, the member's verbs answer nothing; a lost laptop is ended still
		sw.on = false
		for verb, param := range map[string]any{
			"drive.device.add":    drive.DeviceAsk{Name: "x", Passphrase: "a passphrase"},
			"drive.device.list":   nil,
			"drive.device.revoke": drive.DeviceAsk{ID: made.ID},
		} {
			if _, err := call[any](t, m, "ann", verb, param); !errors.Is(err, drive.ErrOff) {
				t.Errorf("%s with the drive off: %v", verb, err)
			}
		}
		_, err = call[struct{}](t, m, "adm", "drive.member.device.revoke", drive.DeviceAsk{Name: "ann", ID: made.ID})
		r.must(err)
		if _, _, err := r.d.SignIn(r.ctx, made.User, made.Secret); !errors.Is(err, drive.ErrNotMember) {
			t.Errorf("a revoked device: %v", err)
		}
		if strings.Contains(made.Secret, " ") {
			t.Errorf("a secret with a space in it")
		}
	})
}

// TestADevicesListSaysItsFolder: by the name it has now, and none once its
// member can't open it; and the figures say where devices open the drive.
func TestADevicesListSaysItsFolder(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann, bob := r.who("ann"), r.who("bob")
		docs, theirs := r.mkdir("ann", 0, "Docs"), r.mkdir("bob", 0, "Theirs")
		r.share("bob", theirs, "ann", "read")
		r.device("ann", drive.NewDevice{})
		r.device("ann", drive.NewDevice{Folder: docs})
		r.device("ann", drive.NewDevice{Folder: theirs})
		says := func(when string, want ...string) {
			t.Helper()
			list, err := r.d.Devices(r.ctx, ann)
			r.must(err)
			got := []string{}
			for _, v := range list {
				got = append(got, v.In)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q, want %q", when, got, want)
			}
		}
		says("at first", "", "Docs", "Theirs")
		r.must2(r.d.Rename(r.ctx, ann, docs, "Papers"))
		says("renamed", "", "Papers", "Theirs")
		r.must(r.d.SetShare(r.ctx, bob, theirs, "ann", "none"))
		r.must(r.d.Trash(r.ctx, ann, docs))
		says("unshared, and in the trash", "", "", "")

		sw := &lever{on: true}
		m := drive.NewModule(r.d, callers{"ann": {ID: ann}}, sw)
		for _, host := range []string{"", "files.example.com"} {
			m.SetDeviceHost(func() string { return host })
			if u, err := call[drive.OwnUsage](t, m, "ann", "drive.quota", nil); err != nil || u.DeviceHost != host || u.Allowed != r.limits().Quota {
				t.Errorf("the figures with %q: %+v, %v", host, u, err)
			}
		}
	})
}

// TestADevicesNameIsCountedInLetters: of any script, as its member counts them.
func TestADevicesNameIsCountedInLetters(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		for name, want := range map[string]error{strings.Repeat("a", 64): nil, strings.Repeat("a", 65): drive.ErrBadDevice, strings.Repeat("\uae30", 64): nil, strings.Repeat("\uae30", 65): drive.ErrBadDevice, " ": drive.ErrBadDevice} {
			v, _, _, err := r.d.AddDevice(r.ctx, r.who("ann"), drive.NewDevice{Name: name})
			if !errors.Is(err, want) || err == nil && (want != nil || v.Name != name) {
				t.Errorf("a name of %d bytes: %v, want %v", len(name), err, want)
			}
		}
	})
}
