package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// THE FILE BROWSER AND THE IMPORT. A stack's definition may be written anywhere
// on the host; an import copies it into the stacks' directory, root's alone, so
// what root runs is a copy no other user can change. The browser reads the
// host: a folder's entries, and a file's text for its preview.

const (
	maxEntries = 2000      // a folder's entries a listing answers
	maxPreview = 64 << 10  // the bytes a preview reads
	importDir  = ".import" // beside the definitions: an import is built here, then moved into place
)

// cleanAbs is p when it is an absolute, clean path.
func cleanAbs(p string) (string, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: %q is not an absolute, clean path", services.ErrBadPath, short(p))
	}
	return p, nil
}

func short(s string) string {
	if r := []rune(s); len(r) > 120 {
		return string(r[:120])
	}
	return s
}

// Browse lists a folder of the host: its entries, folders first. A link is
// listed as a link and never followed.
func (h *Host) Browse(_ context.Context, dir string) (services.Listing, error) {
	dir, err := cleanAbs(dir)
	if err != nil {
		return services.Listing{}, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return services.Listing{}, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	if !st.IsDir() {
		return services.Listing{}, fmt.Errorf("%w: %s is not a folder", services.ErrBadPath, short(dir))
	}
	f, err := os.Open(dir)
	if err != nil {
		return services.Listing{}, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	defer f.Close()
	names, err := f.Readdirnames(maxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return services.Listing{}, err
	}
	out := services.Listing{Path: dir, Stack: isStack(dir), Entries: []services.Entry{}}
	if len(names) > maxEntries {
		names, out.Truncated = names[:maxEntries], true
	}
	for _, n := range names {
		e := services.Entry{Name: n}
		st, err := os.Lstat(filepath.Join(dir, n))
		switch {
		case err != nil:
			e.Kind = "other"
		case st.Mode()&fs.ModeSymlink != 0:
			e.Kind = "link"
		case st.IsDir():
			e.Kind = "dir"
			e.Stack = isStack(filepath.Join(dir, n))
		case st.Mode().IsRegular():
			e.Kind, e.Size = "file", st.Size()
		default:
			e.Kind = "other"
		}
		out.Entries = append(out.Entries, e)
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if (a.Kind == "dir") != (b.Kind == "dir") {
			return a.Kind == "dir"
		}
		return a.Name < b.Name
	})
	return out, nil
}

// isStack reports whether dir holds a compose.yaml, a file and not a link.
func isStack(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, composeFile))
	return err == nil && st.Mode().IsRegular()
}

// Preview reads a file for the browser's preview: a regular file, not a link,
// inside a stack's folder (one of its parents holds a compose.yaml), text, and
// at most maxPreview bytes. The core masks what it holds before a client sees it.
func (h *Host) Preview(_ context.Context, file string) ([]byte, bool, error) {
	file, err := cleanAbs(file)
	if err != nil {
		return nil, false, err
	}
	st, err := os.Lstat(file)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	if !st.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%w: %s is not a file", services.ErrBadPath, short(file))
	}
	inside := false
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if isStack(dir) {
			inside = true
			break
		}
		if dir == "/" {
			break
		}
	}
	if !inside {
		return nil, false, services.ErrNotInStack
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxPreview+1))
	if err != nil {
		return nil, false, err
	}
	cut := len(b) > maxPreview
	if cut {
		b = b[:maxPreview]
	}
	if strings.ContainsRune(string(b), 0) || !utf8.Valid(b) {
		return nil, false, services.ErrNotText
	}
	return b, cut, nil
}

// ReadSource reads a source folder's compose.yaml and .env, as Stage reads a
// definition's: files, not links, and bounded.
func (h *Host) ReadSource(_ context.Context, from string) (compose, env []byte, err error) {
	from, err = cleanAbs(from)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	defer root.Close()
	read := func(file string) ([]byte, error) {
		st, err := root.Lstat(file)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("services: %s is not a file", file)
		}
		if st.Size() > maxText {
			return nil, services.ErrTooLarge
		}
		return root.ReadFile(file)
	}
	if compose, err = read(composeFile); errors.Is(err, os.ErrNotExist) {
		return nil, nil, services.ErrNoDefinition
	} else if err != nil {
		return nil, nil, err
	}
	if env, err = read(envFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	return compose, env, nil
}

// SourceManifest hashes a source folder's definition files (compose.yaml, .env
// and paths) as an import would copy them, and copies nothing.
func (h *Host) SourceManifest(_ context.Context, from string, paths []string) ([]services.Input, []string, []string, error) {
	from, err := cleanAbs(from)
	if err != nil {
		return nil, nil, nil, err
	}
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	defer root.Close()
	return walkDefinition(root, paths, func(string, fs.FileMode) error { return nil })
}

