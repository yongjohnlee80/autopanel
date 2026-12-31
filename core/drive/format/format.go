// Package format is how a content's bytes are encrypted: format 1.
//
// A content has a key of its own, wrapped by the drive's key. Its plaintext
// is cut into chunks, each sealed with AES-256-GCM under that key, and the
// object in the bucket is the sealed chunks one after another. A chunk
// carries its place: which content, which chunk, and whether it is the last.
// So a bucket can give nothing but the bytes that were written, in their
// order and to their end, without the read failing.
//
//	content key  K = 32 random bytes, a new one for every content
//	wrapped key    = nonce | AES-256-GCM(drive key, nonce = 12 random bytes,
//	                   aad = "autopanel-drive-key" | uint32(format) | uint64(content) | uint64(size) | uint32(C)) over K
//	chunk i        = AES-256-GCM(K, nonce = uint32(0) | uint64(i),
//	                   aad = "APD" | uint8(format) | uint64(content) | uint64(i) | uint8(last: 1 or 0)) over plaintext[i*C : (i+1)*C]
//	object         = chunk 0 | chunk 1 | ... each C+16 bytes but the last
//	n (chunks)     = 1 when size is 0, else ceil(size / C)
//	object's bytes = size + 16*n
//
// Every integer is big-endian and of the width written. Nothing of this may
// change: an object written today is read by every later build. A change is
// a new format with a new number, and this one stays.
//
// The package uses the standard library alone and knows no bucket, no store
// and no member.
//
// Decision: docs/decisions/drive.md#how-a-content-is-encrypted
package format

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

const (
	// Version is the format this package writes and the only one it reads.
	Version = 1
	// Chunk is the plaintext a chunk of a new content holds, and the most a
	// chunk of any content may: a reader never holds more than one.
	Chunk = 4 << 20
	// Tag is what sealing adds to a chunk.
	Tag = 16
	// KeySize is the length of a drive key and of a content's key.
	KeySize = 32
	// Wrapped is the length of a content's key as it is kept: a 12-byte
	// nonce, the key and a tag.
	Wrapped = nonceSize + KeySize + Tag
	// ChunksAPart is how many chunks one part of an upload holds. Two, so
	// that a part is above the 5 MiB a bucket asks of every part but the
	// last, and a chunk never lies across two parts.
	ChunksAPart = 2

	nonceSize = 12
	keyLabel  = "autopanel-drive-key"
	chunkTag  = "APD"
	// maxSize is the largest content the package takes: far above any file,
	// and small enough that no sum of this package overflows.
	maxSize = 1 << 56
)

var (
	// ErrShape: the content is not one this package can read or write: its
	// format is unknown, or its size or chunk size is not possible.
	ErrShape = errors.New("drive format: not a content of a format known here")
	// ErrKey: the wrapped key does not open. It was wrapped by another drive
	// key, for another content, or it is not what was stored.
	ErrKey = errors.New("drive format: the content's key does not open")
	// ErrDamaged: the object is not what was written: a chunk fails its
	// check, or the object ends too soon or goes on too long.
	ErrDamaged = errors.New("drive format: the object is not what was written")
	// ErrSize: the plaintext given to write is shorter or longer than the
	// size the content was begun with.
	ErrSize = errors.New("drive format: the body is not of the size the content was begun with")
	// ErrRange: the bytes asked for are not bytes of the content.
	ErrRange = errors.New("drive format: no such bytes in the content")
)

// A Shape is what a content's row says of its bytes: enough to find every
// chunk and to know what each must be. All four are bound into the wrapped
// key, so a row that was changed opens nothing.
type Shape struct {
	Format  int
	Content int64 // the content's number
	Size    int64 // plaintext bytes
	Chunk   int   // plaintext bytes a chunk
}

func (s Shape) check() error {
	if s.Format != Version || s.Content <= 0 || s.Size < 0 || s.Size > maxSize || s.Chunk <= 0 || s.Chunk > Chunk {
		return ErrShape
	}
	return nil
}

// Chunks is how many chunks the content has: an empty one has one, of no
// bytes.
func (s Shape) Chunks() int64 {
	n := s.Size / int64(s.Chunk)
	if n == 0 || s.Size%int64(s.Chunk) != 0 {
		n++
	}
	return n
}

