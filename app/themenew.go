package app

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	kit "github.com/yongjohnlee80/autopanel/site"
)

// themeReadme is the starter's README.md: what a theme may hold, and how it is
// tried.
//
//go:embed themenew.md
var themeReadme []byte

// siteThemeNew is autopanel --site-theme-new <folder>: a theme to start from,
// the kit's own layouts and a README. A site with it looks as the journal does. It needs no
// core and no root: the folder is the caller's. One that is there is left alone.
func siteThemeNew(folder string, stdout, stderr io.Writer) int {
	if err := writeStarter(folder); err != nil {
		if errors.Is(err, fs.ErrExist) {
			err = fmt.Errorf("%s is there already; name a folder that is not", folder)
		}
		fmt.Fprintln(stderr, "autopanel --site-theme-new:", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s holds the three layouts of AutoPanel's own look. Change them, delete those you don't want to change, and add the folder in Sites › Themes.\n", folder)
	return 0
}

// writeStarter makes folder and writes the theme into it. It deletes nothing when
// it cannot end: what is in the folder by then may be somebody's.
func writeStarter(folder string) error {
	if err := os.Mkdir(folder, 0o755); err != nil {
		return err
	}
	if err := fillStarter(folder); err != nil {
		return fmt.Errorf("%s is not whole, delete it before you try again: %w", folder, err)
	}
	return nil
}

func fillStarter(folder string) error {
	if err := os.WriteFile(filepath.Join(folder, "README.md"), themeReadme, 0o644); err != nil {
		return err
	}
	for _, dir := range []string{"layouts", "components", "styles", "assets"} {
		if err := os.Mkdir(filepath.Join(folder, dir), 0o755); err != nil {
			return err
		}
	}
	layouts, err := fs.Sub(kit.Layouts, "src/layouts")
	if err != nil {
		return err
	}
	files, err := fs.Glob(layouts, "*.astro")
	if err != nil {
		return err
	}
	for _, name := range files {
		data, err := fs.ReadFile(layouts, name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(folder, "layouts", name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
