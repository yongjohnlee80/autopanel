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
// read, what is left (the last part, the finish, the object's length, the
// commit) no longer hangs on the browser's request: the gate
// ends a request in which nothing moves long before a large finish may be
// done. A browser that is gone by then finds the file in its list.
//
// Every call to the bucket ends with the lease, and none is begun after it.

var (
	errLease = errors.New("drive: the upload's lease is over")
	errOver  = errors.New("drive: the core ended the upload")
	errGone  = errors.New("drive: the browser is gone")
	errTime  = errors.New("drive: the upload took too long")

	// Of an upload that did not say its size.
	errFull     = errors.New("drive: there is no room for the rest")
	errTooLarge = errors.New("drive: it is more than a file may be")
)

// sender is one upload under way.
type sender struct {
	s     *Server
	v     *vault
	c     Claimed
	put   *putting        // of an upload to a path; nil for the page's
	ctx   context.Context // ends with the lease, the upload's time, the core's word or the process
	end   context.CancelCauseFunc
	moved atomic.Bool  // a byte came since the last renewal
	calls atomic.Int32 // the calls to the bucket that are out, each with a time of its own

	asking     sync.Mutex // one renewal at a time
	committing bool       // with asking held: the commit is asked for, and nothing is renewed any more

	mu    sync.Mutex
	until time.Time   // the lease's end, as the sender takes it: it only moves on
	over  bool        // it came, and nothing brings it back
	timer *time.Timer // looks at the lease then
}

func (u *sender) word() AttemptAsk { return AttemptAsk{Content: u.c.Content, Attempt: u.c.Attempt} }

// standing reports whether the lease still stands, with mu held. One that is
// over stays over, whatever comes after: the core may have ended the upload
// since, and a sender that was late can't know.
func (u *sender) standing() bool {
	if !u.over && !u.until.IsZero() && !time.Now().Before(u.until) {
		u.over = true
	}
	return !u.over
}

// leased takes a renewal that was sent at a time, and accepted. It answers
// false, and takes nothing, once the lease it would renew is over.
func (u *sender) leased(sent time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.standing() {
		return false
	}
	if until := sent.Add(u.s.times.Lease - u.s.times.Margin); until.After(u.until) {
		u.until = until
	}
	if u.timer == nil {
		u.timer = time.AfterFunc(time.Until(u.until), u.expire)
	}
	return true
}

// expire ends the upload when its lease is over, and otherwise looks again
// when it will be: the lease may have moved on since the timer was set.
func (u *sender) expire() {
	u.mu.Lock()
	stands := u.standing()
	if stands {
		u.timer.Reset(time.Until(u.until))
	}
	u.mu.Unlock()
	if !stands {
		u.end(errLease)
	}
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
	if !u.standing() {
		return errLease
	}
	return nil
}

// renew says one renewal, and answers whether the core accepted it. An error
// is why the upload must stop: the core refused it, or the lease was over
// before it was asked or before it was answered. The upload is ended here, with
// asking held, so that a commit that waits for its turn finds it ended. A core
// that can't answer accepts nothing, extends nothing and ends nothing: the
// lease does.
func (u *sender) renew() (accepted bool, err error) {
	u.asking.Lock()
	defer u.asking.Unlock()
	defer func() {
		if err != nil {
			u.end(err)
		}
	}()
	if err := u.alive(); err != nil { // the wait for its turn may have been long
		return false, err
	}
	if u.committing {
		return false, nil
	}
	sent := time.Now()
	_, st, failed := u.s.core.Renew(u.ctx, u.word())
	switch {
	case failed != nil, st == Unavailable:
		return false, nil
	case st != OK:
		return false, errOver
	case !u.leased(sent):
		return false, errLease
	}
	return true, nil
}

// confirm renews until the core has accepted one, or the lease is over. The
// bucket is told to make an object only after it: a sender the core has
// ended, or that can't learn whether it has, makes none.
func (u *sender) confirm() error {
	for {
		accepted, err := u.renew()
		if err != nil || accepted {
			return err
		}
		if err := u.wait(); err != nil {
			return err
		}
	}
}

// wait stands for a moment between two tries of the core.
func (u *sender) wait() error {
	select {
	case <-u.ctx.Done():
		return context.Cause(u.ctx)
	case <-time.After(u.s.times.Renew / 15):
		return nil
	}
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
		if _, err := u.renew(); err != nil {
			return
		}
	}
}

