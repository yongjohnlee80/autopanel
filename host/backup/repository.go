package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
)

// How long a command may take. A stopped stack's copy has its caller's limit.
const (
	quick = 15 * time.Minute // it reads the repository's lists
	long  = 12 * time.Hour   // it sends a stack for the first time
)

// A copy's marks. A live one is never put back.
const (
	live = "live"
	kept = "kept"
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
}

// Repository is core/backup's, by restic.
type Repository struct {
	*Restic
	// Stack tells what of a stack is copied, now.
	Stack func(ctx context.Context, name string) (Stack, error)
	Now   func() time.Time
}

// Make makes the repository. One that is there is no failure: answered is
// whether it was made.
func (r *Restic) Make(ctx context.Context) (made bool, err error) {
	_, err = r.do(ctx, job{args: []string{"cat", "config"}, most: quick})
	if !errors.Is(err, ErrNoRepository) {
		return false, err
	}
	_, err = r.do(ctx, job{args: []string{"init"}, most: quick})
	return err == nil, err
}

// Ready ends a unit that is left, clears the lock of a restic of this host that
// is gone, and removes the live copies.
func (r *Repository) Ready(ctx context.Context) error {
	if err := r.stop(ctx); err != nil {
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

// forget removes the copies that which selects. What they alone held is
// reclaimed by the week's prune.
func (r *Restic) forget(ctx context.Context, which ...string) error {
	out, err := r.do(ctx, job{args: append([]string{"snapshots"}, which...), most: quick})
	if err != nil {
		return err
	}
	var copies []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &copies); err != nil {
		return fmt.Errorf("backup: the repository's list: %w", err)
	}
	if len(copies) == 0 {
		return nil
	}
	args := []string{"forget", "--"}
	for _, c := range copies {
		args = append(args, c.ID)
	}
	_, err = r.do(ctx, job{args: args, most: quick})
	return err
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
func (r *Repository) Keep(ctx context.Context, name, run string) (backup.Copy, error) {
	return r.stack(ctx, name, run, kept, long)
}

func (r *Repository) stack(ctx context.Context, name, run, mark string, most time.Duration) (backup.Copy, error) {
	s, err := r.Stack(ctx, name)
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
	return r.copy(ctx, name, run, mark, see, paths, most)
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
	case errors.Is(err, errUnread) && mark == kept && serr == nil:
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
