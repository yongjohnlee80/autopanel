package drive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
)

// named keeps the names a try uses.
type named struct {
	storage.Store
	names map[string]bool
}

func (n named) Put(ctx context.Context, object string, body []byte) error {
	n.names[object] = true
	return n.Store.Put(ctx, object, body)
}

func (n named) Begin(ctx context.Context, object string) (storage.Upload, error) {
	n.names[object] = true
	return n.Store.Begin(ctx, object)
}

// TestWhoseANameIs: a content's name, and a try's as Try makes it; nothing
// that only looks like either.
func TestWhoseANameIs(t *testing.T) {
	n := named{memory.New(), map[string]bool{}}
	if err := Try(t.Context(), n); err != nil || len(n.names) == 0 {
		t.Fatalf("a try: %v, %d names", err, len(n.names))
	}
	for name := range n.names {
		if !isTry(name) || isContent(name) {
			t.Errorf("a try's %q", name)
		}
	}
	content := strings.Repeat("7a", 26)
	if !isContent(content) || isTry(content) {
		t.Error("a content's name")
	}
	if !isContent(content[:51] + "q") {
		t.Error("a content's name that ends in q")
	}
	for _, other := range []string{"", content[:51] + "b", content[:51] + "7", content[:51] + "z", content[1:], content + "a", strings.ToUpper(content), content[1:] + "1", content[1:] + "/", "try-", "try-" + rand.Text()[1:], "try-" + rand.Text() + "x",
		"try-" + strings.ToLower(rand.Text()[:25]) + "a", "try-" + rand.Text()[1:] + "-", "retry-" + rand.Text()} {
		if isContent(other) || isTry(other) {
			t.Errorf("%q is taken for the drive's", other)
		}
	}
}

// sweptCore is a core that owes what it is given, and takes every word.
type sweptCore struct {
	Asker
	owes  []Owing
	asked []OwedAsk
	gone  []int64
	found []Swept
	words []Status // what the next reports are answered; OK after them
	gen   int64    // the settings'
}

func (c *sweptCore) Owed(_ context.Context, q OwedAsk) (Owed, Status, error) {
	c.asked = append(c.asked, q)
	for _, o := range c.owes {
		if o.ID > q.After {
			return Owed{Contents: []Owing{o}, More: true, Generation: c.gen, AsOf: 1000 + int64(len(c.asked))}, OK, nil // pages of one
		}
	}
	return Owed{Generation: c.gen}, OK, nil
}
func (c *sweptCore) Settings(context.Context) (Settings, Status, error) {
	return Settings{Generation: max(c.gen, 1), Bucket: fmt.Sprint("bucket ", c.gen)}, OK, nil
}
func (c *sweptCore) Swept(_ context.Context, q Swept) (Status, error) {
	c.found = append(c.found, q)
	if len(c.words) > 0 {
		st := c.words[0]
		c.words = c.words[1:]
		return st, nil
	}
	return OK, nil
}
func (c *sweptCore) Gone(_ context.Context, id int64) (Status, error) {
	c.gone = append(c.gone, id)
	return OK, nil
}

// cutting ends the sweep's time when one object is to be removed.
type cutting struct {
	storage.Store
	at      string
	cut     context.CancelFunc
	removed []string
}

func (c *cutting) Remove(ctx context.Context, object string) error {
	if object == c.at {
		c.at = ""
		c.cut()
		return ctx.Err()
	}
	c.removed = append(c.removed, object)
	return c.Store.Remove(ctx, object)
}

// TestASweepCutShortGoesOn: the next one goes on after the last content that
// was looked at, so a slow bucket's later ones have their turn; the one after
// that begins from the first again.
func TestASweepCutShortGoesOn(t *testing.T) {
	core := &sweptCore{}
	for i, n := range []string{"a", "b", "c"} {
		core.owes = append(core.owes, Owing{ID: int64(i + 1), Object: strings.Repeat(n, 52), Over: true})
	}
	b := &cutting{Store: memory.New(), at: core.owes[1].Object}
	s := NewServer(core, func(Settings) (storage.Store, error) { return b, nil }, DefaultTimes(), DefaultCounts(), discard())
	ctx, cut := context.WithCancel(t.Context())
	b.cut = cut
	for i, want := range []struct {
		fine    bool
		removed string
		from    int64
	}{{false, "a", 0}, {true, "bc", 1}, {true, "abc", 0}} {
		if i > 0 {
			ctx = t.Context()
		}
		b.removed, core.asked, core.gone = nil, nil, nil
		err := s.Sweep(ctx)
		got := ""
		for _, o := range b.removed {
			got += o[:1]
		}
		if n := len(core.found); i == 0 && n != 0 || i > 0 && (n != i || core.found[i-1].Whole != (i == 2)) {
			t.Errorf("sweep %d: the core was told %+v; one cut by the process's end says nothing, and only one from the first is whole", i, core.found)
		}
		if (err == nil) != want.fine || got != want.removed || len(core.gone) != len(want.removed) {
			t.Errorf("sweep %d: %v, removed %q, gone %v; want %q", i, err, got, core.gone, want.removed)
		}
		for j, q := range core.asked {
			if q.Begin != (j == 0) || j == 0 && (q.After != want.from || q.AsOf != 0) || j > 0 && q.AsOf != 1001 {
				t.Errorf("sweep %d, question %d: %+v, want it to begin once, after %d, and then as of the first answer", i, j, q, want.from)
			}
		}
	}
}