// call makes one call to the bucket, inside the lease and a time of its own.
// The lease is looked at here, and again by Reach as each request of the call
// leaves, a second try of the client's among them.
func (u *sender) call(most time.Duration, do func(ctx context.Context) error) error {
	if err := u.alive(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(While(u.ctx, u.alive), most)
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
	s.receive(w, r, &sender{s: s, c: c}, sent)
}

// receive takes the body of an upload whose content u holds since the time
// given, and answers for it.
func (s *Server) receive(w http.ResponseWriter, r *http.Request, u *sender, sent time.Time) {
	c := u.c
	open := u.put != nil && u.put.open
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

	// A browser that goes ends the read of its body, and so the upload, but
	// only while there is body to read. An upload that ends lets go of a read
	// that waits for the browser.
	reads := http.NewResponseController(w)
	unblock := context.AfterFunc(ctx, func() { _ = reads.SetReadDeadline(time.Now()) })

	u.v = s.vaultOf(ctx, c.Generation)
	if u.v == nil || (!open && r.ContentLength >= 0 && r.ContentLength != c.Size) {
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
	if !unblock() {
		// The connection's reads were ended, for good: another request on it
		// would be taken for one whose browser had gone.
		w.Header().Set("Connection", "close")
	}
	if err != nil {
		switch cause := context.Cause(ctx); {
		case cause != nil:
			err = cause
		case r.Context().Err() != nil:
			err = errGone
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
		case o.st != OK && u.put != nil:
			if o.st == Taken {
				o.st = InTheWay // a folder that came meanwhile
			}
			refusedChange(w, o.st, nil)
		case o.st != OK:
			refused(w, o.st, nil)
		case u.put != nil:
			w.Header().Set("ETag", markOf(c.Content))
			if o.file.Made {
				w.WriteHeader(http.StatusCreated)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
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
	open := u.put != nil && u.put.open
	var seal *format.Writer
	if open {
		seal, err = format.NewOpen(u.v.Key, shape)
	} else {
		seal, wrapped, err = format.New(u.v.Key, shape)
	}
	if err != nil {
		return nil, nil, err
	}
	// next is the next part, with room for it. After the last, the size of a
	// content that did not say it is known, and its key.
	next := func(b []byte) ([]byte, error) {
		b, err := seal.Part(b, body)
		if err != nil || !open {
			return b, err
		}
		if err := u.grow(seal.Size()); err != nil {
			return nil, err
		}
		if seal.Done() {
			u.c.Size = seal.Size()
			wrapped, err = seal.Wrap()
		}
		return b, err
	}
	part, err := next(nil)
	if err != nil {
		return nil, nil, err
	}
	if seal.Done() {
		if err := u.confirm(); err != nil {
			return nil, nil, err
		}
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
		part, err = next(part[:0])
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
		err := u.confirm()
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
	// No renewal beside the commit: one that comes to the core after it finds the
	// content whole, and its "stopped" would be taken for the upload's end while
	// the commit's own answer is on its way. One that is out is waited for.
	u.asking.Lock()
	u.committing = true
	u.asking.Unlock()
	if err := u.alive(); err != nil {
		u.s.giveUp(u, up) // ended before a commit was asked for: it is known not to be made
		return File{}, "", err
	}
	// A commit that got no answer may have been made: it is said again with
	// the same attempt, which gives the same answer, and nothing is removed
	// on a guess.
	ask := CommitAsk{AttemptAsk: u.word(), Key: wrapped, KeyGen: u.v.KeyGen}
	if u.put != nil {
		ask.At = &PutEnd{Path: u.put.path, If: u.put.when, Size: u.c.Size}
	}
	for {
		f, st, err := u.s.core.Commit(u.ctx, ask)
		switch {
		case err == nil && st == OK:
			return f, st, nil
		case err == nil && st != Unavailable:
			u.s.giveUp(u, up) // the content is dead: its object is owed a delete
			return File{}, st, nil
		}
		if u.wait() != nil {
			return File{}, "", errUnsure
		}
	}
}

// errUnsure is a commit no answer came for: the file may be there.
var errUnsure = errors.New("drive: the commit was not answered")

// giveUp ends an upload that failed. Its parts are removed at once: no file
// is ever parts. Its object is removed only once the core has said that the
// content is dead, for an object may be a file's by then; without that word
// it is left to the lease's end and the sweep. This has a time of its own,
// for the upload's is over.
func (s *Server) giveUp(u *sender, up storage.Upload) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), s.times.Check)
	defer cancel()
	if up != nil {
		_ = up.Abort(ctx)
	}
	if st, err := s.core.Abort(ctx, u.word()); err == nil && st == OK && u.v != nil {
		_ = u.v.store.Remove(ctx, u.c.Object)
	}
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
	case errors.Is(err, errFull):
		refusedChange(w, Full, nil)
	case errors.Is(err, errTooLarge):
		refusedChange(w, TooLarge, nil)
	case errors.Is(err, errLease), errors.Is(err, errTime):
		refuse(w, http.StatusRequestTimeout, "drive.stalled", "the upload stopped moving, or took too long: begin it again")
	case errors.Is(err, errUnsure):
		refuse(w, http.StatusServiceUnavailable, "drive.unsure", "the file may have been kept: look in its folder before sending it again")
	default:
		s.log.Error("drive: an upload failed", "content", u.c.Content, "err", err)
		refuse(w, http.StatusServiceUnavailable, "drive.failed", "the file could not be kept; try again")
	}
}
