package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
)

var (
	// ErrNoCopy is a copy that is not there, or not that stack's.
	ErrNoCopy = errors.New("backup: there is no such copy of this stack")
	// ErrChanged is a restore accepted by another review than it has now.
	ErrChanged = errors.New("backup: this is not what was reviewed")
	// ErrRefused is a restore that its review refuses.
	ErrRefused = errors.New("backup: the review refuses it")
	// ErrNotStuck is a restore that is not stuck, or not the stack's last.
	ErrNotStuck = errors.New("backup: this is no restore that is stuck")
	// ErrNothingKept is a restore that kept nothing, or nothing any more.
	ErrNothingKept = errors.New("backup: nothing that this restore replaced is there")
)

// Kept is a copy in the repository.
type Kept struct {
	Stack string `json:"stack"`
	Night bool   `json:"night"` // of a run of everything; else one of the stack alone
	Copy
}

// Image is a service whose image is another now than in the copy.
type Image struct {
	Service string `json:"service"`
	Copy    string `json:"copy"` // "" when the service was not there then
	Now     string `json:"now"`  // "" when it is not there now
}

// Facts are what a review goes by: the copy's sheet, and the host as it is.
type Facts struct {
	Copy Kept
	// StackID and Definition are the stack's as it is now.
	StackID    string
	Definition string
	Then       []string // the data of the definition in the copy's sheet
	Now        []string // the data of the definition that is applied
	LeftOut    []string // the volumes that the copy lacks, by their paths
	Elsewhere  []string // the data that lies on another disk than the stacks' folder
	Images     []Image
	Files      bool  // the definition's own files are others now
	Disk       int64 // free where the stacks are
	Memory     int64 // for a program more
	Needs      int64 // of memory
}

// RestoreReview is what a restore would do. Its hash is what an apply is given.
type RestoreReview struct {
	SHA256 string `json:"sha256"`
	Stack  string `json:"stack"`
	// Definition is a hash of what is applied now: a restore is refused when it
	// is another by then.
	Definition string   `json:"definition"`
	Copy       Kept     `json:"copy"`
	Replaces   []string `json:"replaces"` // the stack's data, by their paths from its user's home
	Images     []Image  `json:"images"`
	Files      bool     `json:"files_changed"`
	// What it needs, and what there is, in bytes.
	DiskNeeds   int64 `json:"disk_needs"`
	DiskFree    int64 `json:"disk_free"`
	MemoryNeeds int64 `json:"memory_needs"`
	MemoryFree  int64 `json:"memory_free"`
	// Refused is why it can't be done: "only-now <path>" and "only-then <path>"
	// for data that only the one definition has, "not-in-copy <path>",
	// "elsewhere <path>" for what is a disk of its own, which no rename reaches,
	// "no-data", "no-disk", "no-memory".
	Refused []string `json:"refused"`
}

// Review judges f. The definition that is applied now stays; so it must have the
// same data as the one that the copy was made of.
func Review(f Facts) RestoreReview {
	r := RestoreReview{Stack: f.Copy.Stack, Definition: f.Definition, Copy: f.Copy, Replaces: append([]string{}, f.Now...), Images: append([]Image{}, f.Images...), Files: f.Files,
		DiskNeeds: f.Copy.Bytes + f.Copy.Bytes/20 + 16<<20, DiskFree: f.Disk, MemoryNeeds: f.Needs, MemoryFree: f.Memory, Refused: []string{}}
	refuse := func(why string) { r.Refused = append(r.Refused, why) }
	for _, p := range f.Now {
		if !slices.Contains(f.Then, p) {
			refuse("only-now " + p)
		}
	}
	for _, p := range f.Then {
		if !slices.Contains(f.Now, p) {
			refuse("only-then " + p)
		} else if slices.Contains(f.LeftOut, p) {
			refuse("not-in-copy " + p)
		}
	}
	for _, p := range f.Elsewhere {
		refuse("elsewhere " + p)
	}
	if len(f.Now) == 0 {
		refuse("no-data")
	}
	if r.DiskFree < r.DiskNeeds {
		refuse("no-disk")
	}
	if r.MemoryFree < r.MemoryNeeds {
		refuse("no-memory")
	}
	// What is free changes by the second, and is no part of what is accepted.
	same := r
	same.DiskFree, same.MemoryFree, same.Refused = 0, 0, nil
	b, _ := json.Marshal(same) // plain values: it never fails
	h := sha256.Sum256(b)
	r.SHA256 = hex.EncodeToString(h[:])
	return r
}

// Copies are what is in the repository, and what a review needs of one.
type Copies interface {
	List(ctx context.Context, stack string) ([]Kept, error)
	// Facts are ErrNoCopy for a copy that is not that stack's.
	Facts(ctx context.Context, stack, snapshot string) (Facts, error)
	// Forget removes what a restore replaced, for good.
	Forget(ctx context.Context, r Restore) error
}

// RestoreAsk is backup.restore.check's param, and with Accept apply's.
type RestoreAsk struct {
	Stack    string `json:"stack"`
	Snapshot string `json:"snapshot"`
	Accept   string `json:"accept,omitempty"`
}

// ListAsk is backup.list's param.
type ListAsk struct {
	Stack string `json:"stack,omitempty"`
}

