package drive

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// tryName begins the name of the object a try writes. A content's object is
// 52 letters and digits, so none has a dash.
const tryName = "try-"

// ErrTry is a bucket that did not do what a try asked. What it wraps is the
// bucket's own answer, for the log.
var ErrTry = errors.New("drive: the bucket did not do what was asked")

// Try asks a bucket for each thing the drive needs of it: a small object
// written, measured, read and removed; an upload in parts begun, listed and
// aborted. It leaves nothing it can remove.
func Try(ctx context.Context, s storage.Store) error {
	name, body := tryName+rand.Text(), make([]byte, 64)
	_, _ = rand.Read(body)
	defer func() { // also when ctx is over
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = s.Remove(last, name)
	}()
	failed := func(what string, err error) error { return fmt.Errorf("%w: %s: %w", ErrTry, what, err) }
	wrong := errors.New("another answer than was expected")
	if err := s.Put(ctx, name, body); err != nil {
		return failed("write", err)
	}
	if n, err := s.Length(ctx, name); err != nil {
		return failed("measure", err)
	} else if n != int64(len(body)) {
		return failed("measure", wrong)
	}
	r, n, err := s.Read(ctx, name, 8, 24)
	if err != nil {
		return failed("read", err)
	}
	got, err := io.ReadAll(io.LimitReader(r, 64))
	_ = r.Close()
	if err != nil {
		return failed("read", err)
	}
	if n != int64(len(body)) || !bytes.Equal(got, body[8:24]) {
		return failed("read", wrong)
	}
	if err := s.Remove(ctx, name); err != nil {
		return failed("remove", err)
	}
	if _, err := s.Length(ctx, name); err == nil {
		return failed("remove", wrong)
	} else if !errors.Is(err, storage.ErrNoObject) {
		return failed("remove", err)
	}
	up, err := s.Begin(ctx, name)
	if err != nil {
		return failed("begin an upload", err)
	}
	if _, _, err = s.Unfinished(ctx, ""); err != nil {
		err = failed("list the uploads", err)
	}
	if aerr := up.Abort(ctx); aerr != nil && err == nil {
		err = failed("abort an upload", aerr)
	}
	return err
}
