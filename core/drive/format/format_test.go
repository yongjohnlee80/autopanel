package format_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
)

// What a bucket may hand back, and what a member may send: the format reads
// the bytes that were written, in their order and to their end, and nothing
// else. Most tests use chunks of a few bytes, so that every edge is a few
// bytes away; one writes chunks of the real size.

// small is a chunk size for tests.
const small = 8

func key(seed byte) []byte {
	k := sha256.Sum256([]byte{seed})
	return k[:]
}

// bytesOf are size bytes that depend on seed alone, and that differ from one
// place to the next.
func bytesOf(size int, seed uint64) []byte {
	out := make([]byte, 0, size+sha256.Size)
	var block [sha256.Size]byte
	binary.BigEndian.PutUint64(block[:], seed)
	for len(out) < size {
		block = sha256.Sum256(block[:])
		out = append(out, block[:]...)
	}
	return out[:size]
}

func shape(content, size int64) format.Shape {
	return format.Shape{Format: format.Version, Content: content, Size: size, Chunk: small}
}

// sealed is a content as it is kept: its key in the store, its object in the
// bucket.
type sealed struct {
	shape   format.Shape
	wrapped []byte
	object  []byte
	parts   []int // the length of each part, as it was sent
}

// parts seals src with w, a part at a time, as an upload does.
func parts(w *format.Writer, src io.Reader) (object []byte, lengths []int, err error) {
	for {
		part, err := w.Part(nil, src)
		if err == io.EOF {
			return object, lengths, nil
		}
		if err != nil {
			return object, lengths, err
		}
		object = append(object, part...)
		lengths = append(lengths, len(part))
	}
}

func write(t *testing.T, driveKey []byte, s format.Shape, plain []byte) sealed {
	t.Helper()
	w, wrapped, err := format.New(driveKey, s)
	if err != nil {
		t.Fatalf("New(%+v): %v", s, err)
	}
	object, lengths, err := parts(w, bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("writing %+v: %v", s, err)
	}
	return sealed{shape: s, wrapped: wrapped, object: object, parts: lengths}
}

// errNoRange is what a bucket answers for a range that starts at or past an
// object's end.
var errNoRange = errors.New("the bucket: no such range")

// bucket answers for object as a bucket does: the range asked for, cut at
// the object's end, with the object's length. It notes what it was asked.
type bucket struct {
	object []byte
	asked  [][2]int64
	closed int
}

type closer struct {
	io.Reader
	b *bucket
}

func (c closer) Close() error { c.b.closed++; return nil }

func (b *bucket) read(at, end int64) (io.ReadCloser, int64, error) {
	b.asked = append(b.asked, [2]int64{at, end})
	if at < 0 || at >= end || at >= int64(len(b.object)) {
		return nil, 0, errNoRange
	}
	return closer{bytes.NewReader(b.object[at:min(end, int64(len(b.object)))]), b}, int64(len(b.object)), nil
}

// read reads the plaintext bytes from up to to as a download does: through
// a reader made from the stored key, from a bucket that holds the object.
func read(driveKey []byte, c sealed, from, to int64) ([]byte, error) {
	r, err := format.Open(driveKey, c.shape, c.wrapped)
	if err != nil {
		return nil, err
	}
	b := &bucket{object: c.object}
	var out bytes.Buffer
	n, err := r.Copy(&out, b.read, from, to)
	switch {
	case n != int64(out.Len()):
		return nil, fmt.Errorf("Copy answered %d bytes and wrote %d", n, out.Len())
	case len(b.asked) > 1:
		return nil, fmt.Errorf("the bucket was asked %d times: %v", len(b.asked), b.asked)
	case len(b.asked) != b.closed && !errors.Is(err, errNoRange):
		return nil, fmt.Errorf("the bucket's answer was not closed")
	}
	return out.Bytes(), err
}

func whole(driveKey []byte, c sealed) ([]byte, error) { return read(driveKey, c, 0, c.shape.Size) }

// TestWhatIsWrittenIsRead: a content of every size about a chunk's and a
// part's edges is an object of the length the format says, sent in parts of
// two chunks, and reads back the same. The edges are fixed: an empty file is
// one chunk of no bytes, and a file of exactly k chunks has k, with no empty
// one after.
func TestWhatIsWrittenIsRead(t *testing.T) {
	dk := key(1)
	for _, tc := range []struct {
		size   int64
		chunks int64
		parts  []int
	}{
		{0, 1, []int{16}},
		{1, 1, []int{17}},
		{small - 1, 1, []int{small - 1 + 16}},
		{small, 1, []int{small + 16}},
		{small + 1, 2, []int{small + 16 + 1 + 16}},
		{2 * small, 2, []int{2 * (small + 16)}},
		{2*small + 1, 3, []int{2 * (small + 16), 1 + 16}},
		{4 * small, 4, []int{2 * (small + 16), 2 * (small + 16)}},
		{5*small + 3, 6, []int{2 * (small + 16), 2 * (small + 16), small + 16 + 3 + 16}},
	} {
		t.Run(fmt.Sprintf("%d bytes", tc.size), func(t *testing.T) {
			s := shape(3, tc.size)
			plain := bytesOf(int(tc.size), 1)
			c := write(t, dk, s, plain)
			if s.Chunks() != tc.chunks || s.Length() != tc.size+16*tc.chunks {
				t.Fatalf("Chunks() = %d, Length() = %d; want %d chunks and %d bytes", s.Chunks(), s.Length(), tc.chunks, tc.size+16*tc.chunks)
			}
			if int64(len(c.object)) != s.Length() {
				t.Fatalf("the object has %d bytes; Length() says %d", len(c.object), s.Length())
			}
			if fmt.Sprint(c.parts) != fmt.Sprint(tc.parts) {
				t.Fatalf("sent in parts of %v bytes, want %v", c.parts, tc.parts)
			}
			for i, n := range c.parts[:len(c.parts)-1] {
				if n != s.Part() {
					t.Fatalf("part %d has %d bytes; every part but the last has Part() = %d", i+1, n, s.Part())
				}
			}
			got, err := whole(dk, c)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("read back %d bytes, %v; want the %d written", len(got), err, len(plain))
			}
			if tc.size >= small && bytes.Contains(c.object, plain[:small]) {
				t.Fatal("the object holds plaintext")
			}
		})
	}
}