// KeptAsk is backup.kept.remove's.
type KeptAsk struct {
	Stack   string `json:"stack"`
	Restore string `json:"restore"`
}

func (m *Module) list(ctx context.Context, p ListAsk) ([]Kept, error) {
	release, err := m.take()
	if err != nil {
		return nil, err
	}
	defer release()
	t, err := m.ready(ctx)
	if err != nil {
		return nil, err
	}
	return t.Copies.List(ctx, p.Stack)
}

func (m *Module) checkRestore(ctx context.Context, p RestoreAsk) (RestoreReview, error) {
	release, err := m.take()
	if err != nil {
		return RestoreReview{}, err
	}
	defer release()
	t, err := m.ready(ctx)
	if err != nil {
		return RestoreReview{}, err
	}
	f, err := t.Copies.Facts(ctx, p.Stack, p.Snapshot)
	if err != nil {
		return RestoreReview{}, err
	}
	return Review(f), nil
}

func (m *Module) applyRestore(ctx context.Context, p RestoreAsk) (Begun, error) {
	life, release, err := m.takeForLife()
	if err != nil {
		return Begun{}, err
	}
	t, err := m.ready(ctx)
	var f Facts
	if err == nil {
		f, err = t.Copies.Facts(ctx, p.Stack, p.Snapshot)
	}
	got := Review(f)
	switch {
	case err != nil:
	case got.SHA256 != p.Accept:
		err = ErrChanged
	case len(got.Refused) > 0:
		err = ErrRefused
	}
	if err != nil {
		release()
		return Begun{}, err
	}
	r := Restore{ID: t.Runner.NewID(), Stack: p.Stack, StackID: f.StackID, Definition: f.Definition, Snapshot: p.Snapshot, Files: got.Copy.Files, Paths: pathsOf(got.Replaces)}
	now := r
	now.Began = t.Runner.Now().Unix()
	m.tellRestore(&now)
	m.going.Go(func() {
		defer release()
		defer m.tellRestore(nil)
		switch end, err := t.Restorer.Run(life, r); {
		case err != nil:
			m.log.Error("backup: the restore was not kept", "stack", r.Stack, "err", err)
		case end.Outcome != Done:
			m.log.Error("backup: the stack was not put back", "stack", r.Stack, "outcome", end.Outcome, "why", end.Why)
		}
	})
	return Begun{ID: r.ID}, nil
}

func (m *Module) removeKept(ctx context.Context, p KeptAsk) (struct{}, error) {
	release, err := m.take()
	if err != nil {
		return struct{}{}, err
	}
	defer release()
	t, err := m.open(ctx) // the place is not asked: it is on this host
	if err != nil {
		return struct{}{}, err
	}
	all, err := t.Restorer.Store.Restores(ctx, 1000)
	if err != nil {
		return struct{}{}, err
	}
	i := slices.IndexFunc(all, func(r Restore) bool { return r.ID == p.Restore && r.Stack == p.Stack })
	if i < 0 || !all[i].Kept || all[i].Ended == 0 {
		return struct{}{}, ErrNothingKept
	}
	// Of a stack that is stuck it may be the only whole data there is.
	same := slices.DeleteFunc(slices.Clone(all), func(r Restore) bool { return r.StackID != all[i].StackID })
	if _, stuck := StuckIn(same); stuck {
		return struct{}{}, ErrNothingKept
	}
	if err := t.Copies.Forget(ctx, all[i]); err != nil {
		return struct{}{}, err
	}
	all[i].Kept = false
	return struct{}{}, t.Restorer.Store.PutRestore(ctx, all[i])
}

// leave is for a stuck restore whose stack somebody put right by hand, or whose
// data is right as it is: from then on the stack is as any other.
func (m *Module) leave(ctx context.Context, p KeptAsk) (struct{}, error) {
	release, err := m.take()
	if err != nil {
		return struct{}{}, err
	}
	defer release()
	t, err := m.open(ctx)
	if err != nil {
		return struct{}{}, err
	}
	all, err := t.Restorer.Store.Restores(ctx, 1000)
	if err != nil {
		return struct{}{}, err
	}
	i := slices.IndexFunc(all, func(r Restore) bool { return r.ID == p.Restore && r.Stack == p.Stack })
	if i < 0 || all[i].Outcome != Stuck {
		return struct{}{}, ErrNotStuck
	}
	r := all[i]
	same := slices.DeleteFunc(slices.Clone(all), func(o Restore) bool { return o.StackID != r.StackID })
	if last, stuck := StuckIn(same); !stuck || last.ID != r.ID {
		return struct{}{}, ErrNotStuck
	}
	id, _, err := t.Restorer.Stacks.Identity(ctx, p.Stack)
	if err != nil {
		return struct{}{}, err
	}
	if id == r.StackID { // else it was removed, and there is nothing to let go
		hold, err := t.Restorer.Stacks.Hold(ctx, p.Stack)
		if err != nil {
			return struct{}{}, err
		}
		defer hold()
		if err := t.Restorer.Stacks.Unpark(ctx, p.Stack); err != nil {
			return struct{}{}, err
		}
	}
	r.Outcome = Left
	return struct{}{}, t.Restorer.Store.PutRestore(ctx, r)
}
