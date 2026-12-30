package drive

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// THE SWEEP — what the bucket still holds of contents that are dead, removed:
// their unfinished uploads aborted, their objects deleted, and each one
// reported gone once its grace is over and the bucket itself says that it
// holds nothing of it. The core says what is dead, and nothing is removed on
// any other word. No answer, and any failure, leaves a thing as it is for the
// next sweep, and holds up nothing else.
//
// Decision: docs/decisions/drive.md#the-sweep

const (
	// sweepMost ends a sweep whose bucket hardly answers. The next goes on
	// from the content it had come to.
	sweepMost = 30 * time.Minute
	// namesAsked is how many names one question to the core carries.
	namesAsked = 100
	// tryHeld is how long an upload a try of the bucket began is left alone:
	// a try takes a minute and a half at the most. tryAhead is how far in the
	// future its beginning may lie, by the bucket's clock: a bucket refuses
	// requests signed by a clock further off.
	tryHeld  = time.Hour
	tryAhead = 15 * time.Minute
	// countEvery is how often every object of the bucket is listed.
	countEvery = 24 * time.Hour
	// strangersNamed is how many of the objects with no row are named.
	strangersNamed = 10
)

// errNotNow is a core that has nothing to give: the vault is locked, or the
// drive is off and nothing is owed.
var errNotNow = errors.New("drive: the core gives nothing to sweep with now")

// sweeping sweeps at once and then every so often until the process stops. A
// sweep of which something failed is tried again sooner, and each time later.
func (s *Server) sweeping() {
	defer s.wg.Done()
	wait := s.times.Retry
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-s.base.Done():
			return
		case <-t.C:
		}
		err := s.Sweep(s.base)
		if s.base.Err() != nil {
			return
		}
		next := s.times.Sweep
		if err != nil {
			next, wait = min(wait, s.times.Sweep), min(2*wait, s.times.Sweep)
			if errors.Is(err, errNotNow) {
				s.log.Debug("drive: no sweep now", "again_in", next)
			} else {
				s.log.Warn("drive: a part of the sweep failed", "again_in", next, "err", err)
			}
		} else {
			wait = s.times.Retry
		}
		t.Reset(next)
	}
}

// troubles counts what failed and keeps the first, so that a bucket that is
// down makes one line of the log and not one for each object.
type troubles struct {
	n     int
	first error
}

func (t *troubles) add(what string, err error) {
	if err == nil {
		return
	}
	if t.n++; t.first == nil {
		t.first = fmt.Errorf("%s: %w", what, err)
	}
}

func (t *troubles) err() error {
	if t.n == 0 {
		return nil
	}
	return fmt.Errorf("%d failed, the first: %w", t.n, t.first)
}

// errCore is the core answering a sweep's question with a refusal.
var errCore = errors.New("the core refused")

// why is a sweep's error in the one word the core is told.
func why(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, storage.ErrKeepsOld):
		return WhyKeepsOld
	case errors.Is(err, errCore), errors.Is(err, ErrCoreDown):
		return WhyCore
	}
	return WhyBucket
}

// Sweep goes once through what is owed, and tells the core what it found. It
// answers what failed.
func (s *Server) Sweep(ctx context.Context) error {
	s.sweep.Lock()
	defer s.sweep.Unlock()
	found := Swept{}
	timed, cancel := context.WithTimeout(ctx, sweepMost)
	defer cancel()
	err := s.sweepOnce(timed, &found)
	if errors.Is(err, errNotNow) || found.Generation == 0 || ctx.Err() != nil {
		return err // nothing was looked at, or the process stops
	}
	if found.Why = why(err); found.Why == WhyBucket && timed.Err() != nil {
		found.Why = WhyTime // what failed was cut short
	}
	switch st, terr := s.core.Swept(ctx, found); {
	case terr != nil || st != OK:
		// A list of the objects that was not taken is made again by the next sweep.
		s.log.Warn("drive: the core did not take what a sweep found", "err", cmpErr(terr, st))
	case found.Listing != nil:
		s.counted, s.countedGen = time.Now(), found.Generation
	}
	return err
}