// TestChunksOfTheRealSize: the size a new content is written with, 4 MiB a
// chunk: two chunks and a half are a part of two and a part of the rest.
func TestChunksOfTheRealSize(t *testing.T) {
	dk := key(1)
	s := format.Shape{Format: format.Version, Content: 9, Size: 2*format.Chunk + format.Chunk/2, Chunk: format.Chunk}
	plain := bytesOf(int(s.Size), 2)
	c := write(t, dk, s, plain)
	if want := []int{2 * (format.Chunk + 16), format.Chunk/2 + 16}; fmt.Sprint(c.parts) != fmt.Sprint(want) {
		t.Fatalf("sent in parts of %v bytes, want %v", c.parts, want)
	}
	if s.Part() != 8<<20+32 {
		t.Fatalf("Part() = %d, want 8 MiB and 32 bytes", s.Part())
	}
	got, err := whole(dk, c)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("read back %d bytes, %v", len(got), err)
	}
	// A span across the two parts' edge.
	from, to := int64(2*format.Chunk-5), int64(2*format.Chunk+5)
	if got, err := read(dk, c, from, to); err != nil || !bytes.Equal(got, plain[from:to]) {
		t.Fatalf("bytes %d to %d: %x, %v", from, to, got, err)
	}
}

// TestARangeIsTheSameBytes: every span of a content of three chunks and a
// part of one is the same span of what was written, read from the bytes the
// format asked the bucket for and no others.
func TestARangeIsTheSameBytes(t *testing.T) {
	dk := key(1)
	const size = 3*small + 3
	plain := bytesOf(size, 3)
	c := write(t, dk, shape(4, size), plain)
	for from := int64(0); from < size; from++ {
		for to := from + 1; to <= size; to++ {
			got, err := read(dk, c, from, to)
			if err != nil || !bytes.Equal(got, plain[from:to]) {
				t.Fatalf("bytes %d to %d: %x, %v; want %x", from, to, got, err, plain[from:to])
			}
		}
	}
}

// TestAChunkIsFoundByArithmetic: a read asks the bucket once, for the
// chunks that cover its bytes and no other byte, and the bytes asked for
// start and end at a chunk's edge.
func TestAChunkIsFoundByArithmetic(t *testing.T) {
	const sealedChunk = small + 16
	dk := key(1)
	s := shape(4, 3*small+3) // chunks of 8, 8, 8 and 3 bytes: an object of 91
	plain := bytesOf(int(s.Size), 3)
	c := write(t, dk, s, plain)
	r, err := format.Open(dk, s, c.wrapped)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		from, to int64
		at, end  int64
	}{
		{0, 1, 0, sealedChunk},
		{0, small, 0, sealedChunk},
		{small - 1, small + 1, 0, 2 * sealedChunk},
		{small, 2 * small, sealedChunk, 2 * sealedChunk},
		{2*small + 7, 2*small + 8, 2 * sealedChunk, 3 * sealedChunk},
		{3 * small, 3*small + 1, 3 * sealedChunk, 3*sealedChunk + 3 + 16},
		{0, 3*small + 3, 0, 3*sealedChunk + 3 + 16},
	} {
		b := &bucket{object: c.object}
		var out bytes.Buffer
		if _, err := r.Copy(&out, b.read, tc.from, tc.to); err != nil || !bytes.Equal(out.Bytes(), plain[tc.from:tc.to]) {
			t.Errorf("bytes %d to %d: %x, %v", tc.from, tc.to, out.Bytes(), err)
		}
		if len(b.asked) != 1 || b.asked[0] != [2]int64{tc.at, tc.end} {
			t.Errorf("bytes %d to %d asked the bucket for %v; want once, %d to %d", tc.from, tc.to, b.asked, tc.at, tc.end)
		}
	}
	for _, bad := range [][2]int64{{-1, 1}, {0, 0}, {3, 3}, {5, 4}, {0, s.Size + 1}, {s.Size, s.Size + 1}} {
		b := &bucket{object: c.object}
		n, err := r.Copy(io.Discard, b.read, bad[0], bad[1])
		if !errors.Is(err, format.ErrRange) || n != 0 || len(b.asked) != 0 {
			t.Errorf("bytes %d to %d: %d, %v, the bucket asked %v; want ErrRange and nothing asked", bad[0], bad[1], n, err, b.asked)
		}
	}
	// The whole of an empty content is its one chunk; no byte of it is a
	// range.
	empty := write(t, dk, shape(4, 0), nil)
	r, err = format.Open(dk, empty.shape, empty.wrapped)
	if err != nil {
		t.Fatal(err)
	}
	b := &bucket{object: empty.object}
	if n, err := r.Copy(io.Discard, b.read, 0, 0); err != nil || n != 0 || len(b.asked) != 1 || b.asked[0] != [2]int64{0, 16} {
		t.Errorf("the whole of an empty content: %d, %v, asked %v; want its 16 bytes asked", n, err, b.asked)
	}
	if _, err := r.Copy(io.Discard, b.read, 0, 1); !errors.Is(err, format.ErrRange) {
		t.Errorf("a byte of an empty content: %v, want ErrRange", err)
	}
}

