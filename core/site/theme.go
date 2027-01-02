package site

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// A THEME OF THE OWNER'S — a folder of layouts, with the components, the
// stylesheets, the images and the fonts they use. It is code, and is run in
// the builder's container alone: here it is files, looked at by their names
// and sizes, kept whole and replaced whole.
//
// Decision: docs/decisions/site.md#a-theme-is-the-hosts-and-a-site-names-it

// ThemeFile is one file of a theme, by its path in it.
type ThemeFile struct {
	Path string // "layouts/Article.astro"
	Data []byte
}

// Theme is a theme as the store lists it.
type Theme struct {
	Name   string   `json:"name"`
	Files  int      `json:"files"`
	Bytes  int64    `json:"bytes"`
	SHA256 string   `json:"sha256"`
	At     int64    `json:"at"`    // when it was put
	Sites  []string `json:"sites"` // the hosts whose configuration names it
}

// The most a theme holds.
const (
	MaxThemeFiles = 500
	MaxThemeBytes = 5 << 20
	MaxThemeFile  = 1 << 20
)

// themeDirs are a theme's folders, one level deep each, with the types a file
// in it may have. What is in assets is served, so it holds images and fonts;
// the rest is the theme's source.
var themeDirs = map[string]string{
	"layouts":    ".astro",
	"components": ".astro .ts .json",
	"styles":     ".css",
	"assets":     freeDirs[ThemeDir],
}

// themeLayouts are the layouts a theme may give, one or more of them.
var themeLayouts = []string{"layouts/Article.astro", "layouts/List.astro", "layouts/Home.astro", "layouts/Search.astro"}

var (
	ErrThemeName = errors.New("site: a theme's name is lower-case letters, digits and hyphens, at most 32, and not one of the kit's")
	ErrThemeBad  = errors.New("site: the folder is no theme")
	ErrNoTheme   = errors.New("site: this host has no such theme")
	ErrThemeUsed = errors.New("site: a site names the theme")
	ErrNoThemes  = errors.New("site: this core reads no folder of the host")
)

// themeError is one of them with what it is about.
type themeError struct {
	err    error
	detail string
}

func (e *themeError) Error() string        { return e.err.Error() + ": " + e.detail }
func (e *themeError) Unwrap() error        { return e.err }
func (e *themeError) PublicDetail() string { return e.detail }

// ThemeUsed is ErrThemeUsed, naming the sites.
func ThemeUsed(hosts []string) error {
	return &themeError{ErrThemeUsed, strings.Join(hosts, ", ")}
}

// BadTheme is ErrThemeBad, saying which file and why.
func BadTheme(format string, a ...any) error {
	return &themeError{ErrThemeBad, fmt.Sprintf(format, a...)}
}

var (
	themeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	themeFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
)

// ownTheme reports whether name can be a theme of the owner's.
func ownTheme(name string) bool { return themeName.MatchString(name) && !contains(Themes, name) }

// ThemeFolder is nil when a theme may hold the folder name.
func ThemeFolder(name string) error {
	if _, ok := themeDirs[name]; !ok {
		return BadTheme("%s: a theme has layouts, components, styles and assets, and no folder in them", name)
	}
	return nil
}

// ThemePath is nil when a theme may hold a file at p, by its name alone.
func ThemePath(p string) error {
	dir, name := path.Split(p)
	if err := ThemeFolder(strings.TrimSuffix(dir, "/")); err != nil {
		return BadTheme("%s: a theme's files are in layouts, components, styles and assets, and in no folder of those", p)
	}
	types := themeDirs[strings.TrimSuffix(dir, "/")]
	switch {
	case !themeFile.MatchString(name):
		return BadTheme("%s: a name is letters, digits, dots, hyphens and underscores", p)
	case !contains(strings.Fields(types), strings.ToLower(path.Ext(name))):
		return BadTheme("%s: %s holds %s", p, strings.TrimSuffix(dir, "/"), strings.ReplaceAll(types, " ", ", "))
	case strings.HasPrefix(p, "layouts/") && !contains(themeLayouts, p):
		return BadTheme("%s: a layout is Article.astro, List.astro or Home.astro", p)
	}
	return nil
}

// checkTheme holds files, sorted by path, to what a theme may be, and answers
// its digest and size.
func checkTheme(files []ThemeFile) (sha string, size int64, err error) {
	h := sha256.New()
	layouts := 0
	for i, f := range files {
		if err := ThemePath(f.Path); err != nil {
			return "", 0, err
		}
		if i > 0 && files[i-1].Path >= f.Path {
			return "", 0, BadTheme("%s is there twice", f.Path)
		}
		if len(f.Data) > MaxThemeFile {
			return "", 0, BadTheme("%s is larger than %d bytes", f.Path, MaxThemeFile)
		}
		if size += int64(len(f.Data)); size > MaxThemeBytes {
			return "", 0, BadTheme("it holds more than %d bytes", MaxThemeBytes)
		}
		if strings.HasPrefix(f.Path, "layouts/") {
			layouts++
		}
		fmt.Fprintf(h, "%s\n%d\n", f.Path, len(f.Data))
		h.Write(f.Data)
	}
	switch {
	case len(files) > MaxThemeFiles:
		return "", 0, BadTheme("it holds more than %d files", MaxThemeFiles)
	case layouts == 0:
		return "", 0, BadTheme("it has no layout: layouts/Article.astro, layouts/List.astro or layouts/Home.astro")
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// SetThemeReader has site.theme.put read a theme's folder with read.
func (m *Module) SetThemeReader(read func(dir string) ([]ThemeFile, error)) { m.readTheme = read }

// ThemePut is site.theme.put's parameter: From is a folder of the host.
type ThemePut struct {
	Name string `json:"name"`
	From string `json:"from"`
}

// ThemeAsk names a theme.
type ThemeAsk struct {
	Name string `json:"name"`
}

func (m *Module) themePut(ctx context.Context, p ThemePut) (Theme, error) {
	if !ownTheme(p.Name) {
		return Theme{}, ErrThemeName
	}
	if m.readTheme == nil {
		return Theme{}, ErrNoThemes
	}
	files, err := m.readTheme(p.From)
	if err != nil {
		return Theme{}, err
	}
	slices.SortFunc(files, func(a, b ThemeFile) int { return strings.Compare(a.Path, b.Path) })
	sha, size, err := checkTheme(files)
	if err != nil {
		return Theme{}, err
	}
	// The sites that name it are owed a build by the same transaction: what
	// comes after only says that there is something to do.
	t, owed, err := m.store.PutTheme(ctx, Theme{Name: p.Name, Files: len(files), Bytes: size, SHA256: sha}, files)
	if err != nil {
		return Theme{}, err
	}
	if m.builds != nil {
		m.builds.Wake(owed)
	}
	return t, nil
}

func (m *Module) themeList(ctx context.Context, _ struct{}) ([]Theme, error) {
	return m.store.Themes(ctx)
}

func (m *Module) themeRemove(ctx context.Context, p ThemeAsk) (struct{}, error) {
	return struct{}{}, m.store.RemoveTheme(ctx, p.Name)
}
