package drive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// AN UPLOAD — one sender, which claims the ticket and keeps the lease. The
// body is read, sealed and sent a part at a time. Once the whole body is
// read and every part is taken, what is left (the finish, the object's
// length, the commit) no longer hangs on the browser's request: the gate
// ends a request in which nothing moves long before a large finish may be
// done. A browser that is gone by then finds the file in its list.
//
// Every call to the bucket ends with the lease, and none is begun after it.

var (
	errLease = errors.New("drive: the upload's lease is over")
	errOver  = errors.New("drive: the core ended the upload")
	errGone  = errors.New("drive: the browser is gone")
	errTime  = errors.New("drive: the upload took too long")
)

// sender is one upload under way.
type sender struct {
	s     *Server
	v     *vault
	c     Claimed
	ctx   context.Context // ends with the lease, the upload's time, the core's word or the process
	end   context.CancelCauseFunc
	moved atomic.Bool  // a byte came since the last renewal
	calls atomic.Int32 // the calls to the bucket that are out, each with a time of its own

	mu    sync.Mutex
	until time.Time   // the lease's end, as the sender takes it
	timer *time.Timer // ends ctx then
}

func (u *sender) word() AttemptAsk { return AttemptAsk{Content: u.c.Content, Attempt: u.c.Attempt} }

// leased takes a renewal that was sent at a time, and accepted.
func (u *sender) leased(sent time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.until = sent.Add(u.s.times.Lease - u.s.times.Margin)
	left := time.Until(u.until)
	if u.timer == nil {
		u.timer = time.AfterFunc(left, func() { u.end(errLease) })
		return
	}
	u.timer.Reset(left)
}

// alive is nil while the sender may call the bucket. It reads the time
// itself: a process that was stopped and went on may be past its lease
// before its timer has run.
func (u *sender) alive() error {
	if u.ctx.Err() != nil {
		return context.Cause(u.ctx)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !time.Now().Before(u.until) {
		return errLease
	}
	return nil
}

// renew says one renewal. An error is why the upload must stop: the core
// refused it. A core that can't answer extends nothing and ends nothing: the
// lease does.
func (u *sender) renew() error {
	sent := time.Now()
	_, st, err := u.s.core.Renew(u.ctx, u.word())
	switch {
	case err != nil, st == Unavailable:
		return nil
	case st != OK:
		return errOver
	}
	u.leased(sent)
	return nil
}

// keep renews while something moves, until ctx ends.
func (u *sender) keep() {
	t := time.NewTicker(u.s.times.Renew)
	defer t.Stop()
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-t.C:
		}
		if !u.moved.Swap(false) && u.calls.Load() == 0 {
			continue // nothing moves: the lease runs out
		}
		if err := u.renew(); err != nil {
			u.end(err)
			return
		}
	}
}

// call makes one call to the bucket, inside the lease and a time of its own.
func (u *sender) call(most time.Duration, do func(ctx context.Context) error) error {
	if err := u.alive(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(u.ctx, most)
	defer cancel()
	u.calls.Add(1)
	defer u.calls.Add(-1)
	return do(ctx)
}

// Read-side: body is the request's, counted as it moves.
type counted struct {
	io.Reader
	moved *atomic.Bool
}

func (c counted) Read(b []byte) (int, error) {
	n, err := c.Reader.Read(b)
	if n > 0 {
		c.moved.Store(true)
	}
	return n, err
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request, ticket string) {
	sent := time.Now()
	c, st, err := s.core.Claim(r.Context(), ClaimAsk{Request: request(r), Ticket: ticket})
	if err != nil || st != OK {
		refused(w, st, err)
		return
	}
	u := &sender{s: s, c: c}
	// The core lets no more uploads begin than there are places. The count
	// here is of what this process holds, whatever the core has let go.
	if !s.up.take(c.Member) {
		s.giveUp(u, nil)
		busy(w)
		return
	}
	ctx, end := context.WithCancelCause(s.base)
	u.ctx, u.end = ctx, end
	in := time.AfterFunc(s.times.Upload, func() { end(errTime) })
	over := func() { // the place is held until the last word is said
		in.Stop()
		end(nil)
		u.mu.Lock()
		u.timer.Stop()
		u.mu.Unlock()
		s.up.give(c.Member)
	}
	u.leased(sent)
	go u.keep()

	// While the body moves, the browser gone ends the upload; and an upload
	// that ends lets go of a read that waits for the browser.
	browser := context.AfterFunc(r.Context(), func() { end(errGone) })
	reads := http.NewResponseController(w)
	unblock := context.AfterFunc(ctx, func() { _ = reads.SetReadDeadline(time.Now()) })

	u.v = s.vaultOf(ctx, c.Generation)
	if u.v == nil || (r.ContentLength >= 0 && r.ContentLength != c.Size) {
		unblock()
		s.giveUp(u, nil)
		over()
		if u.v == nil {
			refused(w, Unavailable, nil)
		} else {
			refuse(w, http.StatusBadRequest, "drive.bad_size", "the body is not the size that was asked for")
		}
		return
	}
	up, wrapped, err := u.send(counted{r.Body, &u.moved})
	unblock()
	if err == nil && !browser() && ctx.Err() != nil {
		err = context.Cause(ctx) // it went as the last part was taken
	}
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		s.giveUp(u, up)
		over()
		s.failed(w, u, err)
		return
	}

	type outcome struct {
		file File
		st   Status
		err  error
	}
	done := make(chan outcome, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer over()
		f, st, err := u.settle(up, wrapped)
		done <- outcome{f, st, err}
	}()
	select {
	case o := <-done:
		switch {
		case o.err != nil:
			s.failed(w, u, o.err)
		case o.st != OK:
			refused(w, o.st, nil)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(o.file)
		}
	case <-r.Context().Done(): // the rest is done without the browser
	}
}