// TestAnObjectThatIsNotWhatWasWritten: whatever a bucket does to an object,
// the read fails: a chunk swapped with another of the same content, put in
// from another content, cut, repeated or dropped, a bit changed, and an
// object a byte longer or shorter. Each case is first shown to change the
// object: a case that changed nothing would pass for the wrong reason.
func TestAnObjectThatIsNotWhatWasWritten(t *testing.T) {
	dk := key(1)
	const (
		size        = 3*small + 3 // chunks of 8, 8, 8 and 3
		sealedChunk = small + 16
	)
	plain := bytesOf(size, 4)
	c := write(t, dk, shape(5, size), plain)
	other := write(t, dk, shape(6, size), plain) // the same bytes, another content
	chunk := func(o []byte, i int) []byte { return o[i*sealedChunk : min((i+1)*sealedChunk, len(o))] }
	join := func(chunks ...[]byte) []byte { return bytes.Join(chunks, nil) }
	o := c.object
	for _, tc := range []struct {
		name   string
		object []byte
	}{
		{"two chunks of it swapped", join(chunk(o, 1), chunk(o, 0), chunk(o, 2), chunk(o, 3))},
		{"a chunk of another content in its place", join(chunk(o, 0), chunk(other.object, 1), chunk(o, 2), chunk(o, 3))},
		{"the last chunk of another content", join(chunk(o, 0), chunk(o, 1), chunk(o, 2), chunk(other.object, 3))},
		{"a chunk cut short", join(chunk(o, 0), chunk(o, 1)[:sealedChunk-1], chunk(o, 2), chunk(o, 3))},
		{"a chunk left out", join(chunk(o, 0), chunk(o, 2), chunk(o, 3))},
		{"a chunk twice, in the next one's place", join(chunk(o, 0), chunk(o, 1), chunk(o, 1), chunk(o, 3))},
		{"a chunk twice, the rest after it", join(chunk(o, 0), chunk(o, 1), chunk(o, 1), chunk(o, 2), chunk(o, 3))},
		{"the last chunk dropped", join(chunk(o, 0), chunk(o, 1), chunk(o, 2))},
		{"the last chunk twice", join(o, chunk(o, 3))},
		{"one byte longer", append(bytes.Clone(o), 0)},
		{"one byte shorter", o[:len(o)-1]},
		{"a bit of a chunk's bytes", flip(o, sealedChunk+2)},
		{"a bit of a chunk's tag", flip(o, 2*sealedChunk-1)},
		{"a bit of the last tag", flip(o, len(o)-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if bytes.Equal(tc.object, o) {
				t.Fatal("the case changes nothing")
			}
			got, err := whole(dk, sealed{shape: c.shape, wrapped: c.wrapped, object: tc.object})
			if !errors.Is(err, format.ErrDamaged) {
				t.Fatalf("read %d bytes, %v; want ErrDamaged", len(got), err)
			}
			if !bytes.HasPrefix(plain, got) || len(got)%small != 0 {
				t.Fatalf("it wrote %x, which is not whole chunks of what was written", got)
			}
			if len(tc.object) != len(o) && len(got) != 0 {
				t.Fatalf("an object of another length: %x was written before it was refused", got)
			}
		})
	}
	// The control: the object as it was written reads.
	if got, err := whole(dk, c); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the object as written: %v", err)
	}
	// An object of no bytes has no range to give: the bucket's refusal is
	// answered as it is.
	if _, err := whole(dk, sealed{shape: c.shape, wrapped: c.wrapped}); !errors.Is(err, errNoRange) {
		t.Fatalf("an object of no bytes: %v, want the bucket's own refusal", err)
	}
}

// TestABucketThatSaysTheRightLength: the length is the bucket's word, and
// the chunks are still checked to their end. A body that ends before the
// chunks do is damage; one that goes on after them is not read.
func TestABucketThatSaysTheRightLength(t *testing.T) {
	dk := key(1)
	const size = 3*small + 3
	plain := bytesOf(size, 4)
	c := write(t, dk, shape(5, size), plain)
	r, err := format.Open(dk, c.shape, c.wrapped)
	if err != nil {
		t.Fatal(err)
	}
	lying := func(body []byte) format.Source {
		return func(at, end int64) (io.ReadCloser, int64, error) {
			return io.NopCloser(bytes.NewReader(body)), c.shape.Length(), nil
		}
	}
	var out bytes.Buffer
	if _, err := r.Copy(&out, lying(c.object[:len(c.object)-1]), 0, size); !errors.Is(err, format.ErrDamaged) || !bytes.Equal(out.Bytes(), plain[:3*small]) {
		t.Errorf("a body a byte short: wrote %x, %v; want the whole chunks before it and ErrDamaged", out.Bytes(), err)
	}
	out.Reset()
	if _, err := r.Copy(&out, lying(c.object[:2*(small+16)]), 0, size); !errors.Is(err, format.ErrDamaged) || !bytes.Equal(out.Bytes(), plain[:2*small]) {
		t.Errorf("a body that ends between two chunks: wrote %x, %v", out.Bytes(), err)
	}
	out.Reset()
	if _, err := r.Copy(&out, lying(append(bytes.Clone(c.object), 1, 2, 3)), 0, size); err != nil || !bytes.Equal(out.Bytes(), plain) {
		t.Errorf("a body that goes on: wrote %x, %v; want the content and no more", out.Bytes(), err)
	}
}

