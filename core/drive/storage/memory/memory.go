// Package memory is a bucket in memory: the storage the drive's own tests
// run on. It keeps the contract every storage does, which its tests show
// with the conformance suite, and it can be made to fail as a bucket does.
package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// errNoUpload is the bucket's answer for an upload it does not hold: it was
// finished, aborted, or never begun.
var errNoUpload = errors.New("memory storage: no such upload")

// errFault is what a call answers when the bucket was told to fail it.
var errFault = errors.New("memory storage: the bucket failed, as it was told to")

// bucket is what several Stores share: the objects and the uploads.
type bucket struct {
	mu      sync.Mutex
	objects map[string][]byte
	uploads []*upload // those begun and neither finished nor aborted
	seq     int
	now     func() time.Time
	down    error

	finishRefused, finishLost, partCut bool
	held                               *held // the next put or finish waits here
}

// held is a write the bucket has taken and not yet carried out.
type held struct {
	arrived chan struct{}
	release chan struct{}
}

// Store is a bucket in memory. Its zero value is not one: use New.
type Store struct {
	b    *bucket
	page int
}

type upload struct {
	b      *bucket
	object string
	id     string
	begun  time.Time
	parts  [][]byte
}

// New is an empty bucket, whose lists come in pages of 1000.
func New() *Store {
	return &Store{b: &bucket{objects: map[string][]byte{}, now: time.Now}, page: 1000}
}

// Pages is the same bucket, with lists in pages of n entries; 0 is the
// bucket's own 1000.
func (s *Store) Pages(n int) *Store {
	if n <= 0 {
		n = 1000
	}
	return &Store{b: s.b, page: n}
}

// Clock sets the bucket's clock: what says when an upload was begun.
func (s *Store) Clock(now func() time.Time) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	s.b.now = now
}

// Down makes every call fail with err, as a bucket that cannot be reached
// does, until Down(nil). Nothing the bucket holds changes meanwhile.
func (s *Store) Down(err error) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	s.b.down = err
}

// FinishRefused makes the next finish fail and do nothing: the upload stays
// unfinished, and no object is made.
func (s *Store) FinishRefused() { s.arm(func(b *bucket) { b.finishRefused = true }) }

// FinishLost makes the next finish fail after it was carried out: the object
// is there, and the caller is not told.
func (s *Store) FinishLost() { s.arm(func(b *bucket) { b.finishLost = true }) }

// PartCut makes the next part fail: none of it is taken.
func (s *Store) PartCut() { s.arm(func(b *bucket) { b.partCut = true }) }

// Hold makes the next Put or Finish one the bucket has taken and has not
// carried out: arrived closes when it is there, and release carries it out.
// A caller that gives up meanwhile gets its context's error, and the write
// still lands at the release, as one that a real bucket had accepted does.
func (s *Store) Hold() (arrived <-chan struct{}, release func()) {
	h := &held{arrived: make(chan struct{}), release: make(chan struct{})}
	s.arm(func(b *bucket) { b.held = h })
	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

// write carries out a put or a finish: at once, or when a hold lets it go.
// do runs with the bucket locked.
func (b *bucket) write(ctx context.Context, do func() error) error {
	b.mu.Lock()
	if err := b.refuses(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	h := b.held
	b.held = nil
	if h == nil {
		defer b.mu.Unlock()
		return do()
	}
	b.mu.Unlock()
	close(h.arrived)
	done := make(chan error, 1)
	go func() {
		<-h.release
		b.mu.Lock()
		defer b.mu.Unlock()
		done <- do()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) arm(set func(*bucket)) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	set(s.b)
}

// take answers whether a fault was armed, and disarms it.
func take(armed *bool) bool {
	was := *armed
	*armed = false
	return was
}

// refuses answers why a call fails before it begins, if it does: its
// context is over, or the bucket is down.
func (b *bucket) refuses(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.down
}

func (s *Store) Put(ctx context.Context, object string, body []byte) error {
	b, kept := s.b, bytes.Clone(body)
	return b.write(ctx, func() error {
		b.objects[object] = kept
		return nil
	})
}

func (s *Store) Begin(ctx context.Context, object string) (storage.Upload, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return nil, err
	}
	b.seq++
	u := &upload{b: b, object: object, id: fmt.Sprintf("upload-%08d", b.seq), begun: b.now()}
	b.uploads = append(b.uploads, u)
	return u, nil
}

func (s *Store) Read(ctx context.Context, object string, from, to int64) (io.ReadCloser, int64, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return nil, 0, err
	}
	o, ok := b.objects[object]
	switch {
	case !ok:
		return nil, 0, storage.ErrNoObject
	case from < 0 || from >= to || from >= int64(len(o)):
		return nil, 0, storage.ErrNoRange
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(o[from:min(to, int64(len(o)))]))), int64(len(o)), nil
}

