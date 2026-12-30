package services

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IMPORTING A STACK. The file browser reads the host; choosing a folder that
// holds a compose.yaml imports it: its definition is copied into the stacks'
// directory, root's alone, and where it came from is recorded. What root runs
// is then a copy no other user can change, and the stack runs on if its source
// is moved or deleted. Data folders are not copied.
//
// Decision: docs/decisions/services.md#a-stack-is-imported-from-anywhere

var (
	ErrBadPath    = errors.New("services: not a path the browser can read")
	ErrNotInStack = errors.New("services: the file is in no stack's folder")
	ErrNotText    = errors.New("services: the file is not text")
	ErrNoSource   = errors.New("services: the stack was not imported")
	ErrNoOrigin   = errors.New("services: say where the definition is read from: from, or source")
)

// Listing is a folder of the host, as the browser shows it.
type Listing struct {
	Path      string  `json:"path"`
	Stack     bool    `json:"stack"` // it holds a compose.yaml: it can be imported
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated"` // the folder has more entries than a listing answers
}

// Entry is one entry of a folder.
type Entry struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`  // "dir", "file", "link" or "other"
	Size  int64  `json:"size"`  // for a file
	Stack bool   `json:"stack"` // for a folder: it holds a compose.yaml
}

// PreviewText is a file's text for the browser's preview, its secrets masked.
type PreviewText struct {
	Path   string `json:"path"`
	Text   string `json:"text"`
	Masked int    `json:"masked"` // the values hidden
	Cut    bool   `json:"cut"`    // the file is longer than the preview
}

// Source is where a stack's definition was imported from.
type Source struct {
	Path       string    `json:"path"`
	ImportedAt time.Time `json:"imported_at"`
	SHA256     string    `json:"sha256"` // the manifest as it was imported
}

// Adoption is an adoption begun, as the host writes it down beside the
// definitions before it changes one: what the source's record will say once
// the plan the definition was accepted with is written. The two are written
// in one transaction, so that record tells an adoption whose plan was written
// from one the core stopped in before.
//
// At names the attempt, and no other: it is never the time the store records
// for the stack when the adoption begins (attempt). So a record that says
// what an adoption says was written by that adoption's plan, and not by an
// import before it of the same files.
type Adoption struct {
	SHA256 string `json:"sha256"` // the manifest that was accepted
	At     int64  `json:"at"`     // this attempt's time, Unix seconds
}

// of reports whether src is the record this adoption's plan was written with.
func (a Adoption) of(src Source) bool {
	return a.SHA256 != "" && a.SHA256 == src.SHA256 && a.At == src.ImportedAt.Unix()
}

// attempt is the time an adoption of name is written down with, and its
// plan's source recorded with: now, or one second after the time the store
// records for the stack's source, whichever is later. A stack's recorded time
// so only goes up, by one attempt's plan at a time, whatever the clock does
// and however fast one import follows another. The caller holds name's lock,
// under which alone that record is written.
func (m *Module) attempt(ctx context.Context, name string) (int64, error) {
	at := m.now().Unix()
	last, has, err := m.store.Source(ctx, name)
	if err != nil {
		return 0, err
	}
	if has && last.ImportedAt.Unix() >= at {
		at = last.ImportedAt.Unix() + 1
	}
	return at, nil
}

// settle ends the adoption of name that is begun, if there is one: forward
// when the plan it was accepted with is written, back when it is not. The
// caller holds name's lock.
func (m *Module) settle(ctx context.Context, name string) error {
	a, ok, err := m.host.Adopting(ctx, name)
	if err != nil || !ok {
		return err
	}
	src, has, err := m.store.Source(ctx, name)
	if err != nil {
		return err
	}
	if has && a.of(src) {
		return m.host.Settle(ctx, name)
	}
	return m.host.Restore(ctx, name)
}

// Settle ends the adoptions the core stopped in. It runs at the core's start;
// each add, prepare and apply settles its own stack's first, under its lock.
// A read never does.
//
// Decision: docs/decisions/services.md#a-stack-is-imported-from-anywhere
func (m *Module) Settle(ctx context.Context) error {
	names, err := m.host.Unsettled(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		unlock := m.lock(name)
		if err := m.settle(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		unlock()
	}
	// What an import of an older AutoPanel moved aside and never removed is
	// not touched: it may be a definition someone still wants. It is said at
	// every start until it is gone.
	aside, err := m.host.LeftAside(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, p := range aside {
		errs = append(errs, fmt.Errorf("%s is a stack's definition that an older import moved aside: it is left as it is, and is yours to put back or remove", p))
	}
	return errors.Join(errs...)
}

// SourceView is a stack's source as a client sees it.
type SourceView struct {
	Path       string `json:"path"`
	ImportedAt int64  `json:"imported_at"` // Unix seconds
	State      string `json:"state"`       // "same", "changed" or "missing"
}

// Browse is services.browse's param.
type Browse struct {
	Path string `json:"path"`
}

// Import is services.import's param.
type Import struct {
	From string `json:"from"`           // the source folder, absolute
	Name string `json:"name,omitempty"` // the stack's name; the folder's own when empty
}

// Imported is services.import's and services.reimport's answer.
type Imported struct {
	Name   string  `json:"name"`
	From   string  `json:"from"`
	SHA256 string  `json:"sha256"` // the manifest of what was copied: a review answers the same while nothing changes
	Files  []Input `json:"files"`
}

func (m *Module) browse(ctx context.Context, b Browse) (Listing, error) {
	return m.host.Browse(ctx, b.Path)
}

func (m *Module) preview(ctx context.Context, b Browse) (PreviewText, error) {
	text, cut, err := m.host.Preview(ctx, b.Path)
	if err != nil {
		return PreviewText{}, err
	}
	masked, n := Mask(path.Base(b.Path), string(text))
	return PreviewText{Path: b.Path, Text: masked, Masked: n, Cut: cut}, nil
}

var (
	// envLine is "KEY=value", with an optional "export ".
	envLine = regexp.MustCompile(`^(\s*(?:export\s+)?[A-Za-z_][A-Za-z0-9_.-]*\s*=\s*)(.*)$`)
	// secretLine is a key that names a secret, then = or :, then its value.
	secretLine = regexp.MustCompile(`(?i)^(\s*-?\s*"?[A-Za-z0-9_.-]*(?:secret|passw|token|private|credential|api[_-]?key|auth)[A-Za-z0-9_.-]*"?\s*[:=]\s*)(\S.*)$`)
)

// Mask hides what a preview must not show: every value of a .env file (or of
// any file named "*.env"), and in every other file the value of each line whose
// key names a secret. It answers the text and the number of values hidden.
func Mask(name, text string) (string, int) {
	env := name == ".env" || strings.HasSuffix(name, ".env")
	n := 0
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "#") && !env {
			// A comment can still hold a secret someone commented out.
			if m := secretLine.FindStringSubmatch(strings.TrimLeft(strings.TrimSpace(l), "# ")); m != nil {
				lines[i] = l[:strings.Index(l, "#")+1] + " " + m[1] + "••••••"
				n++
			}
			continue
		}
		var m []string
		if env {
			m = envLine.FindStringSubmatch(l)
		} else {
			m = secretLine.FindStringSubmatch(l)
		}
		if m != nil && strings.TrimSpace(m[2]) != "" {
			lines[i] = m[1] + "••••••"
			n++
		}
	}
	return strings.Join(lines, "\n"), n
}

// sourceFiles reads a source folder's compose file and answers the managed
// paths an import copies beside compose.yaml and .env.
func (m *Module) sourceFiles(ctx context.Context, from string) ([]string, error) {
	compose, envText, err := m.host.ReadSource(ctx, from)
	if err != nil {
		return nil, err
	}
	env, bad := ParseEnv(envText)
	if len(bad) > 0 {
		return nil, with(ErrRefused, "bad-env-line: .env line "+strconv.Itoa(bad[0]))
	}
	st, findings := Parse(compose, env)
	for _, f := range findings {
		if f.Severity == Refused {
			return nil, with(ErrRefused, strings.TrimSpace(f.ID+" "+f.Service+" "+f.Detail))
		}
	}
	return managedPaths(st), nil
}

// origin is the folder a definition is read from when a call says so, or ""
// for the one in the stacks' directory. A folder is taken for a stack that is
// not registered and has no definition of its name there: importing never
// writes over a definition, or under a name that is AutoPanel's own. A
// registered stack's own source is the one recorded when it was imported:
// the caller says only that it means it, never where it is.
func (m *Module) origin(ctx context.Context, name string, registered bool, o Origin) (string, error) {
	switch {
	case o.From == "" && !o.Source:
		return "", nil
	case o.From != "" && o.Source:
		return "", ErrBadPath
	case o.Source:
		if !registered {
			return "", ErrNotFound
		}
		src, ok, err := m.store.Source(ctx, name)
		switch {
		case err != nil:
			return "", err
		case !ok:
			return "", ErrNoSource
		}
		return src.Path, nil
	case m.owned(name):
		return "", ErrReserved
	case registered:
		return "", ErrDuplicate
	}
	have, err := m.host.Available(ctx)
	if err != nil {
		return "", err
	}
	if slices.Contains(have, name) {
		return "", ErrDuplicate
	}
	return o.From, nil
}

// manifestOf reads the folder from as name's definition and answers what an
// import of it would copy. It refuses what an import refuses, and writes
// nothing.
func (m *Module) manifestOf(ctx context.Context, from, name string) (Imported, error) {
	paths, err := m.sourceFiles(ctx, from)
	if err != nil {
		return Imported{}, err
	}
	files, missing, links, err := m.host.SourceManifest(ctx, from, paths)
	switch {
	case err != nil:
		return Imported{}, err
	case len(missing) > 0:
		return Imported{}, with(ErrRefused, "missing-file "+missing[0])
	case len(links) > 0:
		return Imported{}, with(ErrRefused, "symlink "+links[0])
	}
	man := NewManifest(files)
	return Imported{Name: name, From: from, SHA256: man.SHA256, Files: man.Files}, nil
}

// importVerb reads a folder as a stack to import, and answers what it holds.
// It writes nothing and keeps nothing: the review that follows reads the
// folder where it is (services.check with from), and the definition is copied
// into the stacks' directory when that review is accepted (services.add with
// from). A review that is left leaves no trace.
func (m *Module) importVerb(ctx context.Context, p Import) (Imported, error) {
	name := p.Name
	if name == "" {
		name = path.Base(p.From)
	}
	if !ValidName(name) {
		return Imported{}, ErrBadName
	}
	defer m.lock(name)()
	_, err := m.store.Get(ctx, name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Imported{}, err
	}
	from, err := m.origin(ctx, name, err == nil, Origin{From: p.From})
	if err != nil {
		return Imported{}, err
	}
	return m.manifestOf(ctx, from, name)
}

// reimport reads a stack's source again and answers what it holds now. It
// writes nothing: the definition in the stacks' directory is the one that
// runs until a review of the source is accepted (services.check and
// services.apply with source).
func (m *Module) reimport(ctx context.Context, r Ref) (Imported, error) {
	if !ValidName(r.Name) {
		return Imported{}, ErrBadName
	}
	defer m.lock(r.Name)()
	_, err := m.store.Get(ctx, r.Name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Imported{}, err
	}
	from, err := m.origin(ctx, r.Name, err == nil, Origin{Source: true})
	if errors.Is(err, ErrNotFound) {
		err = ErrNoSource // a stack that is not registered was not imported either
	}
	if err != nil {
		return Imported{}, err
	}
	return m.manifestOf(ctx, from, r.Name)
}

// sourceView says whether a stack's source still matches what was imported.
func (m *Module) sourceView(ctx context.Context, src Source) *SourceView {
	v := &SourceView{Path: src.Path, ImportedAt: src.ImportedAt.Unix(), State: "missing"}
	paths, err := m.sourceFiles(ctx, src.Path)
	if err != nil {
		if errors.Is(err, ErrRefused) {
			v.State = "changed" // it changed into something the policy refuses
		}
		return v
	}
	files, missing, links, err := m.host.SourceManifest(ctx, src.Path, paths)
	switch {
	case err != nil:
	case len(missing) > 0 || len(links) > 0 || NewManifest(files).SHA256 != src.SHA256:
		v.State = "changed"
	default:
		v.State = "same"
	}
	return v
}