func flip(o []byte, at int) []byte {
	out := bytes.Clone(o)
	out[at] ^= 0x10
	return out
}

// TestNoByteOfAChunkBeforeItIsChecked: a read that meets a damaged chunk
// has written the chunks before it, whole, and no byte of that one.
func TestNoByteOfAChunkBeforeItIsChecked(t *testing.T) {
	dk := key(1)
	const size = 3 * small
	plain := bytesOf(size, 5)
	c := write(t, dk, shape(5, size), plain)
	c.object = flip(c.object, (small+16)+small+15) // the last byte of the second chunk's tag
	got, err := whole(dk, c)
	if !errors.Is(err, format.ErrDamaged) || !bytes.Equal(got, plain[:small]) {
		t.Fatalf("wrote %x, %v; want the first chunk alone and ErrDamaged", got, err)
	}
	// A span that lies in the chunks before it reads: a ranged read says
	// nothing of the rest of the object.
	if got, err := read(dk, c, 2, small); err != nil || !bytes.Equal(got, plain[2:small]) {
		t.Fatalf("a span of the first chunk: %x, %v", got, err)
	}
}

// TestAChunkSaysItsPlace: two contents under one key, which New never
// makes, so that the key cannot be what tells their chunks apart. A chunk
// still opens only as the chunk it is, of the content it is, and the last
// only as the last.
func TestAChunkSaysItsPlace(t *testing.T) {
	const sealedChunk = small + 16
	k := key(7)
	plain := bytesOf(3*small, 6)
	seal := func(s format.Shape, plain []byte) []byte {
		t.Helper()
		w, err := format.WriterWithKey(s, k)
		if err != nil {
			t.Fatal(err)
		}
		object, _, err := parts(w, bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		return object
	}
	open := func(s format.Shape, object []byte) ([]byte, error) {
		t.Helper()
		r, err := format.ReaderWithKey(s, k)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_, err = r.Copy(&out, (&bucket{object: object}).read, 0, s.Size)
		return out.Bytes(), err
	}
	three, two := shape(5, 3*small), shape(5, 2*small)
	object := seal(three, plain)
	if got, err := open(three, object); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the control: %v", err)
	}

	// Another content's number, the same key and bytes.
	if got, err := open(shape(6, 3*small), object); !errors.Is(err, format.ErrDamaged) || len(got) != 0 {
		t.Errorf("as another content: %x, %v; want ErrDamaged", got, err)
	}
	// The same content cut to two chunks: its second chunk does not say it is
	// the last, so the two do not read as a content of two.
	if got, err := open(two, object[:2*sealedChunk]); !errors.Is(err, format.ErrDamaged) || !bytes.Equal(got, plain[:small]) {
		t.Errorf("three chunks' first two as a content of two: %x, %v; want the first chunk and ErrDamaged", got, err)
	}
	// And a content of two does not read as the first two of three.
	short := seal(two, plain[:2*small])
	if got, err := open(three, append(bytes.Clone(short), object[2*sealedChunk:]...)); !errors.Is(err, format.ErrDamaged) || !bytes.Equal(got, plain[:small]) {
		t.Errorf("a last chunk in the middle: %x, %v; want the first chunk and ErrDamaged", got, err)
	}
	// The same plaintext at two places is two different chunks.
	same := bytes.Repeat([]byte{0x5a}, 3*small)
	object = seal(three, same)
	if bytes.Equal(object[:small], object[sealedChunk:sealedChunk+small]) || bytes.Equal(object[:small], object[2*sealedChunk:2*sealedChunk+small]) {
		t.Error("two chunks of the same bytes are the same bytes in the object: a number was used twice under one key")
	}
}

// TestAnEmptyFile: one chunk of no bytes, which is still checked.
func TestAnEmptyFile(t *testing.T) {
	dk := key(1)
	c := write(t, dk, shape(5, 0), nil)
	if len(c.object) != 16 {
		t.Fatalf("an empty content's object has %d bytes, want 16", len(c.object))
	}
	if got, err := whole(dk, c); err != nil || len(got) != 0 {
		t.Fatalf("read %x, %v", got, err)
	}
	other := write(t, dk, shape(6, 0), nil)
	for name, object := range map[string][]byte{
		"another empty content's object": other.object,
		"a byte more":                    append(bytes.Clone(c.object), 0),
		"a byte less":                    c.object[:15],
	} {
		if _, err := whole(dk, sealed{shape: c.shape, wrapped: c.wrapped, object: object}); !errors.Is(err, format.ErrDamaged) {
			t.Errorf("%s: %v, want ErrDamaged", name, err)
		}
	}
}