// walkDefinition visits compose.yaml, .env when there is one, and each file
// under paths, in root: each is hashed and given to visit with the mode it is
// kept with. A path the folder does not have is missing; one that is, or holds,
// a link is a link, and is not visited.
func walkDefinition(root *os.Root, paths []string, visit func(file string, mode fs.FileMode) error) (files []services.Input, missing, links []string, err error) {
	count, total := 0, int64(0)
	one := func(file string) error {
		st, err := root.Lstat(file)
		if err != nil {
			return err
		}
		if count++; count > maxFiles {
			return services.ErrTooLarge
		}
		if total += st.Size(); total > maxBytes {
			return services.ErrTooLarge
		}
		f, err := root.Open(file)
		if err != nil {
			return err
		}
		sum := sha256.New()
		n, err := io.Copy(sum, f)
		f.Close()
		if err != nil {
			return err
		}
		mode := keptMode(file, st.Mode())
		files = append(files, services.Input{Path: file, Mode: uint32(mode), Size: n, SHA256: hex.EncodeToString(sum.Sum(nil))})
		return visit(file, mode)
	}
	all := []string{composeFile}
	if _, err := root.Lstat(envFile); err == nil {
		all = append(all, envFile)
	}
	for _, p := range append(all, paths...) {
		link, absent, err := linked(root, p)
		switch {
		case err != nil:
			return nil, nil, nil, err
		case absent:
			missing = append(missing, p)
			continue
		case link:
			links = append(links, p)
			continue
		}
		st, err := root.Lstat(p)
		if err != nil {
			return nil, nil, nil, err
		}
		if st.Mode().IsRegular() {
			if err := one(p); err != nil {
				return nil, nil, nil, err
			}
			continue
		}
		err = fs.WalkDir(root.FS(), p, func(file string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir():
				return nil
			case !d.Type().IsRegular():
				links = append(links, file)
				return nil
			}
			return one(file)
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return files, missing, links, nil
}

// sourceRoot opens a folder of the host as a root no path can leave.
func sourceRoot(from string) (*os.Root, error) {
	from, err := cleanAbs(from)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", services.ErrBadPath, short(err.Error()))
	}
	return root, nil
}

// AN ADOPTION. A definition read from a folder is written into the stacks'
// directory in steps the core can stop in, so each leaves on disk what tells
// the next start how far it came:
//
//	<name>.adopt   the adoption's record, written before anything else and
//	               removed last
//	<name>.<time>  the new definition being built
//	<name>.old     the definition it replaces, moved aside; or
//	<name>.none    a mark that there was none
//
// all in importDir, beside the definitions. Settle goes forward from any of
// these states and Restore goes back, and either is safe to run again.
func (h *Host) begun(name string) string  { return filepath.Join(h.defs, importDir, name+".adopt") }
func (h *Host) kept(name string) string   { return filepath.Join(h.defs, importDir, name+".old") }
func (h *Host) unkept(name string) string { return filepath.Join(h.defs, importDir, name+".none") }

// Adopt writes name's staged copy into the stacks' directory as its
// definition: built beside it, then moved into place, so a definition is never
// seen half-written, and what a review read is what is written. Without
// replace, a definition of that name is refused. With it, the one it replaces
// is kept aside, for Settle to forget or Restore to put back.
//
// a is written down first, and stays until Settle or Restore: an adoption that
// stopped anywhere after is found by it. One that fails is left as it stopped,
// for Restore. While name has an adoption neither settled nor restored,
// another is refused: the core settles a stack's before it begins one.
func (h *Host) Adopt(_ context.Context, name string, replace bool, a services.Adoption) error {
	if !services.ValidName(name) {
		return services.ErrBadName
	}
	stage, err := os.OpenRoot(h.staging(name))
	if err != nil {
		return err
	}
	defer stage.Close()
	if open, err := h.unsettled(name); err != nil {
		return err
	} else if open {
		return fmt.Errorf("services: an import of %s is not settled yet", name)
	}
	final := filepath.Join(h.defs, name)
	_, missing := os.Lstat(final)
	if missing == nil && !replace {
		return services.ErrDuplicate
	}
	work := filepath.Join(h.defs, importDir)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	if err := h.record(name, a); err != nil {
		return err
	}
	if h.stopAt == "recorded" {
		return errStopped
	}
	build := filepath.Join(work, name+"."+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := h.build(stage, build); err != nil {
		return err
	}
	if h.stopAt == "built" {
		return errStopped
	}
	// Into place: the old definition aside, or the mark that there was none;
	// then the new one in.
	if err := h.aside(name, missing == nil); err != nil {
		return err
	}
	if h.stopAt == "aside" {
		return errStopped
	}
	return os.Rename(build, final)
}

// errStopped is Adopt's answer when a test stopped it (Host.stopAt).
var errStopped = errors.New("services: the adoption was stopped")

// record writes an adoption's record: whole, or not at all.
func (h *Host) record(name string, a services.Adoption) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	tmp := h.begun(name) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, h.begun(name))
}