// hiding is a bucket that keeps old versions: what is removed is not listed
// and has no length, and its bytes are still there.
type hiding struct {
	storage.Store
	on      bool
	noList  bool // the list of uploads fails
	removed int
}

func (h *hiding) Unfinished(ctx context.Context, after string) ([]storage.Unfinished, string, error) {
	if h.noList {
		return nil, "", errors.New("SlowDown")
	}
	return h.Store.Unfinished(ctx, after)
}

func (h *hiding) Remove(ctx context.Context, object string) error {
	h.removed++
	if err := h.Store.Remove(ctx, object); err != nil || !h.on {
		return err
	}
	return fmt.Errorf("remove %s: %w", object, storage.ErrKeepsOld)
}

// TestABucketThatKeepsOldVersions: it is refused by a try. A sweep lets no
// row go there and removes nothing more, since each delete leaves a marker;
// in a bucket that keeps none, the same rows go.
func TestABucketThatKeepsOldVersions(t *testing.T) {
	b := &hiding{Store: memory.New(), on: true}
	if err := Try(t.Context(), b); !errors.Is(err, ErrTry) || !errors.Is(err, storage.ErrKeepsOld) {
		t.Errorf("a try: %v, want ErrTry for ErrKeepsOld", err)
	}
	core := &sweptCore{}
	for i, n := range []string{"a", "q"} {
		o := Owing{ID: int64(i + 1), Object: strings.Repeat(n, 52), Over: true}
		core.owes = append(core.owes, o)
		if err := b.Put(t.Context(), o.Object, []byte("bytes")); err != nil {
			t.Fatal(err)
		}
	}
	s := NewServer(core, func(Settings) (storage.Store, error) { return b, nil }, DefaultTimes(), DefaultCounts(), discard())
	for _, b.noList = range []bool{false, false, true} { // also said when something failed before it
		b.removed = 0
		if err := s.Sweep(t.Context()); !errors.Is(err, storage.ErrKeepsOld) || b.removed != 1 || len(core.gone) != 0 {
			t.Errorf("a sweep: %v, %d removals, gone %v; want ErrKeepsOld, 1 and none", err, b.removed, core.gone)
		}
	}
	b.on, b.noList = false, false
	if err := s.Sweep(t.Context()); err != nil || !slices.Equal(core.gone, []int64{1, 2}) {
		t.Errorf("a bucket that keeps none: %v, gone %v", err, core.gone)
	}
	var said []string
	for _, f := range core.found {
		said = append(said, fmt.Sprintf("%v %s %d %v", f.Whole, f.Why, f.Failed, f.Listing != nil))
	}
	if want := []string{"false keeps_old 1 false", "false keeps_old 1 false", "false keeps_old 2 false", "true  0 true"}; !slices.Equal(said, want) {
		t.Errorf("the core was told %q, want %q", said, want)
	}
}

// stubborn is a bucket that refuses to remove one object.
type stubborn struct {
	storage.Store
	object string
}

func (b stubborn) Remove(ctx context.Context, object string) error {
	if object == b.object {
		return errors.New("AccessDenied")
	}
	return b.Store.Remove(ctx, object)
}