// Length is how many bytes the content's object has.
func (s Shape) Length() int64 { return s.Size + Tag*s.Chunks() }

// Part is how many bytes every part of the content's upload has but the
// last.
func (s Shape) Part() int { return ChunksAPart * (s.Chunk + Tag) }

// plain is how many plaintext bytes chunk i holds.
func (s Shape) plain(i int64) int {
	if i < s.Chunks()-1 {
		return s.Chunk
	}
	return int(s.Size - i*int64(s.Chunk))
}

// span is where in the content's object chunks first to last lie: the
// object's bytes from at up to end.
func (s Shape) span(first, last int64) (at, end int64) {
	sealed := int64(s.Chunk + Tag)
	return first * sealed, last*sealed + int64(s.plain(last)) + Tag
}

// cover is the first and the last chunk that hold the plaintext bytes from
// up to to (not included). The whole of an empty content is from 0 to 0.
func (s Shape) cover(from, to int64) (first, last int64, err error) {
	switch {
	case s.Size == 0 && from == 0 && to == 0:
		return 0, 0, nil
	case from < 0 || from >= to || to > s.Size:
		return 0, 0, ErrRange
	}
	return from / int64(s.Chunk), (to - 1) / int64(s.Chunk), nil
}

// sealer is a content's key, ready to seal or open its chunks.
type sealer struct {
	shape Shape
	aead  cipher.AEAD
}

func newSealer(s Shape, key []byte) (sealer, error) {
	aead, err := gcm(key)
	return sealer{shape: s, aead: aead}, err
}

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, ErrKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// nonce is chunk i's: its number. A key seals one content, each chunk once,
// so no nonce is used twice under one key.
func nonce(i int64) []byte {
	var n [nonceSize]byte
	binary.BigEndian.PutUint64(n[4:], uint64(i))
	return n[:]
}

// aad is what chunk i is bound to: the format, the content, its place, and
// whether it is the last.
func (k sealer) aad(i int64, last bool) []byte {
	a := make([]byte, 0, len(chunkTag)+1+8+8+1)
	a = append(a, chunkTag...)
	a = append(a, byte(k.shape.Format))
	a = binary.BigEndian.AppendUint64(a, uint64(k.shape.Content))
	a = binary.BigEndian.AppendUint64(a, uint64(i))
	if last {
		return append(a, 1)
	}
	return append(a, 0)
}

// keyAAD is what a wrapped key is bound to: the content's shape.
func keyAAD(s Shape) []byte {
	a := make([]byte, 0, len(keyLabel)+4+8+8+4)
	a = append(a, keyLabel...)
	a = binary.BigEndian.AppendUint32(a, uint32(s.Format))
	a = binary.BigEndian.AppendUint64(a, uint64(s.Content))
	a = binary.BigEndian.AppendUint64(a, uint64(s.Size))
	return binary.BigEndian.AppendUint32(a, uint32(s.Chunk))
}

// A Writer seals one content, chunk after chunk, each once. It goes forward
// only, and after any failure it seals nothing more: no chunk's number is
// ever used for two plaintexts.
type Writer struct {
	key  sealer
	next int64 // the chunk to seal next
	err  error // why it stopped

	open *opened // of a content whose size is not known yet; nil for one whose is
}

// opened is what a Writer holds until it knows the content's size.
type opened struct {
	driveKey, key []byte
	ahead         []byte // the byte read past the last chunk, which says that it was not the last
	ended         bool
}

// New makes a key for the content and wraps it with the drive's key. The
// wrapped key is what the store keeps; the Writer seals the content's bytes.
func New(driveKey []byte, s Shape) (w *Writer, wrapped []byte, err error) {
	if err := s.check(); err != nil {
		return nil, nil, err
	}
	wrap, err := gcm(driveKey)
	if err != nil {
		return nil, nil, err
	}
	key := newKey()
	k, err := newSealer(s, key)
	if err != nil {
		return nil, nil, err
	}
	return &Writer{key: k}, wrapKey(wrap, key, s), nil
}

// newKey is a content's key. crypto/rand.Read never fails: it ends the process
// when the system gives no random bytes.
func newKey() []byte {
	key := make([]byte, KeySize)
	_, _ = rand.Read(key)
	return key
}

