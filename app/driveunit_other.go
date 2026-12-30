//go:build !linux

package app

import (
	"context"
	"errors"
	"log/slog"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
)

func DriveProcess(*slog.Logger) error { return errors.New("the drive's process runs on Linux") }

func keepDriveUnit(context.Context, coredrive.Switch, *slog.Logger) func(context.Context) {
	return func(context.Context) {}
}

type driveProbe struct{ log *slog.Logger }

func (driveProbe) Probe(context.Context, coredrive.Settings) error { return coredrive.ErrProbe }
