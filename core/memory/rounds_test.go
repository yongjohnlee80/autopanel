package memory

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"
)

// fakeHost is units and a journal a test makes.
type fakeHost struct {
	units []Seen
	found Found
	err   error
	asked []string
}

func (h *fakeHost) Units(context.Context) ([]Seen, error) { return h.units, h.err }
func (h *fakeHost) Journal(_ context.Context, cursor string) (Found, error) {
	h.asked = append(h.asked, cursor)
	return h.found, h.err
}

// fakeStore is a Store in memory. basesErr and roundErr are what it refuses with.
type fakeStore struct {
	mu                  sync.Mutex
	hours               map[[2]any]Reading
	late                []Late
	bases               map[string]Base
	last, pruned, read  int64
	journalErr          error
	prunes, rounds      int
	journals            []Found
	basesErr, roundErr  error
	cursorErr, pruneErr error
}

func newStore() *fakeStore { return &fakeStore{hours: map[[2]any]Reading{}, bases: map[string]Base{}} }

func (f *fakeStore) Bases(context.Context) (out []Base, _ int64, _ error) {
	for _, b := range f.bases {
		out = append(out, b)
	}
	return out, f.last, f.basesErr
}
func (f *fakeStore) Round(_ context.Context, at int64, rows []Reading, late []Late, bases []Base) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rounds++
	if f.roundErr != nil {
		return f.roundErr
	}
	for _, r := range rows {
		k := [2]any{r.Component, r.Hour}
		if was, ok := f.hours[k]; ok {
			r = merge(was, r)
		}
		f.hours[k] = r
	}
	for _, b := range bases {
		f.bases[b.Component] = b
	}
	f.late, f.last = append(f.late, late...), at
	return nil
}
func (f *fakeStore) Cursor(context.Context) (string, int64, error) {
	if len(f.journals) == 0 {
		return "", f.read, f.cursorErr
	}
	return f.journals[len(f.journals)-1].Cursor, f.read, f.cursorErr
}
func (f *fakeStore) Journal(_ context.Context, at int64, v Found) error {
	if f.journalErr != nil {
		return f.journalErr
	}
	f.journals, f.read = append(f.journals, v), at
	return nil
}
func (f *fakeStore) History(context.Context, string, int64) (History, error) {
	return History{}, nil
}
func (f *fakeStore) Prune(_ context.Context, before int64) error {
	f.prunes, f.pruned = f.prunes+1, before
	return f.pruneErr
}

