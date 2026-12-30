//go:build linux

package app

import (
	"context"
	"log/slog"

	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
)

const (
	// driveUser is the drive's process's user and group.
	driveUser = "autopanel-drive"

	systemDriveCoreSocket = "/run/autopanel-drive-core/core.sock"
)

// DriveCoreSocket is where the drive's process asks the core.
func DriveCoreSocket() string { return env("AUTOPANEL_DRIVE_CORE_SOCKET", systemDriveCoreSocket) }

// serveDriveCore answers the drive's process until ctx ends: as root, on a
// host that has its user. With no such user nothing listens.
func serveDriveCore(ctx context.Context, core hostdrive.Core, log *slog.Logger) error {
	l, ok, err := listenForUser(ctx, DriveCoreSocket(), driveUser, func(err error) {
		log.Warn("drive: a peer refused on the core's socket", "err", err)
	})
	if err != nil || !ok {
		return err
	}
	go func() {
		if err := hostdrive.ServeCore(l, core); err != nil && ctx.Err() == nil {
			log.Error("drive: the core's socket stopped", "err", err)
		}
	}()
	return nil
}