func (s *Store) Length(ctx context.Context, object string) (int64, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return 0, err
	}
	o, ok := b.objects[object]
	if !ok {
		return 0, storage.ErrNoObject
	}
	return int64(len(o)), nil
}

func (s *Store) Remove(ctx context.Context, object string) error {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return err
	}
	delete(b.objects, object)
	return nil
}

// place is where an upload stands in the list: by its object, then by its
// name.
func place(object, id string) string { return object + "\x00" + id }

func (s *Store) Unfinished(ctx context.Context, after string) ([]storage.Unfinished, string, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return nil, "", err
	}
	all := slices.Clone(b.uploads)
	sort.Slice(all, func(i, j int) bool { return place(all[i].object, all[i].id) < place(all[j].object, all[j].id) })
	var page []storage.Unfinished
	for _, u := range all {
		at := place(u.object, u.id)
		if after != "" && at <= after {
			continue
		}
		if len(page) == s.page {
			last := page[len(page)-1]
			return page, place(last.Object, last.Upload), nil
		}
		page = append(page, storage.Unfinished{Object: u.object, Upload: u.id, Begun: u.begun})
	}
	return page, "", nil
}

func (s *Store) AbortUpload(ctx context.Context, object, id string) error {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return err
	}
	b.uploads = slices.DeleteFunc(b.uploads, func(u *upload) bool { return u.object == object && u.id == id })
	return nil
}

func (s *Store) Objects(ctx context.Context, after string) ([]string, string, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(b.objects))
	for name := range b.objects {
		names = append(names, name)
	}
	sort.Strings(names)
	var page []string
	for _, name := range names {
		if after != "" && name <= after {
			continue
		}
		if len(page) == s.page {
			return page, page[len(page)-1], nil
		}
		page = append(page, name)
	}
	return page, "", nil
}

func (u *upload) ID() string { return u.id }

// held answers whether the bucket still holds the upload.
func (u *upload) held() bool { return slices.Contains(u.b.uploads, u) }

func (u *upload) Part(ctx context.Context, n int, body []byte) error {
	b := u.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return err
	}
	switch {
	case n != len(u.parts)+1:
		return storage.ErrOrder
	case !u.held():
		return errNoUpload
	case take(&b.partCut):
		return errFault
	}
	u.parts = append(u.parts, bytes.Clone(body))
	return nil
}

func (u *upload) Finish(ctx context.Context) error {
	b := u.b
	return b.write(ctx, func() error {
		switch {
		case !u.held():
			return errNoUpload
		case len(u.parts) == 0:
			return errors.New("memory storage: an upload of no part")
		case take(&b.finishRefused):
			return errFault
		}
		b.objects[u.object] = bytes.Join(u.parts, nil)
		b.uploads = slices.DeleteFunc(b.uploads, func(x *upload) bool { return x == u })
		if take(&b.finishLost) {
			return errFault
		}
		return nil
	})
}

func (u *upload) Abort(ctx context.Context) error {
	b := u.b
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refuses(ctx); err != nil {
		return err
	}
	b.uploads = slices.DeleteFunc(b.uploads, func(x *upload) bool { return x == u })
	return nil
}