func wrapKey(wrap cipher.AEAD, key []byte, s Shape) []byte {
	wrapped := make([]byte, nonceSize, Wrapped)
	_, _ = rand.Read(wrapped)
	return wrap.Seal(wrapped, wrapped[:nonceSize], key, keyAAD(s))
}

// NewOpen is New for a content whose size is known when its bytes end: s.Size
// is not read. What it writes is the same format: a chunk says only whether it
// is the last, which one byte read ahead tells, and the size is bound into the
// wrapped key, which Wrap makes at the end.
func NewOpen(driveKey []byte, s Shape) (*Writer, error) {
	s.Size = 0
	if err := s.check(); err != nil {
		return nil, err
	}
	if _, err := gcm(driveKey); err != nil {
		return nil, err
	}
	key := newKey()
	k, err := newSealer(s, key)
	if err != nil {
		return nil, err
	}
	return &Writer{key: k, open: &opened{driveKey: slices.Clone(driveKey), key: key}}, nil
}

// Size is the plaintext sealed so far of a content begun with NewOpen, and the
// size any other was begun with.
func (w *Writer) Size() int64 { return w.key.shape.Size }

// Done reports whether the content is sealed whole.
func (w *Writer) Done() bool {
	if w.open != nil {
		return w.err == nil && w.open.ended
	}
	return w.err == nil && w.next == w.key.shape.Chunks()
}

// Wrap is the wrapped key of a content begun with NewOpen, once it is Done.
func (w *Writer) Wrap() ([]byte, error) {
	if w.open == nil || !w.Done() {
		return nil, ErrShape
	}
	wrap, err := gcm(w.open.driveKey)
	if err != nil {
		return nil, err
	}
	return wrapKey(wrap, w.open.key, w.key.shape), nil
}

// openPart is Part of a content whose size is not known yet.
func (w *Writer) openPart(dst []byte, src io.Reader) ([]byte, error) {
	o := w.open
	if o.ended {
		return nil, io.EOF
	}
	for n := 0; n < ChunksAPart && !o.ended; n++ {
		at, most := len(dst), w.key.shape.Chunk
		dst = append(slices.Grow(dst, most+Tag), o.ahead...)
		got, err := some(src, dst[at+len(o.ahead):at+most])
		if err != nil {
			w.err = err
			return nil, err
		}
		dst = dst[:at+len(o.ahead)+got]
		if len(dst)-at < most {
			o.ahead, o.ended = nil, true
		} else {
			var one [1]byte
			if got, err = some(src, one[:]); err != nil {
				w.err = err
				return nil, err
			}
			o.ahead, o.ended = one[:got], got == 0
		}
		if w.key.shape.Size += int64(len(dst) - at); w.key.shape.Size > maxSize {
			w.err = ErrShape
			return nil, w.err
		}
		dst = w.key.aead.Seal(dst[:at], nonce(w.next), dst[at:], w.key.aad(w.next, o.ended))
		w.next++
	}
	return dst, nil
}

// Part reads the next part's plaintext from src, seals it and appends it to
// dst: the bytes to send to the bucket as they are, and to send again
// unchanged when the bucket did not take them. A part is two chunks; the
// last part is what is left. When the content is sealed whole, Part answers
// io.EOF.
//
// The plaintext is read into dst and sealed where it lies, so a Writer holds
// one part and no more.
//
// ErrSize: src ended before the content's size, or goes on after it. The
// second is known once the last chunk is read, so the last part is not
// answered when src gives one byte more.
func (w *Writer) Part(dst []byte, src io.Reader) ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.open != nil {
		return w.openPart(dst, src)
	}
	s := w.key.shape
	n := s.Chunks()
	if w.next == n {
		return nil, io.EOF
	}
	for range ChunksAPart {
		if w.next == n {
			break
		}
		plain, at := s.plain(w.next), len(dst)
		dst = slices.Grow(dst, plain+Tag)[:at+plain]
		if err := fill(src, dst[at:]); err != nil {
			if errors.Is(err, errEnded) {
				err = ErrSize
			}
			w.err = err
			return nil, err
		}
		dst = w.key.aead.Seal(dst[:at], nonce(w.next), dst[at:], w.key.aad(w.next, w.next == n-1))
		w.next++
	}
	if w.next == n {
		if err := ended(src); err != nil {
			if errors.Is(err, errMore) {
				err = ErrSize
			}
			w.err = err
			return nil, err
		}
	}
	return dst, nil
}

