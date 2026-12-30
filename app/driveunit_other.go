//go:build !linux

package app

import (
	"context"
	"errors"
	"log/slog"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
)

func DriveProcess(*slog.Logger) error { return errors.New("the drive's process runs on Linux") }

func haltDriveUnit(context.Context) error { return nil }

func keepDriveUnit(context.Context, func(context.Context) (bool, error), *slog.Logger) (func(context.Context), func()) {
	return func(context.Context) {}, func() {}
}

type driveProbe struct{ log *slog.Logger }

func (driveProbe) Probe(context.Context, coredrive.Settings) error { return coredrive.ErrProbe }