// send reads the body, seals it and sends it: an object of one part whole, a
// larger one in parts. up is nil for an object that was put whole. The one
// part it holds is let go when it returns.
func (u *sender) send(body io.Reader) (up storage.Upload, wrapped []byte, err error) {
	shape := format.Shape{Format: u.c.Format, Content: u.c.Content, Size: u.c.Size, Chunk: u.c.Chunk}
	seal, wrapped, err := format.New(u.v.Key, shape)
	if err != nil {
		return nil, nil, err
	}
	part, err := seal.Part(nil, body)
	if err != nil {
		return nil, nil, err
	}
	if shape.Length() <= int64(shape.Part()) {
		err := u.call(u.s.times.Part, func(ctx context.Context) error { return u.v.store.Put(ctx, u.c.Object, part) })
		return nil, wrapped, u.landed(err)
	}
	if err := u.call(u.s.times.Check, func(ctx context.Context) (err error) { up, err = u.v.store.Begin(ctx, u.c.Object); return err }); err != nil {
		return nil, nil, err
	}
	for n := 1; err == nil; n++ {
		send := func(ctx context.Context) error { return up.Part(ctx, n, part) }
		if err = u.call(u.s.times.Part, send); err != nil && u.alive() == nil {
			err = u.call(u.s.times.Part, send) // a part that failed was not taken: the same bytes again
		}
		if err != nil {
			return up, nil, err
		}
		part, err = seal.Part(part[:0], body)
	}
	if err != io.EOF {
		return up, nil, err
	}
	return up, wrapped, nil
}

// landed settles a put or a finish by the object's length. A bucket can say
// done with an error inside, and an answer can be lost after the bucket
// carried the write out: only an object of the right length is one.
func (u *sender) landed(said error) error {
	var length int64
	err := u.call(u.s.times.Check, func(ctx context.Context) (err error) {
		length, err = u.v.store.Length(ctx, u.c.Object)
		return err
	})
	shape := format.Shape{Format: u.c.Format, Content: u.c.Content, Size: u.c.Size, Chunk: u.c.Chunk}
	switch {
	case err == nil && length == shape.Length():
		return nil
	case said != nil:
		return said
	case err != nil:
		return err
	}
	return errors.New("drive: the bucket's object is not of the length sent")
}

// settle finishes the object and commits it. It renews first: a sender the
// core has ended makes no object.
func (u *sender) settle(up storage.Upload, wrapped []byte) (File, Status, error) {
	if up != nil {
		err := u.alive()
		if err == nil {
			err = u.renew()
		}
		if err == nil {
			err = u.landed(u.call(u.s.times.Finish, up.Finish))
		}
		if err != nil {
			if cause := context.Cause(u.ctx); cause != nil {
				err = cause
			}
			u.s.giveUp(u, up)
			return File{}, "", err
		}
	}
	// A commit that got no answer may have been made: it is said again with
	// the same attempt, which gives the same answer, and nothing is removed
	// on a guess.
	for {
		f, st, err := u.s.core.Commit(u.ctx, CommitAsk{AttemptAsk: u.word(), Key: wrapped, KeyGen: u.v.KeyGen})
		switch {
		case err == nil && st == Stopped:
			u.s.giveUp(u, up) // the content is dead: its object is owed a delete
			return File{}, st, nil
		case err == nil && st != Unavailable:
			return f, st, nil
		}
		select {
		case <-u.ctx.Done():
			return File{}, "", errUnsure
		case <-time.After(u.s.times.Renew / 15):
		}
	}
}

// errUnsure is a commit no answer came for: the file may be there.
var errUnsure = errors.New("drive: the commit was not answered")

// giveUp ends an upload that failed: its parts and its object are removed
// from the bucket, and the core is told. What can't be done here is done by
// the lease's end and the sweep. It has a time of its own, for the upload's
// is over.
func (s *Server) giveUp(u *sender, up storage.Upload) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), s.times.Check)
	defer cancel()
	if up != nil {
		_ = up.Abort(ctx)
	}
	if u.v != nil {
		_ = u.v.store.Remove(ctx, u.c.Object)
	}
	_, _ = s.core.Abort(ctx, u.word())
}

// failed answers an upload that made no file, or may have.
func (s *Server) failed(w http.ResponseWriter, u *sender, err error) {
	switch {
	case errors.Is(err, errGone):
		return // nobody to tell
	case errors.Is(err, format.ErrSize):
		refuse(w, http.StatusBadRequest, "drive.bad_size", "the body is not the size that was asked for")
	case errors.Is(err, errOver):
		refused(w, Stopped, nil)
	case errors.Is(err, errLease), errors.Is(err, errTime):
		refuse(w, http.StatusRequestTimeout, "drive.stalled", "the upload stopped moving, or took too long: begin it again")
	case errors.Is(err, errUnsure):
		refuse(w, http.StatusServiceUnavailable, "drive.unsure", "the file may have been kept: look in its folder before sending it again")
	default:
		s.log.Error("drive: an upload failed", "content", u.c.Content, "err", err)
		refuse(w, http.StatusServiceUnavailable, "drive.failed", "the file could not be kept; try again")
	}
}