func (s *Server) sweepOnce(ctx context.Context, found *Swept) error {
	from := s.sweptTo

	// The core ends what is over before it answers, so an upload whose sender
	// is gone is among the dead of this sweep.
	page, st, err := s.core.Owed(ctx, OwedAsk{After: s.sweptTo, Begin: true})
	if err != nil {
		return err
	}
	var v *vault
	if st == OK {
		v = s.vaultOf(ctx, page.Generation)
	}
	if v == nil {
		return errNotNow
	}
	found.Generation = v.Generation
	var failed troubles
	defer func() { found.Failed = max(found.Failed, failed.n) }()
	asOf := page.AsOf // before the uploads are listed

	// The uploads first: a finish that comes after its upload was aborted
	// makes no object.
	listed, whole := s.sweepUploads(ctx, v, &failed)
	removed, gone := 0, 0
	for {
		for _, c := range page.Contents {
			// The bucket holds none of its parts when a whole list, begun after
			// its grace (Over is as of the first question), has no upload of its
			// name: not when one was just
			// aborted, since a part on its way then can still be kept.
			did, err := s.clear(ctx, v, c, c.Over && whole && !listed[c.Object])
			if ctx.Err() != nil {
				failed.add("the sweep's time", ctx.Err())
				return failed.err()
			}
			if errors.Is(err, storage.ErrKeepsOld) {
				// So it would be with each, and every delete leaves a marker. This
				// is what is said, whatever failed before it.
				found.Failed = failed.n + 1
				return fmt.Errorf("the sweep stopped, after %d that failed: %w", failed.n, err)
			}
			failed.add("a dead content", err)
			if err == nil {
				removed++
			}
			if did {
				gone++
			}
			s.sweptTo = c.ID
		}
		if !page.More {
			break
		}
		if page, st, err = s.core.Owed(ctx, OwedAsk{After: s.sweptTo, AsOf: asOf}); err != nil || st != OK {
			failed.add("the core's list", cmpErr(err, st))
			return failed.err()
		}
	}
	s.sweptTo = 0
	found.Whole = failed.n == 0 && from == 0
	if removed > 0 {
		s.log.Info("drive: swept", "removed", removed, "gone", gone)
	}

	// Once a day, and at once under other settings: they can name another bucket,
	// and the core then knows nothing of this one.
	if v.Generation != s.countedGen || time.Since(s.counted) >= countEvery {
		if l, err := s.count(ctx, v); err != nil {
			failed.add("the list of objects", err)
		} else {
			found.Listing = l
		}
	}
	return failed.err()
}

// cmpErr is why a question has no answer to go on with.
func cmpErr(err error, st Status) error {
	if err == nil && st != OK {
		err = fmt.Errorf("%w: it answered %q", errCore, st)
	}
	return err
}

// asked is one call to the bucket in a time of its own, which it shares with
// no transfer.
func (s *Server) asked(ctx context.Context, call func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, s.times.Check)
	defer cancel()
	return call(ctx)
}

// clear removes a dead content's object; settled says that nothing of it can
// come any more, and then the bucket's own word that there is no such object
// lets the core forget it. It is removed also when it was before: a write the
// bucket had taken can have landed since.
func (s *Server) clear(ctx context.Context, v *vault, c Owing, settled bool) (gone bool, err error) {
	if err := s.asked(ctx, func(ctx context.Context) error { return v.store.Remove(ctx, c.Object) }); err != nil {
		return false, fmt.Errorf("remove: %w", err)
	}
	if !settled {
		return false, nil
	}
	err = s.asked(ctx, func(ctx context.Context) error { _, err := v.store.Length(ctx, c.Object); return err })
	if err == nil {
		err = errors.New("the object is still there after it was removed")
	}
	if !errors.Is(err, storage.ErrNoObject) {
		return false, fmt.Errorf("measure: %w", err)
	}
	st, err := s.core.Gone(ctx, c.ID)
	if err = cmpErr(err, st); err != nil {
		return false, fmt.Errorf("report it gone: %w", err)
	}
	return true, nil
}