func keeper(h Host, st Store, now *int64) *Keeper {
	k := NewKeeper(h, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	k.now = func() time.Time { return time.Unix(*now, 0) }
	return k
}

func core(when, peak, current int64, killed int) Seen {
	s := seen(when, at(3, 0, 0), peak, current, killed)
	s.Component, s.Boot, s.Cgroup = "core", "boot", 1
	return s
}

// TestARoundTheStoreRefusesIsInTheNextOnes: its figures are kept with the next
// round's, and its counts are counted once.
func TestARoundTheStoreRefusesIsInTheNextOnes(t *testing.T) {
	ctx, now, refused := context.Background(), at(10, 0, 20), errors.New("the disk is full")
	st, h := newStore(), &fakeHost{}
	k := keeper(h, st, &now)
	step := func(when, peak, current int64, killed int, want error) {
		t.Helper()
		now, h.units = when, []Seen{core(when, peak, current, killed)}
		if err := k.round(ctx); !errors.Is(err, want) {
			t.Fatalf("%v; want %v", err, want)
		}
	}
	step(at(10, 0, 20), 40, 30, 0, nil)
	st.roundErr = refused
	step(at(10, 5, 0), 90, 80, 1, refused) // the peak and a kill, in a round that is not kept
	step(at(10, 10, 0), 90, 50, 1, refused)
	st.roundErr, st.basesErr = nil, refused
	step(at(10, 15, 0), 90, 85, 2, refused)
	st.basesErr = nil
	step(at(10, 20, 0), 90, 31, 2, nil)
	step(at(10, 25, 0), 90, 31, 2, nil)
	want := Reading{Component: "core", Hour: at(10, 0, 0), Peak: 90 * mb, Sampled: true, Working: 85 * mb, Killed: 2}
	if got := st.hours[[2]any{"core", at(10, 0, 0)}]; got != want || len(st.hours) != 1 || len(st.late) != 0 {
		t.Errorf("got %+v, %v\nwant %+v", got, st.late, want)
	}
	if len(k.unkept) != 0 {
		t.Errorf("still held: %+v", k.unkept)
	}
}

func TestTheOldIsForgottenOnceADay(t *testing.T) {
	ctx, now := context.Background(), at(23, 50, 0)
	st := newStore()
	k := keeper(&fakeHost{}, st, &now)
	for range 4 {
		if err := k.round(ctx); err != nil {
			t.Fatal(err)
		}
		now += 300
	}
	if st.prunes != 2 || st.pruned != at(24, 0, 0)-Kept {
		t.Errorf("%d times, the last before %d", st.prunes, st.pruned)
	}
	st.pruneErr = errors.New("busy")
	now += day
	if err := k.round(ctx); !errors.Is(err, st.pruneErr) || k.pruned == now-now%day {
		t.Errorf("one that failed is not asked again: %v", err)
	}
}

func TestTheJournalIsReadOnFromItsCursor(t *testing.T) {
	ctx, now := context.Background(), at(10, 0, 0)
	st, h := newStore(), &fakeHost{found: Found{Cursor: "a", Kills: []Kill{{Component: "core"}}}}
	k := keeper(h, st, &now)
	for range 2 {
		if err := k.journal(ctx); err != nil {
			t.Fatal(err)
		}
		now += 300
	}
	// Nothing was written since: that it was read is kept all the same.
	if !reflect.DeepEqual(h.asked, []string{"", "a"}) || st.read != at(10, 5, 0) {
		t.Errorf("asked from %q, read at %d", h.asked, st.read)
	}
	h.err = errors.New("no journal")
	if err := k.journal(ctx); !errors.Is(err, h.err) || st.read != at(10, 5, 0) {
		t.Errorf("a journal that cannot be read: %v, read at %d", err, st.read)
	}
	if err := k.round(ctx); !errors.Is(err, h.err) {
		t.Errorf("units that cannot be read: %v", err)
	}
	st.cursorErr = errors.New("the store is away")
	if err := k.journal(ctx); !errors.Is(err, st.cursorErr) {
		t.Errorf("a cursor that cannot be read: %v", err)
	}
}

// TestAnEndSaysWhenItBegan, when a round read it: also one the core before this
// one read, and one that the store did not take at first.
func TestAnEndSaysWhenItBegan(t *testing.T) {
	ctx, now := context.Background(), at(10, 5, 0)
	st, h := newStore(), &fakeHost{}
	st.last, st.bases["gate"] = at(10, 0, 0), Base{Component: "gate", Invocation: "before", Began: 7, At: at(10, 0, 0)}
	k := keeper(h, st, &now)
	u := seen(now, at(10, 1, 0), 40, 30, 0)
	u.Component, u.Invocation = "site", "now"
	h.units = []Seen{u}
	if err := k.round(ctx); err != nil {
		t.Fatal(err)
	}
	h.units = nil
	h.found = Found{Cursor: "a", Ends: []Ended{{Invocation: "before"}, {Invocation: "now"}, {Invocation: "short"}}}
	st.journalErr = errors.New("busy")
	if err := k.journal(ctx); !errors.Is(err, st.journalErr) {
		t.Fatal(err)
	}
	st.journalErr = nil
	h.found.Ends = []Ended{{Invocation: "before"}, {Invocation: "now"}, {Invocation: "short"}}
	if err := k.journal(ctx); err != nil {
		t.Fatal(err)
	}
	if e := st.journals[0].Ends; e[0].Began != 7 || e[1].Began != at(10, 1, 0) || e[2].Began != 0 || len(k.began) != 0 {
		t.Errorf("%+v, still held %v", e, k.began)
	}
	for i := range int64(1001) {
		k.began[time.Unix(i, 0).String()] = i
	}
	if err := k.journal(ctx); err != nil || len(k.began) != 0 {
		t.Errorf("starts whose end nobody tells are held: %d, %v", len(k.began), err)
	}
}

// TestRunEndsWithItsContext: the first round is at once, and one that fails
// does not end it.
func TestRunEndsWithItsContext(t *testing.T) {
	now := at(10, 4, 59)
	ctx, cancel := context.WithCancel(context.Background())
	st := newStore()
	st.roundErr, st.cursorErr = errors.New("no"), errors.New("no")
	k := keeper(&fakeHost{}, st, &now)
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		st.mu.Lock()
		n := st.rounds
		st.mu.Unlock()
		if n >= 2 { // the clock stands at a second before the round: each wait is one
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no second round")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("it runs on")
	}
}

// TestAUnitThatIsGoneWasNotSeenToItsEnd: its last hour is not exact any more,
// said once.
func TestAUnitThatIsGoneWasNotSeenToItsEnd(t *testing.T) {
	ctx, now := context.Background(), at(10, 5, 0)
	st, h := newStore(), &fakeHost{}
	k := keeper(h, st, &now)
	u := seen(now, at(10, 1, 0), 40, 30, 0)
	u.Component, u.Boot, u.Cgroup = "site", "boot", 7
	h.units = []Seen{u}
	hour := [2]any{"site", at(10, 0, 0)}
	if err := k.round(ctx); err != nil || st.hours[hour].Sampled {
		t.Fatalf("%v, %+v", err, st.hours)
	}
	h.units = nil
	for range 3 {
		now += 1200
		if err := k.round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := Reading{Component: "site", Hour: at(10, 0, 0), Peak: 40 * mb, Sampled: true, Working: 30 * mb}
	if len(st.hours) != 1 || st.hours[hour] != want {
		t.Errorf("got %+v\nwant %+v", st.hours, want)
	}
}
