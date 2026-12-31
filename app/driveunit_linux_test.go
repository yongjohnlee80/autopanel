package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	hostmail "github.com/yongjohnlee80/autopanel/host/mail"
)

// TestATryOfABucketRunsAsTheDrive: the drive's user, confined, with nothing
// of the settings in its arguments.
func TestATryOfABucketRunsAsTheDrive(t *testing.T) {
	args := driveCheckUnit("/usr/local/bin/autopanel")
	for _, want := range []string{"--pipe", "--wait", "--property=User=autopanel-drive", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict"} {
		if !slices.Contains(args, want) {
			t.Errorf("%s is missing from %q", want, args)
		}
	}
	if got := args[len(args)-3:]; !slices.Equal(got, []string{"--", "/usr/local/bin/autopanel", "--drive-check"}) {
		t.Errorf("it runs %q", got)
	}
	if err := driveCheck(strings.NewReader("no settings")); err == nil || strings.Contains(err.Error(), "no settings\"") {
		t.Errorf("no settings: %v", err)
	}
}

// TestTheDrivesUnit: the unit, the installer and the code name the same
// sockets and user; the sum of the drive's own buffers is well inside the
// unit's limit; and it is never in the gate's group.
func TestTheDrivesUnit(t *testing.T) {
	b, err := os.ReadFile("../deploy/autopanel-drive.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	for _, want := range []string{"\nUser=" + driveUser + "\n", "\nGroup=" + driveUser + "\n", "AUTOPANEL_DRIVE_SOCKET=" + systemDriveSocket + "\n",
		"AUTOPANEL_DRIVE_CORE_SOCKET=" + systemDriveCoreSocket + "\n", "\nMemoryMax=192M\n", "\nGOMEMLIMIT"[1:], "\nNoNewPrivileges=yes\n", "\nCapabilityBoundingSet=\n", "\nLimitCORE=0\n"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
	if strings.Contains(unit, "SupplementaryGroups") || strings.Contains(unit, "[Install]") {
		t.Error("the unit joins a group, or starts by itself")
	}
	n, part := hostdrive.DefaultCounts(), 2*(coredrive.DefaultLimits().Chunk+16)
	if sum := n.Uploads*part + n.Downloads*(part/2); sum > 64<<20+1024 {
		t.Errorf("the transfers at once hold %d MiB of buffers", sum>>20)
	}
	if l := coredrive.DefaultLimits(); l.UploadsAll != n.Uploads || l.UploadsMember != n.UploadsMember {
		t.Errorf("the core lets %d and %d uploads begin; the process has places for %d and %d", l.UploadsMember, l.UploadsAll, n.UploadsMember, n.Uploads)
	}
	if tm, l := hostdrive.DefaultTimes(), coredrive.DefaultLimits(); tm.Lease != l.Lease || tm.Upload != l.Upload {
		t.Errorf("the process counts a lease of %s and an upload of %s; the core %s and %s", tm.Lease, tm.Upload, l.Lease, l.Upload)
	}
	for _, f := range []string{"../install.sh", "../uninstall.sh"} {
		s, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"DRIVE_USER=" + driveUser + "\n", "autopanel-drive.service", "systemctl stop autopanel-drive "} {
			if !strings.Contains(string(s), want) {
				t.Errorf("%s lacks %q", f, want)
			}
		}
	}
}

// TestACoreThatIsNotRootKeepsNoUnit: it runs no process of the drive's, so
// there is none to stop or to follow, and giving up on a bucket is not held up
// by a systemctl it may not use.
func TestACoreThatIsNotRootKeepsNoUnit(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("runs as root: it would stop this host's own unit")
	}
	k := keepDriveUnit(func(context.Context) (bool, error) {
		t.Error("it looked whether the process is to run")
		return true, nil
	}, slog.New(slog.DiscardHandler))
	k.follow(t.Context())
	k.turned(t.Context())
	release, err := k.halt(t.Context())
	if err != nil {
		t.Fatalf("the stop: %v", err)
	}
	release()
}

// TestARequestThatIsGoneAsksNothingOfTheHost: with its context over, neither
// the job nor the stop runs the host's tool, and neither is taken for done.
func TestARequestThatIsGoneAsksNothingOfTheHost(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for what, ask := range map[string]func() error{
		"a start": func() error { return driveUnitJob(gone, true) },
		"a stop":  func() error { return driveUnitJob(gone, false) },
		"a halt":  func() error { return haltDriveUnit(gone) },
	} {
		if err := ask(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v, want the context's end", what, err)
		}
	}
}

// TestTheMailPagesUnit: the unit, the installer and the code name the same
// sockets and user; it reaches loopback alone; and it is never in the gate's
// group.
func TestTheMailPagesUnit(t *testing.T) {
	b, err := os.ReadFile("../deploy/autopanel-mail.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	for _, want := range []string{"\nUser=" + hostmail.PageUser + "\n", "\nGroup=" + hostmail.PageUser + "\n", "AUTOPANEL_MAIL_SOCKET=" + systemMailSocket + "\n",
		"AUTOPANEL_MAIL_AUTH_SOCKET=" + systemMailAuthSocket + "\n", "\nMemoryMax=64M\n", "\nNoNewPrivileges=yes\n", "\nCapabilityBoundingSet=\n", "\nLimitCORE=0\n",
		"\nIPAddressDeny=any\nIPAddressAllow=127.0.0.1\n", "\nRestrictAddressFamilies=AF_UNIX AF_INET\n", "/usr/local/bin/autopanel --mail\n"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
	if strings.Contains(unit, "SupplementaryGroups") || strings.Contains(unit, "[Install]") {
		t.Error("the unit joins a group, or starts by itself")
	}
	for f, more := range map[string]string{"../install.sh": "useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin \"$MAIL_USER\"", "../uninstall.sh": "\"$MAIL_UNIT\"", "../Makefile": ""} {
		s, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"autopanel-mail.service", more} {
			if !strings.Contains(string(s), want) {
				t.Errorf("%s lacks %q", f, want)
			}
		}
		if f != "../Makefile" && !strings.Contains(string(s), "MAIL_USER="+hostmail.PageUser+"\n") {
			t.Errorf("%s names another user", f)
		}
	}
}
