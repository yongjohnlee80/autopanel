//go:build !linux

package app

import (
	"log/slog"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// siteBuilds builds nothing off Linux.
func siteBuilds(Config, coresite.Store, *slog.Logger) (*coresite.Builds, error) { return nil, nil }

// readTheme: no site is built here, so no theme is read.
var readTheme func(dir string) ([]coresite.ThemeFile, error)