// build copies a staged definition into a new folder, build.
func (h *Host) build(stage *os.Root, build string) error {
	if err := os.Mkdir(build, 0o700); err != nil {
		return err
	}
	dst, err := os.OpenRoot(build)
	if err != nil {
		return err
	}
	defer dst.Close()
	return fs.WalkDir(stage.FS(), ".", func(file string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if file == "." {
				return nil
			}
			return dst.MkdirAll(file, 0o755)
		case !d.Type().IsRegular():
			return fmt.Errorf("services: the staged copy holds %s, which is no file", file)
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(stage, dst, file, file, st.Mode().Perm())
	})
}

// aside moves name's definition out of the way of a new one, or marks that it
// had none.
func (h *Host) aside(name string, has bool) error {
	if has {
		return os.Rename(filepath.Join(h.defs, name), h.kept(name))
	}
	return os.Mkdir(h.unkept(name), 0o700)
}

// What importDir may hold for a stack, told apart by what follows its name. A
// stack's name has no dot, so what is before an entry's first dot is the name.
//
// An import of before adoptions had no record: it built the new definition as
// <name>.<time>, moved the old one aside as <name>.<time>.old, moved the new
// one in and removed the old. A core stopped in that, and upgraded since, left
// files of that shape. What it was building is as an adoption's own: a copy
// that was never a definition. What it moved aside is not: it may be the only
// copy of a stack's definition, and nothing here removes it.
const (
	notOurs  = iota // not a stack's entry at all, or of a shape nothing here made
	ownEntry        // an adoption's record, what it kept, its mark, or a definition being built
	oldAside        // <name>.<time>.old: a definition an older import moved aside
)

func entryOf(entry string) (name string, kind int) {
	name, rest, ok := strings.Cut(entry, ".")
	switch {
	case !ok || !services.ValidName(name) || rest == "":
		return "", notOurs
	case !strings.Contains(rest, "."), rest == "adopt.tmp":
		return name, ownEntry
	case strings.HasSuffix(rest, ".old") && !strings.Contains(strings.TrimSuffix(rest, ".old"), "."):
		return name, oldAside
	}
	return "", notOurs
}

