package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/yongjohnlee80/autopanel/core/audit"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
)

// driveTidyEvery is how often the drive's clock work is done.
const driveTidyEvery = time.Hour

// tidyDrives ends what the clock ends in the members' drives (Drive.Tidy),
// at once and then every so often, until ctx ends. It runs with the drive off
// too: a trash is emptied, and a quota given back, on the day it is due. A
// pass that fails is said and tried again at the next one.
func tidyDrives(ctx context.Context, d interface {
	Tidy(ctx context.Context) (coredrive.Tidied, error)
}, every time.Duration, log *slog.Logger) error {
	ctx = audit.WithActor(ctx, "autopanel") // nobody asked: the log says so
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		did, err := d.Tidy(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Error("drive: a part of the hourly pass failed; the next one tries it again", "err", err)
		}
		if did != (coredrive.Tidied{}) {
			log.Info("drive: ended what was due", "uploads", did.Uploads, "trashed", did.Trashed, "replaced", did.Replaced)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