// sweepUploads aborts the bucket's unfinished uploads that nobody will finish.
// It answers the names of contents it met, aborted or not, and whether it saw
// the list to its end.
//
// An upload is aborted when its name has the form of a content's and the core
// says that no content being sent has it. The name was listed before the core
// is asked, so an upload begun meanwhile is not among them. One of a try goes
// when it is old. Any other name is not the drive's, and is left.
func (s *Server) sweepUploads(ctx context.Context, v *vault, failed *troubles) (listed map[string]bool, whole bool) {
	listed = map[string]bool{}
	after, others := "", 0
	for {
		var page []storage.Unfinished
		var next string
		err := s.asked(ctx, func(ctx context.Context) (err error) { page, next, err = v.store.Unfinished(ctx, after); return err })
		if err == nil && next != "" && next == after {
			err = errors.New("the bucket's list does not move on")
		}
		if err != nil {
			failed.add("the list of uploads", err)
			return listed, false
		}
		var names []string
		for _, u := range page {
			if isContent(u.Object) {
				listed[u.Object] = true
				names = append(names, u.Object)
			}
		}
		// Once a page, and again on the next: an object's uploads can go on there.
		slices.Sort(names)
		names = slices.Compact(names)
		unsent := map[string]bool{}
		for some := range slices.Chunk(names, namesAsked) {
			got, st, err := s.core.Unsent(ctx, some)
			if err = cmpErr(err, st); err != nil {
				failed.add("whose uploads they are", err) // these are left
				continue
			}
			for _, n := range got {
				unsent[n] = true
			}
		}
		for _, u := range page {
			switch {
			case isContent(u.Object) && unsent[u.Object], isTry(u.Object) && s.isOver(u):
				failed.add("abort an upload", s.asked(ctx, func(ctx context.Context) error { return v.store.AbortUpload(ctx, u.Object, u.Upload) }))
			case !isContent(u.Object) && !isTry(u.Object):
				others++
			}
		}
		if next == "" {
			if others > 0 {
				s.log.Info("drive: the bucket has unfinished uploads that are not the drive's; they are left", "uploads", others)
			}
			return listed, true
		}
		after = next
	}
}

// isOver reports whether an upload a try began was left behind: its try is
// long over. One with no time, or with one that can't be, is left and said.
func (s *Server) isOver(u storage.Unfinished) bool {
	age := time.Since(u.Begun)
	if u.Begun.Unix() <= 0 || age < -tryAhead {
		s.log.Warn("drive: an unfinished upload of a try has no time that can be; it is left", "object", u.Object, "begun", u.Begun)
		return false
	}
	return age >= tryHeld
}

// count lists every object of the bucket and answers how many of them are no
// content's. None is removed: the row that would say so is what is missing.
func (s *Server) count(ctx context.Context, v *vault) (*Listing, error) {
	after, unknown, others := "", 0, 0
	var named []string
	for {
		var page []string
		var next string
		err := s.asked(ctx, func(ctx context.Context) (err error) { page, next, err = v.store.Objects(ctx, after); return err })
		if err == nil && next != "" && next == after {
			err = errors.New("the bucket's list does not move on")
		}
		if err != nil {
			return nil, err
		}
		names := slices.DeleteFunc(slices.Clone(page), func(o string) bool { return !isContent(o) })
		others += len(page) - len(names)
		for some := range slices.Chunk(names, namesAsked) {
			got, st, err := s.core.Unknown(ctx, some)
			if err = cmpErr(err, st); err != nil {
				return nil, err
			}
			unknown += len(got)
			named = append(named, got[:min(len(got), strangersNamed-len(named))]...)
		}
		if next == "" {
			break
		}
		after = next
	}
	if unknown > 0 {
		s.log.Warn("drive: the bucket has objects that no content has; they are left", "objects", unknown, "some", named)
	}
	if others > 0 {
		s.log.Info("drive: the bucket has objects that are not the drive's; they are left", "objects", others)
	}
	return &Listing{Unknown: unknown, Names: named, Others: others}, nil
}

// isContent reports whether an object's name has the form of a content's: 32
// random bytes in small base32. No other program makes such a name by chance.
// The last letter carries one bit of them, so it is an a or a q.
func isContent(object string) bool {
	return len(object) == 52 && only(object, "abcdefghijklmnopqrstuvwxyz234567") && only(object[51:], "aq")
}

// isTry reports whether it has the form Try gives its object.
func isTry(object string) bool {
	rest, ok := strings.CutPrefix(object, tryName)
	return ok && len(rest) == 26 && only(rest, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
}

func only(s, letters string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune(letters, r) })
}
