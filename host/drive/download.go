package drive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// A DOWNLOAD — one content, to its end. The core is asked before the first
// byte and again while the bytes move: a right that ends, a content that is
// replaced and a core that does not answer each end the response. No byte of
// a chunk is sent before the whole chunk passed its check.
//
// A file is sent to be saved, never to be shown: a member can upload any
// bytes and share them, and this is the address members sign in at.

// piece is how much is written to the browser at once: each write must be
// taken within the stall's time, so a slow browser that takes some is not one
// that takes none.
const piece = 32 << 10

func (s *Server) download(w http.ResponseWriter, r *http.Request, file int64) {
	ask := ReadAsk{Request: request(r), File: file}
	src, st, err := s.core.Read(r.Context(), ask)
	if err != nil || st != OK {
		refused(w, st, err)
		return
	}
	w.Header().Set("Content-Disposition", disposition(src.Name))
	s.send(w, r, src, func(ctx context.Context) bool {
		again := ask
		again.Content = src.Content
		_, st, err := s.core.Read(ctx, again)
		return err == nil && st == OK
	})
}

// send answers with a content, whole or one range of it. may is asked again
// while the bytes move, and the first no ends the response.
func (s *Server) send(w http.ResponseWriter, r *http.Request, src Source, may func(ctx context.Context) bool) {
	if !s.down.take(src.Member) {
		busy(w)
		return
	}
	defer s.down.give(src.Member)
	v := s.vaultOf(r.Context(), src.Generation)
	if v == nil {
		refused(w, Unavailable, nil)
		return
	}
	if src.KeyGen != v.KeyGen {
		s.log.Error("drive: a content's key is wrapped by a key this process was not given", "content", src.Content, "generation", src.KeyGen)
		refused(w, Unavailable, nil)
		return
	}
	open, err := format.Open(v.Key, format.Shape{Format: src.Format, Content: src.Content, Size: src.Size, Chunk: src.Chunk}, src.Key)
	if err != nil {
		s.log.Error("drive: a content's key does not open", "content", src.Content, "err", err)
		damaged(w)
		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	// The content's own mark: a browser that goes on with a download names
	// it, and gets the whole file when the content is another one now.
	mark := markOf(src.Content)
	h.Set("ETag", mark)
	from, to, status := int64(0), src.Size, http.StatusOK
	if want := r.Header.Get("Range"); want != "" && (r.Header.Get("If-Range") == "" || r.Header.Get("If-Range") == mark) {
		switch f, t, ok, any := span(want, src.Size); {
		case ok:
			from, to, status = f, t, http.StatusPartialContent
			h.Set("Content-Range", "bytes "+strconv.FormatInt(from, 10)+"-"+strconv.FormatInt(to-1, 10)+"/"+strconv.FormatInt(src.Size, 10))
		case !any:
			h.Set("Content-Range", "bytes */"+strconv.FormatInt(src.Size, 10))
			refuse(w, http.StatusRequestedRangeNotSatisfiable, "drive.no_range", "the file has no such bytes")
			return
		}
	}
	h.Set("Content-Length", strconv.FormatInt(to-from, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	ctx, end := context.WithCancel(r.Context())
	defer end()
	defer context.AfterFunc(s.base, end)()
	go func() {
		t := time.NewTicker(s.times.Again)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if !may(ctx) {
				end() // no answer is never a yes
				return
			}
		}
	}()
	// A write that waits for the browser ends with the download too.
	out := &sending{w: w, rc: http.NewResponseController(w), status: status, stall: s.times.Stall, ctx: ctx}
	cut := make(chan struct{})
	uncut := context.AfterFunc(ctx, func() {
		defer close(cut)
		_ = out.rc.SetWriteDeadline(time.Now())
	})
	_, err = open.Copy(out, func(at, to int64) (io.ReadCloser, int64, error) {
		// The bucket has the stall's time to answer, and to give each byte.
		slow := time.AfterFunc(s.times.Stall, end)
		body, length, err := v.store.Read(ctx, src.Object, at, to)
		if err != nil {
			slow.Stop()
			return nil, 0, err
		}
		return &watched{ReadCloser: body, slow: slow, stall: s.times.Stall}, length, nil
	}, from, to)
	// That deadline was the file's, and its word is over: what is said from
	// here, a refusal or the last of what passed, has a time of its own.
	if !uncut() {
		<-cut
	}
	_ = out.rc.SetWriteDeadline(time.Now().Add(s.times.Stall))
	switch {
	case err == nil:
		out.begin() // a file of no bytes, checked like any other
		return
	case errors.Is(err, format.ErrDamaged), errors.Is(err, storage.ErrNoObject), errors.Is(err, storage.ErrNoRange):
		s.log.Error("drive: a content is damaged or gone at the bucket", "content", src.Content, "object", src.Object, "err", err)
		if !out.began {
			damaged(w)
			return
		}
	case !out.began:
		if r.Context().Err() == nil {
			s.log.Warn("drive: a download did not begin", "content", src.Content, "err", err)
			refused(w, Unavailable, nil)
		}
		return
	}
	// Bytes were sent: the response is cut short, and the browser sees a
	// transfer that broke, never a file that ends early and looks whole.
	// What was written is sent first: with no byte of an answer a browser may
	// ask again by itself.
	_ = out.rc.Flush()
	panic(http.ErrAbortHandler)
}

// markOf is a content's ETag.
func markOf(content int64) string { return `"` + strconv.FormatInt(content, 10) + `"` }

func damaged(w http.ResponseWriter) {
	refuse(w, http.StatusBadGateway, "drive.damaged", "the file is damaged or gone where it is kept")
}

// sending writes the answer. Its head is sent with the first bytes, so what
// fails before any byte passed its check is still a status.
type sending struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	ctx    context.Context
	status int
	stall  time.Duration
	began  bool
}

func (o *sending) begin() {
	if !o.began {
		o.began = true
		o.w.WriteHeader(o.status)
	}
}

func (o *sending) Write(b []byte) (written int, err error) {
	for len(b) > 0 {
		_ = o.rc.SetWriteDeadline(time.Now().Add(o.stall))
		if err := o.ctx.Err(); err != nil { // after the deadline: whichever came first, the write ends
			return written, err
		}
		o.begin()
		n, err := o.w.Write(b[:min(piece, len(b))])
		written += n
		if err != nil {
			return written, err
		}
		b = b[n:]
	}
	return written, nil
}

// watched is the bucket's answer: a read that gives nothing for the stall's
// time ends the download. The clock stands while the browser takes the bytes.
type watched struct {
	io.ReadCloser
	slow  *time.Timer
	stall time.Duration
}

func (b *watched) Read(p []byte) (int, error) {
	b.slow.Reset(b.stall)
	defer b.slow.Stop()
	return b.ReadCloser.Read(p)
}

func (b *watched) Close() error {
	b.slow.Stop()
	return b.ReadCloser.Close()
}

// span reads a Range header of one range over a file of size bytes: from up
// to to, not included. ok is false for one this does not read (another unit,
// several ranges), which is then not a range at all and the file is sent
// whole; any is false when it is one range that holds none of the file.
func span(header string, size int64) (from, to int64, ok, any bool) {
	set, is := strings.CutPrefix(header, "bytes=")
	first, last, dash := strings.Cut(strings.TrimSpace(set), "-")
	if !is || !dash || strings.Contains(set, ",") {
		return 0, 0, false, true
	}
	number := func(s string) (int64, bool) {
		if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil { // more digits than any file has bytes
			n = 1<<63 - 1
		}
		return n, true
	}
	switch a, isA := number(first); {
	case first == "": // the last n bytes
		n, is := number(last)
		if !is {
			return 0, 0, false, true
		}
		from, to = max(0, size-n), size
		if n == 0 {
			from = size
		}
	case !isA:
		return 0, 0, false, true
	case last == "":
		from, to = a, size
	default:
		b, is := number(last)
		if !is || b < a {
			return 0, 0, false, true
		}
		from, to = a, size
		if b < size-1 {
			to = b + 1
		}
	}
	if from >= size {
		return 0, 0, false, false
	}
	return from, to, true, true
}

// disposition saves the file under its name: the name itself in filename*,
// and for a browser that does not read that, one in which every byte that
// could end the header, name a path or is not printable ASCII is "_".
func disposition(name string) string {
	const hex = "0123456789ABCDEF"
	var plain, coded strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < ' ' || c > '~' || strings.IndexByte(`"\/:;%`, c) >= 0 {
			plain.WriteByte('_')
		} else {
			plain.WriteByte(c)
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			coded.WriteByte(c)
		} else {
			coded.WriteByte('%')
			coded.WriteByte(hex[c>>4])
			coded.WriteByte(hex[c&15])
		}
	}
	return `attachment; filename="` + plain.String() + `"; filename*=UTF-8''` + coded.String()
}