// TestAShapeNotKnown: a content of a format the reader does not know, or
// whose figures are not possible, is neither written nor read.
func TestAShapeNotKnown(t *testing.T) {
	dk := key(1)
	good := shape(5, 10)
	c := write(t, dk, good, bytesOf(10, 7))
	for name, s := range map[string]format.Shape{
		"a later format":            {Format: 2, Content: 5, Size: 10, Chunk: small},
		"no format":                 {Format: 0, Content: 5, Size: 10, Chunk: small},
		"no content":                {Format: 1, Content: 0, Size: 10, Chunk: small},
		"a size below nothing":      {Format: 1, Content: 5, Size: -1, Chunk: small},
		"a size above any":          {Format: 1, Content: 5, Size: format.MaxSize + 1, Chunk: small},
		"no chunk size":             {Format: 1, Content: 5, Size: 10, Chunk: 0},
		"a chunk above the bound":   {Format: 1, Content: 5, Size: 10, Chunk: format.Chunk + 1},
		"a chunk size below a byte": {Format: 1, Content: 5, Size: 10, Chunk: -8},
	} {
		if _, _, err := format.New(dk, s); !errors.Is(err, format.ErrShape) {
			t.Errorf("%s: New: %v, want ErrShape", name, err)
		}
		if _, err := format.Open(dk, s, c.wrapped); !errors.Is(err, format.ErrShape) {
			t.Errorf("%s: Open: %v, want ErrShape", name, err)
		}
	}
	// The largest size taken has figures that are still right.
	huge := format.Shape{Format: 1, Content: 5, Size: format.MaxSize, Chunk: 1}
	if n := huge.Chunks(); n != format.MaxSize || huge.Length() != 17*int64(format.MaxSize) {
		t.Errorf("the largest content: %d chunks, %d bytes", n, huge.Length())
	}
}

// TestAKeyIsBoundToItsContent: a wrapped key opens for the row it was
// wrapped for and no other, so a row whose figures were changed, or a key
// moved to another row, reads nothing.
func TestAKeyIsBoundToItsContent(t *testing.T) {
	dk := key(1)
	good := shape(5, 20)
	plain := bytesOf(20, 8)
	c := write(t, dk, good, plain)
	if len(c.wrapped) != format.Wrapped || format.Wrapped != 60 {
		t.Fatalf("a wrapped key has %d bytes; Wrapped is %d, and both are 60", len(c.wrapped), format.Wrapped)
	}
	if _, err := format.Open(dk, good, c.wrapped); err != nil {
		t.Fatalf("the control: %v", err)
	}
	for name, s := range map[string]format.Shape{
		"another content":    {Format: 1, Content: 6, Size: 20, Chunk: small},
		"another size":       {Format: 1, Content: 5, Size: 21, Chunk: small},
		"another chunk size": {Format: 1, Content: 5, Size: 20, Chunk: small * 2},
	} {
		if _, err := format.Open(dk, s, c.wrapped); !errors.Is(err, format.ErrKey) {
			t.Errorf("%s: %v, want ErrKey", name, err)
		}
	}
	for name, wrapped := range map[string][]byte{
		"a bit of its nonce": flip(c.wrapped, 3),
		"a bit of the key":   flip(c.wrapped, 20),
		"a bit of its tag":   flip(c.wrapped, 59),
		"a byte short":       c.wrapped[:59],
		"a byte long":        append(bytes.Clone(c.wrapped), 0),
		"none":               nil,
	} {
		if _, err := format.Open(dk, good, wrapped); !errors.Is(err, format.ErrKey) {
			t.Errorf("%s: %v, want ErrKey", name, err)
		}
	}
	for name, k := range map[string][]byte{"another drive key": key(2), "a short drive key": dk[:16], "no drive key": nil} {
		if _, err := format.Open(k, good, c.wrapped); !errors.Is(err, format.ErrKey) {
			t.Errorf("%s: Open: %v, want ErrKey", name, err)
		}
	}
	for name, k := range map[string][]byte{"a short drive key": dk[:16], "no drive key": nil} {
		if _, _, err := format.New(k, good); !errors.Is(err, format.ErrKey) {
			t.Errorf("%s: New: %v, want ErrKey", name, err)
		}
	}
	// Two contents never share a key, nor one wrapped key's bytes.
	again := write(t, dk, good, plain)
	if bytes.Equal(again.wrapped, c.wrapped) || bytes.Equal(again.object, c.object) {
		t.Error("the same bytes written twice gave the same key or the same object")
	}
	if _, err := whole(dk, sealed{shape: good, wrapped: again.wrapped, object: c.object}); !errors.Is(err, format.ErrDamaged) {
		t.Errorf("an object under another content's key: %v, want ErrDamaged", err)
	}
}