// asideOf are the definitions an older import moved aside for name, by path.
func (h *Host) asideOf(name string) ([]string, error) {
	work := filepath.Join(h.defs, importDir)
	entries, err := os.ReadDir(work)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if owner, kind := entryOf(e.Name()); kind == oldAside && owner == name {
			out = append(out, filepath.Join(work, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

// unsettled reports whether name has something to end: an adoption's record,
// what it kept aside or what it was building; or a definition an older import
// moved aside while the stack has none in place, which is then the stack's
// only one. One moved aside beside a definition in place is nothing to end,
// and is in nobody's way.
func (h *Host) unsettled(name string) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(h.defs, importDir))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	aside := false
	for _, e := range entries {
		switch owner, kind := entryOf(e.Name()); {
		case owner != name:
		case kind == ownEntry:
			return true, nil
		case kind == oldAside:
			aside = true
		}
	}
	if !aside {
		return false, nil
	}
	in, err := there(filepath.Join(h.defs, name))
	return !in, err
}

// putBack gives name the definition an older import moved aside, when name
// has none in place and there is exactly one. With several there is nothing
// to say which is the stack's: none is touched, and the answer names them.
func (h *Host) putBack(name string) error {
	final := filepath.Join(h.defs, name)
	if in, err := there(final); err != nil || in {
		return err
	}
	aside, err := h.asideOf(name)
	switch {
	case err != nil:
		return err
	case len(aside) == 0:
		return nil
	case len(aside) > 1:
		return fmt.Errorf("services: %s has no definition, and an older import moved more than one aside: %s. Put the right one back as %s by hand", name, strings.Join(aside, ", "), final)
	}
	return os.Rename(aside[0], final)
}

// LeftAside are the definitions an older import moved aside that are still
// beside the definitions, by path: each beside a stack that has its
// definition in place, or one of several where none could be chosen. They
// are left as they are, for a person to look at.
func (h *Host) LeftAside(context.Context) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(h.defs, importDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if _, kind := entryOf(e.Name()); kind == oldAside {
			out = append(out, filepath.Join(h.defs, importDir, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Adopting is the adoption of name that was begun and is neither settled nor
// restored. One whose record cannot be read is answered with an empty record:
// it is still an adoption to settle.
func (h *Host) Adopting(_ context.Context, name string) (services.Adoption, bool, error) {
	if !services.ValidName(name) {
		return services.Adoption{}, false, services.ErrBadName
	}
	open, err := h.unsettled(name)
	if err != nil || !open {
		return services.Adoption{}, false, err
	}
	var a services.Adoption
	if b, err := os.ReadFile(h.begun(name)); err == nil {
		if json.Unmarshal(b, &a) != nil {
			a = services.Adoption{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return services.Adoption{}, false, err
	}
	return a, true, nil
}

// Unsettled are the names that have such an adoption.
func (h *Host) Unsettled(context.Context) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(h.defs, importDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name, kind := entryOf(e.Name())
		if kind == notOurs || slices.Contains(out, name) {
			continue
		}
		if open, err := h.unsettled(name); err != nil {
			return nil, err
		} else if open {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// leftovers removes what an adoption of name was building, and the record
// half-written: every entry of importDir that is an adoption's of name and not
// one of others. A definition an older import moved aside is never among them.
func (h *Host) leftovers(name string, others ...string) error {
	work := filepath.Join(h.defs, importDir)
	entries, err := os.ReadDir(work)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(work, e.Name())
		if owner, kind := entryOf(e.Name()); kind != ownEntry || owner != name || slices.Contains(others, p) {
			continue
		}
		errs = append(errs, os.RemoveAll(p))
	}
	return errors.Join(errs...)
}

// Settle goes forward from an adoption of name: what it replaced is
// forgotten, and the definition it wrote stays. The record goes last, so a
// Settle that stopped is finished by another. With no adoption it does
// nothing.
//
// Forward is asked only of an adoption whose plan was written, and that one's
// definition is in place. Should it not be, the one kept aside is the stack's
// definition still, and goes back: going forward never leaves a stack that
// had a definition without one.
func (h *Host) Settle(_ context.Context, name string) error {
	if !services.ValidName(name) {
		return services.ErrBadName
	}
	final := filepath.Join(h.defs, name)
	if in, err := there(final); err != nil {
		return err
	} else if !in {
		if kept, err := there(h.kept(name)); err != nil {
			return err
		} else if kept {
			if err := os.Rename(h.kept(name), final); err != nil {
				return err
			}
		} else if err := h.putBack(name); err != nil {
			return err
		}
	}
	if err := h.leftovers(name, h.begun(name)); err != nil {
		return err
	}
	return removeIfThere(h.begun(name))
}

// Restore goes back from an adoption of name, wherever it stopped: the
// definition it replaced is put back, or the one it wrote is removed when it
// replaced none. The record goes last, so a Restore that stopped is finished
// by another. With no adoption it does nothing: a definition is never removed
// on its word alone. What it cannot look at it does not take for absent:
// nothing is removed then.
func (h *Host) Restore(_ context.Context, name string) error {
	if !services.ValidName(name) {
		return services.ErrBadName
	}
	final := filepath.Join(h.defs, name)
	kept, err := there(h.kept(name))
	if err != nil {
		return err
	}
	none, err := there(h.unkept(name))
	if err != nil {
		return err
	}
	switch {
	case kept:
		if err := os.RemoveAll(final); err != nil {
			return err
		}
		if err := os.Rename(h.kept(name), final); err != nil {
			return err
		}
	case none:
		if err := os.RemoveAll(final); err != nil {
			return err
		}
	default:
		// No adoption of this code kept anything: what an older import moved
		// aside, if the stack has no definition, goes back before anything of
		// the stack's is removed.
		if err := h.putBack(name); err != nil {
			return err
		}
	}
	if err := h.leftovers(name, h.begun(name)); err != nil {
		return err
	}
	return removeIfThere(h.begun(name))
}

// there reports whether p exists. An error that is not its absence is
// answered, and never read as absence.
func there(p string) (bool, error) {
	if _, err := os.Lstat(p); err == nil {
		return true, nil
	} else if errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else {
		return false, err
	}
}

func removeIfThere(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
