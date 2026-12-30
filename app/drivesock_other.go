//go:build !linux

package app

import (
	"context"
	"log/slog"

	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
)

func serveDriveCore(context.Context, hostdrive.Core, *slog.Logger) error { return nil }