// TestAnOlderGenerationStillOpens: the drive's key has generations. A
// content says which wrapped its key, and that one opens it after a newer
// one exists; the newer one does not.
func TestAnOlderGenerationStillOpens(t *testing.T) {
	keys := map[int][]byte{1: key(1)}
	plain := bytesOf(20, 9)
	old := write(t, keys[1], shape(5, 20), plain) // wrapped by generation 1
	keys[2] = key(2)
	young := write(t, keys[2], shape(6, 20), plain) // wrapped by generation 2
	for _, tc := range []struct {
		c   sealed
		gen int
	}{{old, 1}, {young, 2}} {
		if got, err := whole(keys[tc.gen], tc.c); err != nil || !bytes.Equal(got, plain) {
			t.Errorf("content %d under generation %d: %v", tc.c.shape.Content, tc.gen, err)
		}
	}
	if _, err := whole(keys[2], old); !errors.Is(err, format.ErrKey) {
		t.Errorf("the older content under the newer generation: %v, want ErrKey", err)
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error)  { return 0, f.err }
func (f failing) Write([]byte) (int, error) { return 0, f.err }

// dribble gives its bytes a few at a time, and its last with io.EOF, as a
// reader may.
type dribble struct{ b []byte }

func (d *dribble) Read(p []byte) (int, error) {
	n := copy(p[:min(len(p), 3)], d.b)
	d.b = d.b[n:]
	if len(d.b) == 0 {
		return n, io.EOF
	}
	return n, nil
}

// TestABodyOfAnotherSize: the plaintext is exactly the size the content was
// begun with. A body that ends sooner or goes on is refused, the last part
// is never answered for one that goes on, and a Writer that failed seals
// nothing more.
func TestABodyOfAnotherSize(t *testing.T) {
	dk := key(1)
	const size = 3*small + 3
	plain := bytesOf(size+small, 10)
	for name, body := range map[string][]byte{
		"none":              nil,
		"a byte short":      plain[:size-1],
		"a chunk short":     plain[:size-small],
		"the last one gone": plain[:3*small],
		"a byte long":       plain[:size+1],
		"a chunk long":      plain[:size+small],
	} {
		t.Run(name, func(t *testing.T) {
			w, _, err := format.New(dk, shape(5, size))
			if err != nil {
				t.Fatal(err)
			}
			object, _, err := parts(w, bytes.NewReader(body))
			if !errors.Is(err, format.ErrSize) {
				t.Fatalf("%v, want ErrSize", err)
			}
			if len(object) > 2*(small+16) {
				t.Fatalf("%d bytes were answered: the last part among them", len(object))
			}
			// The rest of the body, were there any, is not sealed either.
			if part, err := w.Part(nil, bytes.NewReader(plain)); !errors.Is(err, format.ErrSize) || part != nil {
				t.Fatalf("after the failure: %d bytes, %v; want nothing and ErrSize", len(part), err)
			}
		})
	}
	t.Run("an empty content given a byte", func(t *testing.T) {
		w, _, _ := format.New(dk, shape(5, 0))
		if part, err := w.Part(nil, bytes.NewReader([]byte{1})); !errors.Is(err, format.ErrSize) || part != nil {
			t.Fatalf("%d bytes, %v; want ErrSize", len(part), err)
		}
	})
	t.Run("a body that comes a few bytes at a time", func(t *testing.T) {
		c := shape(5, size)
		w, wrapped, _ := format.New(dk, c)
		object, _, err := parts(w, &dribble{b: bytes.Clone(plain[:size])})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := whole(dk, sealed{shape: c, wrapped: wrapped, object: object}); err != nil || !bytes.Equal(got, plain[:size]) {
			t.Fatalf("read back %x, %v", got, err)
		}
	})
	t.Run("a whole content answers io.EOF from then on", func(t *testing.T) {
		w, _, _ := format.New(dk, shape(5, size))
		if _, _, err := parts(w, bytes.NewReader(plain[:size])); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if part, err := w.Part(nil, bytes.NewReader(plain)); err != io.EOF || part != nil {
				t.Fatalf("%d bytes, %v; want io.EOF", len(part), err)
			}
		}
	})
	// A failure of the body's own is not a wrong size: it says nothing of how
	// long the body is.
	broken := errors.New("the connection broke")
	t.Run("the body fails in a chunk", func(t *testing.T) {
		w, _, _ := format.New(dk, shape(5, size))
		_, _, err := parts(w, io.MultiReader(bytes.NewReader(plain[:small+2]), failing{broken}))
		if !errors.Is(err, broken) || errors.Is(err, format.ErrSize) {
			t.Fatalf("%v, want the body's own error", err)
		}
		if _, err := w.Part(nil, bytes.NewReader(plain)); !errors.Is(err, broken) {
			t.Fatalf("after the failure: %v", err)
		}
	})
	t.Run("the body fails at its end", func(t *testing.T) {
		w, _, _ := format.New(dk, shape(5, size))
		_, _, err := parts(w, io.MultiReader(bytes.NewReader(plain[:size]), failing{broken}))
		if !errors.Is(err, broken) || errors.Is(err, format.ErrSize) {
			t.Fatalf("%v, want the body's own error", err)
		}
	})
}

// TestAPartIsAppended: Part appends to what it is given and leaves it as it
// was, so a caller can keep one buffer for every part.
func TestAPartIsAppended(t *testing.T) {
	dk := key(1)
	c := shape(5, 5*small)
	plain := bytesOf(5*small, 11)
	w, wrapped, _ := format.New(dk, c)
	src := bytes.NewReader(plain)
	buf := make([]byte, 0, c.Part())
	var object []byte
	for {
		part, err := w.Part(buf[:0], src)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if &part[0] != &buf[:1][0] {
			t.Fatal("a part that fits the buffer was written somewhere else")
		}
		object = append(object, part...)
	}
	if got, err := whole(dk, sealed{shape: c, wrapped: wrapped, object: object}); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("read back: %v", err)
	}
	// After a prefix: the prefix stays.
	w, _, _ = format.New(dk, c)
	part, err := w.Part([]byte("head"), bytes.NewReader(plain))
	if err != nil || !bytes.HasPrefix(part, []byte("head")) || len(part) != 4+c.Part() {
		t.Fatalf("appended to a prefix: %d bytes, %v", len(part), err)
	}
}