// A Reader opens one content's chunks. It keeps nothing between calls.
type Reader struct {
	key sealer
}

// Open unwraps the content's key with the drive's key. ErrKey when it does
// not open: the drive key is another generation's, the row's shape is not
// the one the key was wrapped for, or the wrapped key was changed.
func Open(driveKey []byte, s Shape, wrapped []byte) (*Reader, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	wrap, err := gcm(driveKey)
	if err != nil {
		return nil, err
	}
	if len(wrapped) != Wrapped {
		return nil, ErrKey
	}
	key, err := wrap.Open(nil, wrapped[:nonceSize], wrapped[nonceSize:], keyAAD(s))
	if err != nil {
		return nil, ErrKey
	}
	k, err := newSealer(s, key)
	if err != nil {
		return nil, err
	}
	return &Reader{key: k}, nil
}

// A Source gives the bytes of a content's object from at up to end (not
// included), and the object's whole length as the bucket has it.
type Source func(at, end int64) (body io.ReadCloser, length int64, err error)

// Copy writes the content's plaintext bytes from up to to (not included) to
// w, and answers how many it wrote. It asks src once, for the chunks that
// cover the range and no other byte.
//
// The reader knows what to expect before it reads: an object of another
// length than the content's is refused before a byte of it is read. Then it
// opens the chunks one at a time, and writes no byte of a chunk before the
// whole chunk passed its check.
//
// ErrDamaged: the object's length is not the content's, a chunk fails, or
// the bytes end before the chunks do. Any other error is src's or w's own,
// and says nothing of what the object holds.
func (r *Reader) Copy(w io.Writer, src Source, from, to int64) (written int64, err error) {
	s := r.key.shape
	first, last, err := s.cover(from, to)
	if err != nil {
		return 0, err
	}
	body, length, err := src(s.span(first, last))
	if err != nil {
		return 0, err
	}
	defer body.Close()
	if length != s.Length() {
		return 0, ErrDamaged
	}
	// One chunk is held at a time. Every chunk but a content's last is of
	// the full size, so a small file's read holds a small buffer.
	most := s.Chunk
	if first == last {
		most = s.plain(first)
	}
	buf := make([]byte, 0, most+Tag)
	for i := first; i <= last; i++ {
		buf = buf[:s.plain(i)+Tag]
		if err := fill(body, buf); err != nil {
			if errors.Is(err, errEnded) {
				err = ErrDamaged
			}
			return written, err
		}
		plain, err := r.key.aead.Open(buf[:0], nonce(i), buf, r.key.aad(i, i == s.Chunks()-1))
		if err != nil {
			return written, ErrDamaged
		}
		lo, hi := int64(0), int64(len(plain))
		if i == first {
			lo = from - first*int64(s.Chunk)
		}
		if i == last {
			hi = to - last*int64(s.Chunk)
		}
		n, err := w.Write(plain[lo:hi])
		written += int64(n)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

var (
	errEnded = errors.New("the source ended before the bytes asked for")
	errMore  = errors.New("the source goes on after its end")
)

// fill reads exactly len(b) bytes of src. errEnded when src ended, cleanly,
// before that. An error of src's own, a broken connection among them, is
// answered as it is: it says nothing of what src holds.
func fill(src io.Reader, b []byte) error {
	for n := 0; n < len(b); {
		m, err := src.Read(b[n:])
		n += m
		switch {
		case n == len(b):
			return nil
		case err == io.EOF:
			return errEnded
		case err != nil:
			return err
		}
	}
	return nil
}

// some reads until b is full or src has ended, and answers how many it read.
func some(src io.Reader, b []byte) (n int, err error) {
	for n < len(b) {
		m, err := src.Read(b[n:])
		n += m
		if err == io.EOF {
			return n, nil
		}
		if err != nil && n < len(b) {
			return n, err
		}
	}
	return n, nil
}

// ended answers nil when src has no byte left, and errMore when it has one.
func ended(src io.Reader) error {
	var one [1]byte
	for {
		n, err := src.Read(one[:])
		switch {
		case n > 0:
			return errMore
		case err == io.EOF:
			return nil
		case err != nil:
			return err
		}
	}
}
