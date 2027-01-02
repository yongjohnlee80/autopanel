package backup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

// How long a command may take. A stopped stack's copy has its caller's limit.
const (
	quick = 15 * time.Minute // it reads the repository's lists
	// setting is for somebody who waits at a terminal.
	setting = 2 * time.Minute
	long    = 12 * time.Hour // it sends a stack for the first time
)

// A copy's marks. A live one is never put back.
const (
	live = "live"
	kept = "kept"
	// night is a kept copy of a run of everything, which its sheet names, and
	// alone one of a run of one stack. They are let go by themselves: a copy
	// made by day does not take the place of one that a generation needs.
	night = "night"
	alone = "alone"
)

// Stack is what of a stack is copied.
type Stack struct {
	// Home is the stack user's home, whose parent is root's: the unit is given
	// it whole, for its user can put a link in the place of anything in it.
	Home string
	// Folders are the ones in it that are copied, by their paths from Home.
	Folders []string
	// Sheet is a folder of root's with what a restore needs to know, "" for none.
	Sheet string
	// Without are the named volumes that are not there, with a space between.
	Without string
}

// Repository is core/backup's, by restic.
type Repository struct {
	*Restic
	// Stack tells what of a stack is copied, now, for that run.
	Stack func(ctx context.Context, name, run string) (Stack, error)
	// Self is AutoPanel's own state.
	Self Self
	Now  func() time.Time
}

// Self is what is copied of AutoPanel itself.
type Self struct {
	// Dir is a folder of AutoPanel's state, where the store's copy and the sheet
	// lie until they are in the repository.
	Dir string
	// Store writes the store's copy into a folder.
	Store func(ctx context.Context, dir string) error
	// Look opens a copy that Store wrote, in a folder, and is nil when it is one.
	Look func(ctx context.Context, dir string) error
	// Paths are the settings' file and the stacks' definitions. They are named
	// one by one: the folder they are in has the keyfile, which is in no copy.
	Paths []string
	// Sheet begins the sheet: AutoPanel's version, and its store's.
	Sheet func(ctx context.Context) (backup.HostSheet, error)
}

// Make makes the repository, and the bucket when there is none of that name.
// One that is there, and that this host's key opens, is no failure: made says
// whether it is new.
//
// It is made first and looked at second: a look at a bucket that is not there is
// tried again for a quarter of an hour.
func (r *Restic) Make(ctx context.Context) (made bool, err error) {
	_, err = r.do(ctx, job{args: []string{"init"}, most: setting})
	if err == nil {
		return true, nil
	}
	if _, look := r.do(ctx, job{args: []string{"cat", "config"}, most: setting}); look == nil || errors.Is(look, ErrKey) {
		return false, look
	}
	return false, err
}

// End ends a unit that is left, and removes the secrets that a core which was
// killed left for it.
func (r *Repository) End(ctx context.Context) error {
	return errors.Join(r.stop(ctx), os.RemoveAll(filepath.Join(r.Runtime, "secrets")))
}

// Answers looks at the repository, for no longer than a person would wait.
func (r *Repository) Answers(ctx context.Context) error {
	_, err := r.do(ctx, job{args: []string{"cat", "config"}, most: setting})
	return err
}

// Ready ends a unit that is left, clears the lock of a restic of this host that
// is gone, and removes the live copies.
func (r *Repository) Ready(ctx context.Context) error {
	if err := r.End(ctx); err != nil {
		return err
	}
	if _, err := r.do(ctx, job{args: []string{"unlock"}, most: quick}); err != nil {
		return err
	}
	return r.forget(ctx, "--tag", live)
}

// DropLive removes the stack's live copies.
func (r *Repository) DropLive(ctx context.Context, name string) error {
	return r.forget(ctx, "--tag", live, "--host", name)
}