// TestCopyGivesBackErrorsThatAreNotTheObjects: a bucket that refuses, a
// read that breaks and a browser that went away are their own errors. Only
// what the object holds makes it damaged, and a broken read says nothing of
// that.
func TestCopyGivesBackErrorsThatAreNotTheObjects(t *testing.T) {
	dk := key(1)
	const size = 3 * small
	plain := bytesOf(size, 12)
	c := write(t, dk, shape(5, size), plain)
	r, err := format.Open(dk, c.shape, c.wrapped)
	if err != nil {
		t.Fatal(err)
	}
	body := func(src io.Reader) format.Source {
		return func(at, end int64) (io.ReadCloser, int64, error) {
			return closer{src, &bucket{}}, c.shape.Length(), nil
		}
	}
	broken := errors.New("the connection broke")
	for name, src := range map[string]io.Reader{
		"in the first chunk": io.MultiReader(bytes.NewReader(c.object[:5]), failing{broken}),
		"between two chunks": io.MultiReader(bytes.NewReader(c.object[:small+16]), failing{broken}),
		"cut by its sender":  io.MultiReader(bytes.NewReader(c.object[:small+20]), failing{io.ErrUnexpectedEOF}),
	} {
		var out bytes.Buffer
		_, err := r.Copy(&out, body(src), 0, size)
		if err == nil || errors.Is(err, format.ErrDamaged) {
			t.Errorf("the read broke %s: %v, want the reader's own error", name, err)
		}
		if !bytes.HasPrefix(plain, out.Bytes()) {
			t.Errorf("the read broke %s: wrote %x", name, out.Bytes())
		}
	}
	refused := errors.New("the bucket cannot be reached")
	if n, err := r.Copy(io.Discard, func(at, end int64) (io.ReadCloser, int64, error) { return nil, 0, refused }, 0, size); !errors.Is(err, refused) || n != 0 {
		t.Errorf("a bucket that refuses: %d, %v", n, err)
	}
	gone := errors.New("the browser went away")
	b := &bucket{object: c.object}
	if n, err := r.Copy(failing{gone}, b.read, 0, size); !errors.Is(err, gone) || n != 0 || b.closed != 1 {
		t.Errorf("a writer that fails: %d, %v, the answer closed %d times", n, err, b.closed)
	}
	// A reader that gives its bytes a few at a time, the last with io.EOF.
	var out bytes.Buffer
	if _, err := r.Copy(&out, body(&dribble{b: bytes.Clone(c.object)}), 0, size); err != nil || !bytes.Equal(out.Bytes(), plain) {
		t.Errorf("a few bytes at a time: %x, %v", out.Bytes(), err)
	}
	// The answer is closed when the read ends, well or not.
	for name, object := range map[string][]byte{"well": c.object, "on a damaged chunk": flip(c.object, 3), "on a wrong length": c.object[:len(c.object)-1]} {
		b := &bucket{object: object}
		_, _ = r.Copy(io.Discard, b.read, 0, size)
		if b.closed != 1 {
			t.Errorf("a read that ends %s closed the answer %d times", name, b.closed)
		}
	}
}

// The vector: format 1 as a second implementation wrote it, from the
// format's description alone and sharing no code with this package. Shape:
// format 1, content 7, 40 bytes, chunks of 16 (three chunks).
const (
	vectorDriveKey   = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	vectorContentKey = "202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f"
	vectorPlain      = "000306090c0f1215181b1e2124272a2d303336393c3f4245484b4e5154575a5d606366696c6f7275"
	vectorWrapped    = "6465666768696a6b6c6d6e6f683afc455dcc70b9164b75c3f64844d272f33439bf59c5459fe89673c79e9b77bce7bbb994edf8e60d9b70aad8482313"
	vectorObject     = "e32de7509850764cd042fa634298254d95010777c9ef52d909ffe0adca0d5b9d3bd85e8645e50de3088ddb70851d1e7e102d96fdd3e5fc77c1d408c1dcac72c45833209889ac76c3dccdcfa57a03553068ee5ebf12da7137"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestFormat1IsFixed: an object written by any build is read by every later
// one. The vector's stored key opens, its object reads as its plaintext, and
// the same key and plaintext give the same object, byte for byte.
func TestFormat1IsFixed(t *testing.T) {
	s := format.Shape{Format: 1, Content: 7, Size: 40, Chunk: 16}
	dk, plain, object := unhex(t, vectorDriveKey), unhex(t, vectorPlain), unhex(t, vectorObject)
	c := sealed{shape: s, wrapped: unhex(t, vectorWrapped), object: object}
	got, err := whole(dk, c)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the vector reads as %x, %v; want %x", got, err, plain)
	}
	if got, err := read(dk, c, 15, 33); err != nil || !bytes.Equal(got, plain[15:33]) {
		t.Fatalf("a span of the vector: %x, %v", got, err)
	}
	w, err := format.WriterWithKey(s, unhex(t, vectorContentKey))
	if err != nil {
		t.Fatal(err)
	}
	written, _, err := parts(w, bytes.NewReader(plain))
	if err != nil || !bytes.Equal(written, object) {
		t.Fatalf("the vector's key and plaintext wrote\n%x, %v; want\n%x", written, err, object)
	}
}

func benchShape(size int64) format.Shape {
	return format.Shape{Format: format.Version, Content: 1, Size: size, Chunk: format.Chunk}
}

