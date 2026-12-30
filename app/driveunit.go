//go:build linux

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"syscall"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

const (
	driveUnit         = "autopanel-drive.service"
	systemDriveSocket = "/run/autopanel-drive/drive.sock"
)

// DriveSocket is where the drive's process answers the gate.
func DriveSocket() string { return env("AUTOPANEL_DRIVE_SOCKET", systemDriveSocket) }

// DriveProcess is the drive's process (autopanel --drive). Its unit confines
// it to the gate's socket, the core's, and the bucket.
func DriveProcess(log *slog.Logger) error {
	sock := DriveSocket()
	if err := os.Remove(sock); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer l.Close()
	// The socket takes its directory's group (setgid, the unit's), which is
	// the gate's: that group alone may connect.
	if err := os.Chmod(sock, 0o660); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("autopanel drive answering", "socket", sock)
	return hostdrive.NewServer(hostdrive.NewClient(DriveCoreSocket()), openBucket, hostdrive.DefaultTimes(), hostdrive.DefaultCounts(), log).Serve(ctx, l)
}

// driveUnitJob asks for the drive's process to run or to stop. It does not
// wait for it: a stop lets uploads under way be given up first.
func driveUnitJob(ctx context.Context, on bool) error {
	verb := "stop"
	if on {
		verb = "start"
	}
	_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "--no-block", verb, driveUnit)
	return err
}

// haltDriveUnit stops the drive's process and waits until it has: its unit
// gives it 75 seconds. A core that is not root runs none.
func haltDriveUnit(ctx context.Context) error {
	if os.Getuid() != 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "stop", driveUnit)
	return err
}

// keepDriveUnit runs the drive's process while it is wanted, and stops it
// while it is not, from follow on until ctx ends. turned is what to call when
// that may have changed. Nothing is kept by a core that is not root, or on a
// host that lacks the unit.
func keepDriveUnit(ctx context.Context, wanted func(context.Context) (bool, error), log *slog.Logger) (turned func(context.Context), follow func()) {
	none := func(context.Context) {}
	if os.Getuid() != 0 {
		return none, func() {}
	}
	if _, err := os.Stat(filepath.Join("/etc/systemd/system", driveUnit)); err != nil {
		return none, func() {}
	}
	k := newKeeper(wanted, driveUnitJob, log)
	return k.turned, func() { go k.run(ctx) }
}

// driveProbe is the drive's Prober: the drive's own program, in a transient
// unit under the drive's user, so that the core reaches no bucket itself and
// what is tried is what will be used.
type driveProbe struct{ log *slog.Logger }

// notTried is ErrProbe saying what stood in the way, in words of its own.
type notTried string

func (n notTried) Error() string        { return coredrive.ErrProbe.Error() + ": " + string(n) }
func (n notTried) Unwrap() error        { return coredrive.ErrProbe }
func (n notTried) PublicDetail() string { return string(n) }

func (p driveProbe) Probe(ctx context.Context, s coredrive.Settings) error {
	if os.Getuid() != 0 {
		return notTried("the core does not run as root, so it has no program of the drive's to try it with")
	}
	if _, err := user.Lookup(driveUser); err != nil {
		return notTried("this host has no user " + driveUser + ": run install.sh again")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := json.Marshal(hostdrive.Settings{Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Name, PathStyle: s.PathStyle, KeyID: s.KeyID, Secret: s.Secret})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, driveCheckTime+30*time.Second)
	defer cancel()
	if _, err := hostcmd.Feed(ctx, hostcmd.SystemdRun, in, driveCheckUnit(self)...); err != nil {
		// The bucket's own words are for the log: they are another host's.
		p.log.Warn("drive: a bucket that was tried did not pass", "endpoint", s.Endpoint, "bucket", s.Name, "err", err)
		return notTried("the bucket's answer is in the core's log")
	}
	return nil
}

// driveCheckUnit is the transient unit a try runs in: the drive's user, and
// the confinement of the drive's own unit that a minute's work needs.
func driveCheckUnit(self string) []string {
	args := []string{"--pipe", "--wait", "--collect", "--quiet", "--service-type=exec"}
	for _, p := range []string{"User=" + driveUser, "Group=" + driveUser, "MemoryMax=128M", "MemorySwapMax=0", "TasksMax=64", "RuntimeMaxSec=90",
		"CapabilityBoundingSet=", "NoNewPrivileges=yes", "ProtectSystem=strict", "ProtectHome=yes", "PrivateTmp=yes", "PrivateDevices=yes",
		"ProtectProc=invisible", "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6", "RestrictNamespaces=yes",
		"InaccessiblePaths=-/var/lib/autopanel -/etc/autopanel -/run/autopanel-core -/run/autopanel-link"} {
		args = append(args, "--property="+p)
	}
	return append(args, "--", self, "--drive-check")
}