// found is a copy in the repository's list.
type found struct {
	ID      string    `json:"id"`
	Stack   string    `json:"hostname"`
	At      time.Time `json:"time"`
	Tags    []string  `json:"tags"`
	Summary struct {
		Files int64 `json:"total_files_processed"`
		Bytes int64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func (r *Restic) list(ctx context.Context, which ...string) (out []found, err error) {
	b, err := r.do(ctx, job{args: append([]string{"snapshots"}, which...), most: quick})
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("backup: the repository's list: %w", err)
	}
	return out, nil
}

// forget removes the copies that which selects. What they alone held is
// reclaimed by the week's prune.
func (r *Restic) forget(ctx context.Context, which ...string) error {
	copies, err := r.list(ctx, which...)
	if err != nil || len(copies) == 0 {
		return err
	}
	args := []string{"forget", "--"}
	for _, c := range copies {
		args = append(args, c.ID)
	}
	_, err = r.do(ctx, job{args: args, most: quick})
	return err
}

// Snapshot writes the copy of AutoPanel's store, for KeepHost.
func (r *Repository) Snapshot(ctx context.Context) error {
	if err := errors.Join(os.RemoveAll(r.Self.Dir), os.Mkdir(r.Self.Dir, 0o700)); err != nil {
		return err
	}
	return r.Self.Store(ctx, r.Self.Dir)
}

// KeepHost copies AutoPanel itself: the store's copy, the settings, the stacks'
// definitions, and the sheet that makes a generation of this run.
func (r *Repository) KeepHost(ctx context.Context, run string, parts []backup.Part) (backup.Copy, error) {
	defer os.RemoveAll(r.Self.Dir)
	sheet, err := r.Self.Sheet(ctx)
	if err != nil {
		return backup.Copy{}, err
	}
	before := map[string]backup.Copy{}
	if slices.ContainsFunc(parts, func(p backup.Part) bool { return p.Outcome != backup.Whole && p.Outcome != backup.Gone }) {
		all, err := r.list(ctx, "--tag", kept+","+night) // one made by hand is let go by another count
		if err != nil {
			return backup.Copy{}, err
		}
		for _, c := range all {
			if at := c.At.Unix(); at > before[c.Stack].At {
				before[c.Stack] = backup.Copy{Snapshot: c.ID, At: at}
			}
		}
	}
	sheet.Version, sheet.Run, sheet.At, sheet.Stacks = backup.SheetVersion, run, r.Now().Unix(), backup.Generation(parts, before)
	b, err := json.MarshalIndent(sheet, "", "  ")
	if err != nil {
		return backup.Copy{}, err
	}
	if err := os.WriteFile(filepath.Join(r.Self.Dir, backup.HostSheetFile), b, 0o600); err != nil {
		return backup.Copy{}, err
	}
	paths := append([]string{r.Self.Dir}, r.Self.Paths...)
	return r.copy(ctx, backup.Host, run, kept+","+night, paths, paths, long)
}

// Live copies a stack while it runs. A file that goes meanwhile is no failure.
func (r *Repository) Live(ctx context.Context, name, run string) error {
	_, err := r.stack(ctx, name, run, live, long)
	if errors.Is(err, errUnread) {
		return nil
	}
	return err
}

// Keep copies a stopped stack. Nothing may write there: a file that cannot be
// read fails it, and the copy that lacks it goes.
func (r *Repository) Keep(ctx context.Context, name string, run backup.Run) (backup.Copy, error) {
	by := night
	if run.Stack != "" {
		by = alone
	}
	return r.stack(ctx, name, run.ID, kept+","+by, long)
}

func (r *Repository) stack(ctx context.Context, name, run, mark string, most time.Duration) (backup.Copy, error) {
	s, err := r.Stack(ctx, name, run)
	if err != nil {
		return backup.Copy{}, err
	}
	if err := plain(s.Home, s.Folders); err != nil {
		return backup.Copy{}, err
	}
	see, paths := []string{s.Home}, []string{}
	for _, f := range s.Folders {
		paths = append(paths, filepath.Join(s.Home, f))
	}
	if s.Sheet != "" {
		see, paths = append(see, s.Sheet), append(paths, s.Sheet)
	}
	c, err := r.copy(ctx, name, run, mark, see, paths, most)
	c.Without = s.Without
	return c, err
}

// copy makes one copy. Its host is the stack's name: by it restic finds the one
// before, whose unchanged files it does not read again, and by it the rule for
// old copies goes.
func (r *Repository) copy(ctx context.Context, name, run, mark string, see, paths []string, most time.Duration) (backup.Copy, error) {
	if len(paths) == 0 {
		return backup.Copy{}, errors.New("backup: there is nothing to copy")
	}
	out, err := r.do(ctx, job{see: see, most: most, args: append([]string{"backup", "--host", name, "--group-by", "host",
		"--tag", mark + ",run=" + run, "--"}, paths...)})
	c, serr := summary(out, r.Now())
	switch {
	case errors.Is(err, errUnread) && mark != live && serr == nil:
		if _, ferr := r.do(ctx, job{args: []string{"forget", "--", c.Snapshot}, most: quick}); ferr != nil {
			err = errors.Join(err, fmt.Errorf("and the copy without them is still there: %w", ferr))
		}
		return backup.Copy{}, err
	case err != nil:
		return backup.Copy{}, err
	}
	return c, serr
}

// summary reads what restic says at the end of a copy.
func summary(out []byte, now time.Time) (backup.Copy, error) {
	for l := range bytes.Lines(out) {
		var s struct {
			Type     string `json:"message_type"`
			Snapshot string `json:"snapshot_id"`
			Files    int64  `json:"total_files_processed"`
			Bytes    int64  `json:"total_bytes_processed"`
		}
		if json.Unmarshal(l, &s) == nil && s.Type == "summary" && s.Snapshot != "" {
			return backup.Copy{Snapshot: s.Snapshot, At: now.Unix(), Bytes: s.Bytes, Files: s.Files}, nil
		}
	}
	return backup.Copy{}, errors.New("backup: restic did not say which copy it made")
}

// LetGo removes the kept copies that rule does not keep. AutoPanel's own are
// counted first, for the sheets that stay name copies of the stacks: none that
// one of them names goes, whatever the rule says of its day.
func (r *Repository) LetGo(ctx context.Context, rule backup.Rule) error {
	if rule.Daily < 1 {
		return errors.New("backup: a rule that may keep no copy")
	}
	count := func(more ...string) job {
		return job{most: quick, args: append([]string{"forget", "--group-by", "host",
			"--keep-daily", strconv.Itoa(rule.Daily), "--keep-weekly", strconv.Itoa(rule.Weekly), "--keep-monthly", strconv.Itoa(rule.Monthly)}, more...)}
	}
	for _, which := range [][]string{{"--tag", kept + "," + alone}, {"--tag", kept + "," + night, "--host", backup.Host}} {
		if _, err := r.do(ctx, count(which...)); err != nil {
			return err
		}
	}
	out, err := r.do(ctx, count("--tag", kept+","+night, "--dry-run"))
	if err != nil {
		return err
	}
	var groups []struct {
		Remove []found `json:"remove"`
	}
	if err := json.Unmarshal(out, &groups); err != nil {
		return fmt.Errorf("backup: which copies the rule lets go: %w", err)
	}
	var goes []string
	for _, g := range groups {
		for _, c := range g.Remove {
			if c.Stack != backup.Host {
				goes = append(goes, c.ID)
			}
		}
	}
	if len(goes) == 0 {
		return nil
	}
	named, err := r.named(ctx)
	if err != nil {
		return err
	}
	if goes = slices.DeleteFunc(goes, func(id string) bool { return named[id] }); len(goes) == 0 {
		return nil
	}
	_, err = r.do(ctx, job{args: append([]string{"forget", "--"}, goes...), most: quick})
	return err
}

// named are the stacks' copies that a sheet names which is still there.
func (r *Repository) named(ctx context.Context) (map[string]bool, error) {
	all, err := r.list(ctx, "--tag", kept+","+night, "--host", backup.Host)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, c := range all {
		b, err := r.do(ctx, job{args: []string{"dump", "--", c.ID, filepath.Join(r.Self.Dir, backup.HostSheetFile)}, most: quick})
		if err != nil {
			return nil, err
		}
		var sheet backup.HostSheet
		if err := json.Unmarshal(b, &sheet); err != nil {
			return nil, fmt.Errorf("backup: the sheet of %s: %w", c.ID, err)
		}
		for _, s := range sheet.Stacks {
			out[s.Snapshot] = true
		}
	}
	return out, nil
}

// Prune gives back the room of what was let go.
func (r *Repository) Prune(ctx context.Context) error {
	_, err := r.do(ctx, job{args: []string{"prune"}, most: long})
	return err
}

// Check reads the repository's lists and one of parts of its data, and brings
// the newest copy of AutoPanel's store back to see that it is one.
func (r *Repository) Check(ctx context.Context, part, parts int) error {
	if _, err := r.do(ctx, job{args: []string{"check", "--read-data-subset", strconv.Itoa(part) + "/" + strconv.Itoa(parts)}, most: long}); err != nil {
		return err
	}
	copies, err := r.list(ctx, "--tag", kept+","+night, "--host", backup.Host)
	if err != nil {
		return err
	}
	if len(copies) == 0 {
		return errors.New("backup: there is no copy of AutoPanel itself")
	}
	last := slices.MaxFunc(copies, func(a, b found) int { return a.At.Compare(b.At) })
	to := filepath.Join(r.Self.Dir, "look")
	if err := errors.Join(os.RemoveAll(r.Self.Dir), os.MkdirAll(to, 0o700)); err != nil {
		return err
	}
	defer os.RemoveAll(r.Self.Dir)
	if _, err := r.do(ctx, job{args: []string{"restore", last.ID, "--target", to, "--include", r.Self.Dir}, write: []string{to}, most: quick}); err != nil {
		return err
	}
	if err := r.Self.Look(ctx, filepath.Join(to, r.Self.Dir)); err != nil {
		return fmt.Errorf("the copy of AutoPanel's store does not open: %w", err)
	}
	return nil
}

// Copies are the kept copies, of one stack or ("") of all, the newest first.
func (r *Restic) Copies(ctx context.Context, stack string) ([]backup.Kept, error) {
	which := []string{"--tag", kept}
	if stack != "" {
		which = append(which, "--host", stack)
	}
	all, err := r.list(ctx, which...)
	if err != nil {
		return nil, err
	}
	out := make([]backup.Kept, 0, len(all))
	for _, c := range all {
		out = append(out, backup.Kept{Stack: c.Stack, Night: slices.Contains(c.Tags, night),
			Copy: backup.Copy{Snapshot: c.ID, At: c.At.Unix(), Files: c.Summary.Files, Bytes: c.Summary.Bytes}})
	}
	slices.SortFunc(out, func(a, b backup.Kept) int { return cmp.Compare(b.At, a.At) })
	return out, nil
}