// TestASweepThatFailedIsNotWhole: it went through all of it, and one removal
// failed; the list of the objects was made all the same.
func TestASweepThatFailedIsNotWhole(t *testing.T) {
	core := &sweptCore{}
	for i, n := range []string{"a", "q"} {
		core.owes = append(core.owes, Owing{ID: int64(i + 1), Object: strings.Repeat(n, 52), Over: true})
	}
	s := NewServer(core, func(Settings) (storage.Store, error) { return stubborn{memory.New(), core.owes[0].Object}, nil }, DefaultTimes(), DefaultCounts(), discard())
	err := s.Sweep(t.Context())
	if err == nil || !slices.Equal(core.gone, []int64{2}) || len(core.found) != 1 {
		t.Fatalf("%v, gone %v, told %+v", err, core.gone, core.found)
	}
	if f := core.found[0]; f.Whole || f.Why != WhyBucket || f.Failed != 1 || f.Listing == nil {
		t.Errorf("the core was told %+v", f)
	}
}

// TestAListTheCoreDidNotTakeIsMadeAgain: by the next sweep; and one it took is
// not made again the same day.
func TestAListTheCoreDidNotTakeIsMadeAgain(t *testing.T) {
	core := &sweptCore{words: []Status{Unavailable, Stopped}}
	b := memory.New()
	if err := b.Put(t.Context(), "notes.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	s := NewServer(core, func(Settings) (storage.Store, error) { return b, nil }, DefaultTimes(), DefaultCounts(), discard())
	var had []bool
	for range 4 {
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		l := core.found[len(core.found)-1].Listing
		had = append(had, l != nil && l.Others == 1)
	}
	if !slices.Equal(had, []bool{true, true, true, false}) {
		t.Errorf("the reports had the list %v, want it until it was taken", had)
	}
}

// TestAnotherBucketIsListedAtOnce: by a process that outlives the change, and
// also when the first bucket is set again and the other was never swept, since
// the core dropped what it knew. Under the same settings it is once a day.
func TestAnotherBucketIsListedAtOnce(t *testing.T) {
	core := &sweptCore{gen: 1}
	stores := map[string]storage.Store{}
	for i, objects := range map[int]int{1: 1, 2: 2, 4: 1} { // 1 and 4 are the first bucket
		b := memory.New()
		for n := range objects {
			if err := b.Put(t.Context(), fmt.Sprint("notes ", n), []byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		stores[fmt.Sprint("bucket ", i)] = b
	}
	s := NewServer(core, func(k Settings) (storage.Store, error) { return stores[k.Bucket], nil }, DefaultTimes(), DefaultCounts(), discard())
	for _, step := range []struct {
		gen   int64
		want  int // the objects listed; -1 for no list
		after time.Duration
	}{{1, 1, 0}, {1, -1, 0}, {2, 2, 0}, {2, -1, countEvery - time.Minute}, {2, 2, time.Minute}, {4, 1, 0}, {4, -1, 0}} {
		core.gen = step.gen
		s.counted = s.counted.Add(-step.after)
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		f, got := core.found[len(core.found)-1], -1
		if f.Listing != nil {
			got = f.Listing.Others
		}
		if f.Generation != step.gen || got != step.want {
			t.Errorf("settings %d: told of %d with the list %d, want %d", step.gen, f.Generation, got, step.want)
		}
	}
}

// TestWhyASweepFailed: in one word, and never the bucket's own.
func TestWhyASweepFailed(t *testing.T) {
	for want, err := range map[string]error{
		"":          nil,
		WhyKeepsOld: fmt.Errorf("the sweep stopped: %w", fmt.Errorf("remove: %w", storage.ErrKeepsOld)),
		WhyBucket:   errors.New("AccessDenied"),
		WhyCore:     fmt.Errorf("report it gone: %w", cmpErr(nil, Unavailable)),
	} {
		if got := why(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
	if got := why(fmt.Errorf("1 failed: %w", ErrCoreDown)); got != WhyCore {
		t.Errorf("no answer: %q", got)
	}
}

// TestAnUploadOfATryIsLeftWhileYoung: by the bucket's clock, and also when
// that says nothing.
func TestAnUploadOfATryIsLeftWhileYoung(t *testing.T) {
	s := NewServer(nil, nil, DefaultTimes(), DefaultCounts(), discard())
	for name, c := range map[string]struct {
		begun time.Time
		over  bool
	}{
		"young":            {time.Now().Add(-tryHeld + time.Minute), false},
		"old":              {time.Now().Add(-tryHeld - time.Minute), true},
		"a little ahead":   {time.Now().Add(tryAhead - time.Minute), false},
		"far ahead":        {time.Now().Add(tryAhead + time.Hour), false},
		"no time":          {time.Time{}, false},
		"the clock's zero": {time.Unix(0, 0), false},
	} {
		if got := s.isOver(storage.Unfinished{Object: "try-x", Begun: c.begun}); got != c.over {
			t.Errorf("%s: over %v", name, got)
		}
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
