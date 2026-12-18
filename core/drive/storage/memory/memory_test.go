package memory_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/conformance"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
)

// TestTheStorageInMemoryConforms: the storage the drive's tests run on
// keeps the contract any bucket must.
func TestTheStorageInMemoryConforms(t *testing.T) {
	s := memory.New()
	conformance.Run(t, conformance.Target{
		New:           func(page int) storage.Store { return s.Pages(page) },
		FinishRefused: s.FinishRefused,
		FinishLost:    s.FinishLost,
		PartCut:       s.PartCut,
		Unreachable: func() storage.Store {
			down := memory.New()
			down.Down(errors.New("the bucket cannot be reached"))
			return down
		},
	})
}

// TestABucketThatIsDown: a bucket made to fail refuses every call and keeps
// what it held; and a call whose context is over is not carried out.
func TestABucketThatIsDown(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	if err := s.Put(ctx, "a", []byte("kept")); err != nil {
		t.Fatal(err)
	}
	u, err := s.Begin(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("down")
	s.Down(down)
	for what, err := range map[string]error{
		"Put":    s.Put(ctx, "c", nil),
		"Remove": s.Remove(ctx, "a"),
		"Part":   u.Part(ctx, 1, []byte("x")),
		"Finish": u.Finish(ctx),
		"Abort":  u.Abort(ctx),
	} {
		if !errors.Is(err, down) {
			t.Errorf("%s while the bucket is down: %v", what, err)
		}
	}
	s.Down(nil)
	if n, err := s.Length(ctx, "a"); err != nil || n != 4 {
		t.Errorf("the object after the bucket is back: %d, %v", n, err)
	}
	if page, _, err := s.Unfinished(ctx, ""); err != nil || len(page) != 1 || page[0].Upload != u.ID() {
		t.Errorf("the upload after the bucket is back: %v, %v", page, err)
	}

	over, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Remove(over, "a"); !errors.Is(err, context.Canceled) {
		t.Errorf("a call whose context is over: %v", err)
	}
	if n, err := s.Length(ctx, "a"); err != nil || n != 4 {
		t.Errorf("the object after that call: %d, %v", n, err)
	}
}

// TestTheBucketsClock: an upload is begun at the bucket's time.
func TestTheBucketsClock(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.Clock(func() time.Time { return at })
	if _, err := s.Begin(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if page, _, err := s.Unfinished(ctx, ""); err != nil || len(page) != 1 || !page[0].Begun.Equal(at) {
		t.Fatalf("%v, %v; want one upload begun at %v", page, err, at)
	}
}

// TestAnUploadOfNoPart is not finished.
func TestAnUploadOfNoPart(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	u, err := s.Begin(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Finish(ctx); err == nil {
		t.Fatal("an upload of no part was finished")
	}
	if _, err := s.Length(ctx, "a"); !errors.Is(err, storage.ErrNoObject) {
		t.Fatalf("its object: %v, want ErrNoObject", err)
	}
}
