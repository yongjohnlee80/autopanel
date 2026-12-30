package app

import (
	"context"
	"errors"
	"log/slog"
	"strconv"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
)

// driveChecks are the drive's host checks:
//
//   - drive-keeps-old, an alert: the bucket keeps old versions, so nothing
//     that is removed goes, and the sweep has stopped;
//   - drive-late, an alert: contents that have been dead for a day are still
//     in the bucket. Not said beside the first, which is why;
//   - drive-unknown, a notice: the bucket has objects no content has;
//   - drive-figures, an alert: how many drives' figures are not what their
//     rows add up to. Whose they are is an administrator's to know
//     (drive.sweep.get): a viewer's token reads these checks.
//
// What a sweep has not looked at yet is no finding: drive.sweep.get says when
// it last did.
//
// Decision: docs/decisions/drive.md#what-the-sweep-found
func driveChecks(d *coredrive.Drive, keep *coredrive.Buckets, log *slog.Logger) func(context.Context) []Check {
	return func(ctx context.Context) (out []Check) {
		failed := func(what string, err error) bool {
			if err != nil {
				log.Error("drive: a host check could not be made", "check", what, "err", err)
			}
			return err != nil
		}
		found, err := keep.Found(ctx)
		if errors.Is(err, coredrive.ErrNoBucket) || errors.Is(err, coredrive.ErrLocked) {
			err = nil // states of the host; what the rows say is asked all the same
		}
		failed("drive-unknown", err)
		if found.Why == coredrive.WhyKeepsOld {
			out = append(out, Check{ID: "drive-keeps-old", Severity: alert})
		} else if n, err := d.Late(ctx); !failed("drive-late", err) && n > 0 {
			out = append(out, Check{ID: "drive-late", Severity: alert, Detail: strconv.FormatInt(n, 10)})
		}
		if found.Unknown > 0 {
			out = append(out, Check{ID: "drive-unknown", Severity: notice, Detail: strconv.Itoa(found.Unknown)})
		}
		if names, err := d.Astray(ctx); !failed("drive-figures", err) && len(names) > 0 {
			out = append(out, Check{ID: "drive-figures", Severity: alert, Detail: strconv.Itoa(len(names))})
		}
		return out
	}
}