// BenchmarkSeal is what encrypting costs a byte: a content of four parts.
func BenchmarkSeal(b *testing.B) {
	s := benchShape(8 * format.Chunk)
	plain := bytesOf(int(s.Size), 1)
	buf := make([]byte, 0, s.Part())
	b.SetBytes(s.Size)
	for b.Loop() {
		w, _, err := format.New(key(1), s)
		if err != nil {
			b.Fatal(err)
		}
		src := bytes.NewReader(plain)
		for {
			if _, err := w.Part(buf[:0], src); err == io.EOF {
				break
			} else if err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkOpen is what a read costs a byte.
func BenchmarkOpen(b *testing.B) {
	s := benchShape(8 * format.Chunk)
	w, wrapped, err := format.New(key(1), s)
	if err != nil {
		b.Fatal(err)
	}
	object, _, err := parts(w, bytes.NewReader(bytesOf(int(s.Size), 1)))
	if err != nil {
		b.Fatal(err)
	}
	r, err := format.Open(key(1), s, wrapped)
	if err != nil {
		b.Fatal(err)
	}
	src := func(at, end int64) (io.ReadCloser, int64, error) {
		return io.NopCloser(bytes.NewReader(object[at:end])), int64(len(object)), nil
	}
	b.SetBytes(s.Size)
	for b.Loop() {
		if _, err := r.Copy(io.Discard, src, 0, s.Size); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSHA256 is the second cost a byte of a part sent over plain HTTP,
// where the bucket's client signs the part's bytes.
func BenchmarkSHA256(b *testing.B) {
	part := bytesOf(benchShape(0).Part(), 1)
	b.SetBytes(int64(len(part)))
	for b.Loop() {
		sha256.Sum256(part)
	}
}

// A content whose size is known only at its end is the same format: it reads
// back whole, by the size that came, at every edge of a chunk and a part.
func TestAnOpenContentIsTheSameFormat(t *testing.T) {
	for size := range 5*small + 2 {
		plain := bytesOf(size, 3)
		s := shape(9, 0)
		w, err := format.NewOpen(key(1), s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Wrap(); err == nil || w.Done() {
			t.Fatalf("%d bytes: a key before the end", size)
		}
		object, lengths, err := parts(w, iotest.OneByteReader(bytes.NewReader(plain)))
		if err != nil || !w.Done() || w.Size() != int64(size) {
			t.Fatalf("%d bytes: %v, done %v, size %d", size, err, w.Done(), w.Size())
		}
		s.Size = int64(size)
		if int64(len(object)) != s.Length() {
			t.Fatalf("%d bytes: an object of %d, want %d", size, len(object), s.Length())
		}
		for i, n := range lengths[:len(lengths)-1] {
			if n != s.Part() {
				t.Fatalf("%d bytes: part %d of %d", size, i, n)
			}
		}
		wrapped, err := w.Wrap()
		if err != nil {
			t.Fatal(err)
		}
		r, err := format.Open(key(1), s, wrapped)
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		src := func(at, end int64) (io.ReadCloser, int64, error) {
			return io.NopCloser(bytes.NewReader(object[at:end])), int64(len(object)), nil
		}
		if _, err := r.Copy(&got, src, 0, s.Size); err != nil || !bytes.Equal(got.Bytes(), plain) {
			t.Fatalf("%d bytes: read back %d, %v", size, got.Len(), err)
		}
		s.Size++
		if _, err := format.Open(key(1), s, wrapped); !errors.Is(err, format.ErrKey) {
			t.Fatalf("%d bytes: opened as %d: %v", size, s.Size, err)
		}
	}
	// A body that breaks seals nothing more, and gets no key.
	broken := errors.New("the line went")
	w, err := format.NewOpen(key(1), shape(9, 0))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parts(w, io.MultiReader(bytes.NewReader(bytesOf(2*small, 1)), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Fatalf("a broken body: %v", err)
	}
	if _, err := w.Wrap(); err == nil || w.Done() {
		t.Error("a broken body was given a key")
	}
}

// What an open writer refuses, and what both kinds say of themselves.
func TestWhatAWriterSaysOfItself(t *testing.T) {
	if _, err := format.NewOpen(key(1)[:5], shape(9, 0)); !errors.Is(err, format.ErrKey) {
		t.Errorf("a short key: %v", err)
	}
	if _, err := format.NewOpen(key(1), format.Shape{Format: format.Version, Content: 9}); !errors.Is(err, format.ErrShape) {
		t.Errorf("no chunk's size: %v", err)
	}
	w, _, err := format.New(key(1), shape(9, small+1))
	if err != nil {
		t.Fatal(err)
	}
	if w.Done() || w.Size() != small+1 {
		t.Errorf("before its bytes: done %v, size %d", w.Done(), w.Size())
	}
	if _, _, err := parts(w, bytes.NewReader(bytesOf(small+1, 1))); err != nil || !w.Done() {
		t.Errorf("after them: done %v, %v", w.Done(), err)
	}
	if _, err := w.Wrap(); !errors.Is(err, format.ErrShape) {
		t.Errorf("its key was made at the begin: %v", err)
	}
	// A body that breaks inside a chunk, and just after a whole one: the same
	// answer from then on.
	broken := errors.New("the line went")
	for _, n := range []int{3, small} {
		w, err := format.NewOpen(key(1), shape(9, 0))
		if err != nil {
			t.Fatal(err)
		}
		body := io.MultiReader(bytes.NewReader(bytesOf(n, 1)), iotest.ErrReader(broken))
		for range 2 {
			if _, err := w.Part(nil, body); !errors.Is(err, broken) {
				t.Errorf("broken after %d: %v", n, err)
			}
		}
	}
	w, err = format.NewOpen(key(1), shape(9, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []error{nil, io.EOF, io.EOF} {
		if _, err := w.Part(nil, bytes.NewReader(nil)); !errors.Is(err, want) {
			t.Errorf("an empty body: %v, want %v", err, want)
		}
	}
}
