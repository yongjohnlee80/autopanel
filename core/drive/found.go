package drive

import (
	"context"
	"sync"
	"time"
)

// WHAT THE SWEEPS FOUND — the last words of the drive's process about the
// bucket, held in memory and tied to the bucket they are about. Another
// bucket, one given up on, or a start of the core drops them, and then
// nothing is known until the next sweep: "not checked yet", never "nothing
// found".
//
// Decision: docs/decisions/drive.md#what-the-sweep-found

// Why the last sweep did not do all it was to do. The bucket's own words are
// another host's and stay in the log.
const (
	WhyKeepsOld = "keeps_old" // the bucket keeps old versions: what is removed stays there
	WhyBucket   = "bucket"    // the bucket refused, or did not answer
	WhyCore     = "core"      // the core did not answer the process
	WhyTime     = "time"      // the sweep's time was over; the next goes on from there
)

// Report is what one sweep says of itself.
type Report struct {
	Whole  bool   // every dead content was looked at, and nothing failed
	Why    string // one of the words above; "" when nothing failed
	Failed int    // how many things did
	Strays *Strays
}

// Strays are what a whole list of the bucket's objects found. A list that
// failed or was cut short finds none.
type Strays struct {
	Unknown int      `json:"unknown"` // objects no content has
	Names   []string `json:"names"`   // some of them
	Others  int      `json:"others"`  // objects that are not the drive's
}

// Found is what is known of the bucket: each time is 0 for never since the
// core started or the bucket was set.
type Found struct {
	Tried  int64  `json:"tried"` // when the last sweep ended
	Why    string `json:"why"`
	Failed int    `json:"failed"`
	Whole  int64  `json:"whole"`  // when the last one that did all of it ended
	Listed int64  `json:"listed"` // when the last whole listing did
	Strays
}

const (
	unknownNamed = 10  // names of a listing that are kept
	unknownName  = 128 // and the longest: the process's word is not taken for its size
)

type finds struct {
	mu sync.Mutex
	Found
}

// Swept keeps what a sweep under the settings of generation says. One that
// ran with other settings may speak of another bucket: ErrOldReport, and
// nothing is kept. No bucket is set between the look and the keeping.
func (b *Buckets) Swept(ctx context.Context, generation int64, r Report) error {
	b.door.RLock()
	defer b.door.RUnlock()
	now, err := b.Settings(ctx)
	if err != nil {
		return err
	}
	if now.Generation != generation {
		return ErrOldReport
	}
	b.found.mu.Lock()
	defer b.found.mu.Unlock()
	f, at := &b.found.Found, time.Now().Unix()
	f.Tried, f.Failed, f.Why = at, max(r.Failed, 0), ""
	switch r.Why {
	case "", WhyKeepsOld, WhyBucket, WhyCore, WhyTime:
		f.Why = r.Why
	default:
		f.Why = WhyBucket
	}
	if r.Whole {
		f.Whole = at
	}
	if l := r.Strays; l != nil {
		f.Listed, f.Strays = at, Strays{Unknown: max(l.Unknown, 0), Others: max(l.Others, 0)}
		for _, n := range l.Names[:min(len(l.Names), unknownNamed)] {
			if len(n) <= unknownName {
				f.Names = append(f.Names, n)
			}
		}
	}
	return nil
}

// Found is what is known of the bucket that is set now.
func (b *Buckets) Found(ctx context.Context) (Found, error) {
	b.door.RLock()
	defer b.door.RUnlock()
	if _, err := b.Settings(ctx); err != nil {
		return Found{}, err
	}
	b.found.mu.Lock()
	defer b.found.mu.Unlock()
	f := b.found.Found
	f.Names = append([]string{}, f.Names...)
	return f, nil
}

// forget drops what was found: another bucket was set, or this one was given
// up on.
func (b *Buckets) forget() {
	b.found.mu.Lock()
	defer b.found.mu.Unlock()
	b.found.Found = Found{}
}

// late is how long a dead content may take to go. A sweep is hourly, so many
// have failed by then.
const late = 24 * time.Hour

// Late is how many contents have been dead for a day and are still owed a
// delete.
func (d *Drive) Late(ctx context.Context) (int64, error) {
	return d.store.DeadSince(ctx, d.at()-int64(late.Seconds()))
}

// SweepState is what drive.sweep.get answers.
type SweepState struct {
	Owed int64 `json:"owed"` // dead contents the bucket still has to delete
	Late int64 `json:"late"` // those that have been so for a day
	// Astray are the members whose drive's figures are not what its contents
	// add up to. Host checks, which more may read, only counts them.
	Astray []string `json:"astray"`
	Found
}

func (m *Module) sweepGet(ctx context.Context, _ struct{}) (s SweepState, err error) {
	if m.bucket == nil {
		return s, ErrNoBucket
	}
	if s.Found, err = m.bucket.Found(ctx); err != nil {
		return SweepState{}, err
	}
	if s.Owed, err = m.drive.store.DeadCount(ctx); err != nil {
		return SweepState{}, err
	}
	if s.Late, err = m.drive.Late(ctx); err != nil {
		return SweepState{}, err
	}
	names, err := m.drive.Astray(ctx)
	s.Astray = append([]string{}, names...)
	return s, err
}
