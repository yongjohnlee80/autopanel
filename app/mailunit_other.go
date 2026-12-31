//go:build !linux

package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/yongjohnlee80/autopanel/host/webmail"
)

func MailSocket() string { return "" }

func MailProcess(*slog.Logger) error { return errors.New("the mail page's process runs on Linux") }

func serveMailCore(context.Context, webmail.Core, *slog.Logger) error { return nil }

func keepMailUnit(func(context.Context) (bool, error), *slog.Logger) *keeper { return nil }
