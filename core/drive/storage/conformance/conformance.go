// Package conformance is the contract a storage must meet: what the drive
// relies on of storage.Store, as tests any implementation runs. The storage
// in memory passes it in its own tests; the S3 one passes it against a
// bucket of its own making in every run, and against a real bucket when one
// is given. A bucket is used for the drive when the suite passes against it.
//
// The suite makes objects and uploads under names of its own and removes
// them again. It asks nothing of what else the bucket holds.
//
// Decision: docs/decisions/drive.md#where-contents-are-kept
package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// Target is a bucket to test, and what the suite may ask of it beyond the
// interface.
type Target struct {
	// New is a Store on the bucket under test whose lists come in pages of
	// page entries; 0 is the bucket's own size. It is required.
	New func(page int) storage.Store

	// The three below make the bucket fail once, at the next call of that
	// kind and at every try of it. nil: that part of the suite is not run.
	//
	// FinishRefused: the next finish is answered as done with an error
	// inside, and the bucket made no object.
	FinishRefused func()
	// FinishLost: the next finish is carried out, and its answer is lost.
	FinishLost func()
	// PartCut: the next part's connection closes while it is sent. None of
	// it is taken.
	PartCut func()

	// Unreachable is a Store whose bucket cannot be reached. nil: not run.
	Unreachable func() storage.Store
	// Missing is a Store on a bucket that is not there, at a server that is.
	// nil: not run.
	Missing func() storage.Store
}

// part is what every part of an upload holds but the last: two sealed
// chunks, 8 MiB and 32 bytes. A bucket refuses a smaller one that is not
// the last.
const part = format.ChunksAPart * (format.Chunk + format.Tag)

type suite struct {
	tg     Target
	s      storage.Store
	prefix string
	ctx    context.Context
}

// Run runs the suite. It leaves the bucket as it found it, failure or not.
func Run(t *testing.T, tg Target) {
	t.Helper()
	if tg.New == nil {
		t.Fatal("conformance: the target gives no New")
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	x := &suite{tg: tg, s: tg.New(0), prefix: "conformance-" + hex.EncodeToString(id[:]) + "-", ctx: context.Background()}
	t.Cleanup(func() { x.sweep(t) })

	t.Run("AWholeObject", x.wholeObject)
	t.Run("AnObjectInParts", x.inParts)
	t.Run("AnAbort", x.abort)
	t.Run("PartsInTurn", x.inTurn)
	t.Run("NoObject", x.noObject)
	t.Run("AbortByName", x.abortByName)
	t.Run("UnfinishedInPages", x.unfinishedPages)
	t.Run("UnfinishedPastOnePage", x.unfinishedPastOnePage)
	t.Run("ObjectsInPages", x.objectPages)
	t.Run("AFinishRefusedInside", x.finishRefused)
	t.Run("AFinishWhoseAnswerIsLost", x.finishLost)
	t.Run("APartCutOff", x.partCut)
	t.Run("ABucketOutOfReach", func(t *testing.T) { x.notThere(t, tg.Unreachable) })
	t.Run("ABucketThatIsNotThere", func(t *testing.T) { x.notThere(t, tg.Missing) })
	t.Run("NothingIsLeft", x.nothingLeft)
}

func (x *suite) name(n string) string { return x.prefix + n }

// fill is n bytes that depend on seed alone and differ from place to place.
func fill(n int, seed uint64) []byte {
	out := make([]byte, 0, n+sha256.Size)
	var block [sha256.Size]byte
	binary.BigEndian.PutUint64(block[:], seed)
	for len(out) < n {
		block = sha256.Sum256(block[:])
		out = append(out, block[:]...)
	}
	return out[:n]
}

// read reads the object's bytes from up to to, and answers the length the
// bucket said the object has.
func (x *suite) read(s storage.Store, object string, from, to int64) ([]byte, int64, error) {
	body, length, err := s.Read(x.ctx, object, from, to)
	if err != nil {
		return nil, 0, err
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	return got, length, err
}

// noLength fails the test unless the bucket itself says it holds no such
// object.
func (x *suite) noLength(t *testing.T, object, when string) {
	t.Helper()
	if n, err := x.s.Length(x.ctx, object); !errors.Is(err, storage.ErrNoObject) {
		t.Fatalf("%s: Length = %d, %v; want ErrNoObject", when, n, err)
	}
}

func (x *suite) length(t *testing.T, object string, want int64, when string) {
	t.Helper()
	if n, err := x.s.Length(x.ctx, object); err != nil || n != want {
		t.Fatalf("%s: Length = %d, %v; want %d", when, n, err, want)
	}
}

// mine lists, with s, the unfinished uploads under the suite's names, and
// answers how many pages it took. It fails when an upload is listed twice.
func (x *suite) mine(t *testing.T, s storage.Store, most int) (uploads []storage.Unfinished, pages int) {
	t.Helper()
	seen := map[string]bool{}
	for after := ""; ; pages++ {
		if pages > 100000 {
			t.Fatal("Unfinished never ends")
		}
		page, next, err := s.Unfinished(x.ctx, after)
		if err != nil {
			t.Fatalf("Unfinished(%q): %v", after, err)
		}
		if most > 0 && len(page) > most {
			t.Fatalf("a page of %d uploads, asked in pages of %d", len(page), most)
		}
		for _, u := range page {
			if !strings.HasPrefix(u.Object, x.prefix) {
				continue
			}
			if at := u.Object + " " + u.Upload; seen[at] {
				t.Fatalf("upload %s is listed twice", at)
			} else {
				seen[at] = true
			}
			uploads = append(uploads, u)
		}
		if next == "" {
			return uploads, pages + 1
		}
		if next == after {
			t.Fatalf("Unfinished goes on from %q after %q: it does not move", next, after)
		}
		after = next
	}
}

// objects lists, with s, the objects under the suite's names.
func (x *suite) objects(t *testing.T, s storage.Store, most int) (names []string, pages int) {
	t.Helper()
	seen := map[string]bool{}
	for after := ""; ; pages++ {
		if pages > 100000 {
			t.Fatal("Objects never ends")
		}
		page, next, err := s.Objects(x.ctx, after)
		if err != nil {
			t.Fatalf("Objects(%q): %v", after, err)
		}
		if most > 0 && len(page) > most {
			t.Fatalf("a page of %d objects, asked in pages of %d", len(page), most)
		}
		for _, name := range page {
			if !strings.HasPrefix(name, x.prefix) {
				continue
			}
			if seen[name] {
				t.Fatalf("object %s is listed twice", name)
			}
			seen[name] = true
			names = append(names, name)
		}
		if next == "" {
			return names, pages + 1
		}
		if next == after {
			t.Fatalf("Objects goes on from %q after %q: it does not move", next, after)
		}
		after = next
	}
}

// listed answers whether the upload is among the unfinished.
func (x *suite) listed(t *testing.T, object, upload string) bool {
	t.Helper()
	all, _ := x.mine(t, x.s, 0)
	for _, u := range all {
		if u.Object == object && u.Upload == upload {
			return true
		}
	}
	return false
}

// sweep removes what the suite made, whatever state a failure left it in.
func (x *suite) sweep(t *testing.T) {
	ctx := context.Background()
	for after := ""; ; {
		page, next, err := x.s.Unfinished(ctx, after)
		if err != nil {
			t.Logf("conformance: sweeping the unfinished uploads: %v", err)
			break
		}
		for _, u := range page {
			if strings.HasPrefix(u.Object, x.prefix) {
				if err := x.s.AbortUpload(ctx, u.Object, u.Upload); err != nil {
					t.Logf("conformance: aborting %s: %v", u.Object, err)
				}
			}
		}
		if next == "" || next == after {
			break
		}
		after = next
	}
	for after := ""; ; {
		page, next, err := x.s.Objects(ctx, after)
		if err != nil {
			t.Logf("conformance: sweeping the objects: %v", err)
			break
		}
		for _, name := range page {
			if strings.HasPrefix(name, x.prefix) {
				if err := x.s.Remove(ctx, name); err != nil {
					t.Logf("conformance: removing %s: %v", name, err)
				}
			}
		}
		if next == "" || next == after {
			break
		}
		after = next
	}
}

// wholeObject: an object put in one call is there, whole, from the moment
// Put answers.
func (x *suite) wholeObject(t *testing.T) {
	name, body := x.name("whole"), fill(1000, 1)
	x.noLength(t, name, "before the put")
	if err := x.s.Put(x.ctx, name, body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	x.length(t, name, 1000, "after the put")
	got, length, err := x.read(x.s, name, 0, 1000)
	if err != nil || length != 1000 || !bytes.Equal(got, body) {
		t.Fatalf("read back %d bytes of an object of %d, %v; want the 1000 put", len(got), length, err)
	}
	if names, _ := x.objects(t, x.s, 0); fmt.Sprint(names) != fmt.Sprint([]string{name}) {
		t.Fatalf("Objects lists %v of the suite's, want %s alone", names, name)
	}
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

// inParts: three parts, two of them of a part's full size, become one
// object when the upload is finished and not before. Any range of it is
// those bytes, in one answer, with the object's length.
func (x *suite) inParts(t *testing.T) {
	name := x.name("in-parts")
	sent := [][]byte{fill(part, 2), fill(part, 3), fill(1016, 4)}
	all := bytes.Join(sent, nil)
	total := int64(len(all))

	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if u.ID() == "" {
		t.Fatal("an upload with no name")
	}
	begun := time.Now()
	found := false
	uploads, _ := x.mine(t, x.s, 0)
	for _, l := range uploads {
		if l.Object == name && l.Upload == u.ID() {
			found = true
			if d := l.Begun.Sub(begun); l.Begun.IsZero() || d < -24*time.Hour || d > 24*time.Hour {
				t.Errorf("the upload was begun at %v by the bucket's clock; it is %v", l.Begun, begun)
			}
		}
	}
	if !found {
		t.Fatalf("a begun upload is not among the unfinished: %v", uploads)
	}
	for i, body := range sent {
		if err := u.Part(x.ctx, i+1, body); err != nil {
			t.Fatalf("Part %d: %v", i+1, err)
		}
		x.noLength(t, name, fmt.Sprintf("after part %d, before the finish", i+1))
	}
	if err := u.Finish(x.ctx); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	x.length(t, name, total, "after the finish")
	if x.listed(t, name, u.ID()) {
		t.Fatal("a finished upload is still among the unfinished")
	}

	const sealed = format.Chunk + format.Tag
	for _, r := range []struct {
		what     string
		from, to int64
	}{
		{"the first byte", 0, 1},
		{"the last byte", total - 1, total},
		{"across the first two parts", part - 5, part + 5},
		{"one chunk", sealed, 2 * sealed},
		{"two chunks across a part's edge", sealed, 3 * sealed},
		{"inside the last part", 2*part + 100, 2*part + 200},
		{"everything", 0, total},
	} {
		got, length, err := x.read(x.s, name, r.from, r.to)
		if err != nil || length != total || !bytes.Equal(got, all[r.from:r.to]) {
			t.Fatalf("%s: read %d bytes of an object of %d, %v; want bytes %d to %d of %d", r.what, len(got), length, err, r.from, r.to, total)
		}
	}
	// A range that ends past the end is cut there; one that starts at or
	// past it has no byte.
	if got, length, err := x.read(x.s, name, total-10, total+100); err != nil || length != total || !bytes.Equal(got, all[total-10:]) {
		t.Fatalf("a range that ends past the end: %d bytes of %d, %v; want the last 10", len(got), length, err)
	}
	for _, from := range []int64{total, total + 1, total + part} {
		if _, _, err := x.read(x.s, name, from, from+10); !errors.Is(err, storage.ErrNoRange) {
			t.Fatalf("a range from %d of an object of %d: %v, want ErrNoRange", from, total, err)
		}
	}
	if _, _, err := x.read(x.s, name, 5, 5); !errors.Is(err, storage.ErrNoRange) {
		t.Fatalf("a range of no bytes: %v, want ErrNoRange", err)
	}

	// Aborting a finished upload is harmless, and so is finishing it again,
	// whatever the bucket answers: one whole object.
	if err := u.Abort(x.ctx); err != nil {
		t.Fatalf("Abort after the finish: %v", err)
	}
	x.length(t, name, total, "after an abort of the finished upload")
	_ = u.Finish(x.ctx)
	if err := x.s.AbortUpload(x.ctx, name, u.ID()); err != nil {
		t.Fatalf("AbortUpload after the finish: %v", err)
	}
	got, length, err := x.read(x.s, name, 0, total)
	if err != nil || length != total || !bytes.Equal(got, all) {
		t.Fatalf("after a second finish and two aborts: %d bytes of %d, %v; want the object whole", len(got), length, err)
	}
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	x.noLength(t, name, "after the remove")
}

// abort: an aborted upload leaves no part and no object, and nothing sent to
// it afterwards is taken.
func (x *suite) abort(t *testing.T) {
	name := x.name("aborted")
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := u.Part(x.ctx, 1, fill(1000, 5)); err != nil {
		t.Fatalf("Part 1: %v", err)
	}
	if !x.listed(t, name, u.ID()) {
		t.Fatal("the control: the upload is not among the unfinished before its abort")
	}
	if err := u.Abort(x.ctx); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if x.listed(t, name, u.ID()) {
		t.Fatal("an aborted upload is still among the unfinished")
	}
	x.noLength(t, name, "after the abort")
	if err := u.Part(x.ctx, 2, fill(1000, 6)); err == nil {
		t.Fatal("a part sent to an aborted upload was taken")
	}
	if err := u.Finish(x.ctx); err == nil {
		t.Fatal("an aborted upload was finished")
	}
	x.noLength(t, name, "after a part and a finish sent to the aborted upload")
	if x.listed(t, name, u.ID()) {
		t.Fatal("a part sent to an aborted upload brought it back")
	}
	if err := u.Abort(x.ctx); err != nil {
		t.Fatalf("Abort again: %v", err)
	}
}

// inTurn: parts go one after another from 1.
func (x *suite) inTurn(t *testing.T) {
	name := x.name("in-turn")
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = u.Abort(x.ctx) }()
	body := fill(100, 7)
	for _, n := range []int{2, 0, -1} {
		if err := u.Part(x.ctx, n, body); !errors.Is(err, storage.ErrOrder) {
			t.Fatalf("part %d first: %v, want ErrOrder", n, err)
		}
	}
	if err := u.Part(x.ctx, 1, body); err != nil {
		t.Fatalf("Part 1: %v", err)
	}
	for _, n := range []int{1, 3} {
		if err := u.Part(x.ctx, n, body); !errors.Is(err, storage.ErrOrder) {
			t.Fatalf("part %d after part 1: %v, want ErrOrder", n, err)
		}
	}
	if err := u.Part(x.ctx, 2, body); err != nil {
		t.Fatalf("Part 2: %v", err)
	}
}

// noObject: what the bucket says of an object it does not hold, and that
// removing is done whether or not there was one.
func (x *suite) noObject(t *testing.T) {
	never, name := x.name("never"), x.name("removed")
	x.noLength(t, never, "an object never made")
	if _, _, err := x.read(x.s, never, 0, 1); !errors.Is(err, storage.ErrNoObject) {
		t.Fatalf("Read of an object never made: %v, want ErrNoObject", err)
	}
	if err := x.s.Remove(x.ctx, never); err != nil {
		t.Fatalf("Remove of an object never made: %v", err)
	}
	if err := x.s.Put(x.ctx, name, fill(10, 8)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	x.length(t, name, 10, "the control, before the remove")
	for range 2 {
		if err := x.s.Remove(x.ctx, name); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		x.noLength(t, name, "after the remove")
	}
	if _, _, err := x.read(x.s, name, 0, 1); !errors.Is(err, storage.ErrNoObject) {
		t.Fatalf("Read of a removed object: %v, want ErrNoObject", err)
	}
}

// abortByName: the sweep ends an upload it did not begin, by what the list
// says of it. It is done also when the upload is already gone, and it ends
// that upload alone: another of the same object goes on.
func (x *suite) abortByName(t *testing.T) {
	name := x.name("by-name")
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := u.Part(x.ctx, 1, fill(1000, 9)); err != nil {
		t.Fatalf("Part 1: %v", err)
	}
	other, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin, a second upload of the object: %v", err)
	}
	var found *storage.Unfinished
	uploads, _ := x.mine(t, x.s, 0)
	for i := range uploads {
		if uploads[i].Object == name && uploads[i].Upload == u.ID() {
			found = &uploads[i]
		}
	}
	if found == nil || len(uploads) != 2 {
		t.Fatalf("the unfinished uploads are %v; want the two of %s, one of them named %s", uploads, name, u.ID())
	}
	for range 2 {
		if err := x.s.AbortUpload(x.ctx, found.Object, found.Upload); err != nil {
			t.Fatalf("AbortUpload: %v", err)
		}
		if x.listed(t, name, u.ID()) {
			t.Fatal("an upload aborted by its name is still among the unfinished")
		}
	}
	if err := u.Part(x.ctx, 2, fill(1000, 10)); err == nil {
		t.Fatal("a part sent to an upload aborted by its name was taken")
	}
	x.noLength(t, name, "after the abort by name")

	// The object's other upload was not named, and goes on to its end.
	if !x.listed(t, name, other.ID()) {
		t.Fatal("the abort of one upload by its name ended another of the same object")
	}
	body := fill(1000, 11)
	if err := other.Part(x.ctx, 1, body); err != nil {
		t.Fatalf("a part to the object's other upload: %v", err)
	}
	if err := other.Finish(x.ctx); err != nil {
		t.Fatalf("the finish of the object's other upload: %v", err)
	}
	got, length, err := x.read(x.s, name, 0, 1000)
	if err != nil || length != 1000 || !bytes.Equal(got, body) {
		t.Fatalf("read back %d bytes of %d, %v; want the other upload's part", len(got), length, err)
	}
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

// unfinishedPages: every unfinished upload is listed once, whatever the
// page's size and wherever a page ends: among one object's uploads too.
func (x *suite) unfinishedPages(t *testing.T) {
	want := map[string]bool{}
	begin := func(object string) {
		t.Helper()
		u, err := x.s.Begin(x.ctx, object)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		want[object+" "+u.ID()] = true
	}
	for range 5 {
		begin(x.name("paged-b"))
	}
	begin(x.name("paged-a"))
	begin(x.name("paged-c"))
	if len(want) != 7 {
		t.Fatalf("seven uploads were begun and %d names were given", len(want))
	}
	for _, size := range []int{1, 2, 3, 4, 0} {
		uploads, pages := x.mine(t, x.tg.New(size), size)
		got := map[string]bool{}
		for _, u := range uploads {
			got[u.Object+" "+u.Upload] = true
		}
		if len(got) != len(want) {
			t.Fatalf("in pages of %d: %d uploads listed, want the %d begun: %v", size, len(got), len(want), uploads)
		}
		for at := range want {
			if !got[at] {
				t.Fatalf("in pages of %d: upload %s is missing", size, at)
			}
		}
		if size > 0 && pages < (7+size-1)/size {
			t.Fatalf("in pages of %d: seven uploads came in %d pages", size, pages)
		}
	}
	uploads, _ := x.mine(t, x.s, 0)
	for _, u := range uploads {
		if err := x.s.AbortUpload(x.ctx, u.Object, u.Upload); err != nil {
			t.Fatalf("AbortUpload: %v", err)
		}
	}
	if left, _ := x.mine(t, x.s, 0); len(left) != 0 {
		t.Fatalf("after aborting each: %v are left", left)
	}
}

// unfinishedPastOnePage: more unfinished uploads than a bucket lists at
// once, 1005 of them, listed in pages of the bucket's own size: every one
// once, and none missing.
func (x *suite) unfinishedPastOnePage(t *testing.T) {
	const many = 1005
	want := map[string]bool{}
	for i := range many {
		object := x.name(fmt.Sprintf("many-%04d", i/3)) // three uploads an object
		u, err := x.s.Begin(x.ctx, object)
		if err != nil {
			t.Fatalf("Begin %d: %v", i, err)
		}
		want[object+" "+u.ID()] = true
	}
	if len(want) != many {
		t.Fatalf("%d uploads were begun and %d names were given", many, len(want))
	}
	uploads, pages := x.mine(t, x.s, 0)
	if len(uploads) != many {
		t.Fatalf("%d uploads are listed, in %d pages; want the %d begun", len(uploads), pages, many)
	}
	for _, u := range uploads {
		if !want[u.Object+" "+u.Upload] {
			t.Fatalf("upload %s %s is listed and was not begun", u.Object, u.Upload)
		}
	}
	if pages < 2 {
		t.Fatalf("%d uploads came in one page: the case did not go past a page", many)
	}
	for _, u := range uploads {
		if err := x.s.AbortUpload(x.ctx, u.Object, u.Upload); err != nil {
			t.Fatalf("AbortUpload: %v", err)
		}
	}
	if left, _ := x.mine(t, x.s, 0); len(left) != 0 {
		t.Fatalf("after aborting each: %d are left", len(left))
	}
}

// objectPages: every object is listed once, in pages of any size, and an
// upload that is not finished is not an object.
func (x *suite) objectPages(t *testing.T) {
	want := map[string]bool{}
	for i := range 7 {
		name := x.name(fmt.Sprintf("object-%d", i))
		if err := x.s.Put(x.ctx, name, fill(10+i, uint64(20+i))); err != nil {
			t.Fatalf("Put: %v", err)
		}
		want[name] = true
	}
	u, err := x.s.Begin(x.ctx, x.name("object-unfinished"))
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = u.Abort(x.ctx) }()
	for _, size := range []int{1, 3, 0} {
		names, pages := x.objects(t, x.tg.New(size), size)
		if len(names) != len(want) {
			t.Fatalf("in pages of %d: %v are listed, want the 7 put", size, names)
		}
		for _, name := range names {
			if !want[name] {
				t.Fatalf("in pages of %d: %s is listed and was not put", size, name)
			}
		}
		if size > 0 && pages < (7+size-1)/size {
			t.Fatalf("in pages of %d: seven objects came in %d pages", size, pages)
		}
	}
	for name := range want {
		if err := x.s.Remove(x.ctx, name); err != nil {
			t.Fatalf("Remove: %v", err)
		}
	}
}

// finishRefused: a bucket can answer a finish as done and say inside that
// it failed. The storage does not take that for done, and the object's
// length says what is true.
func (x *suite) finishRefused(t *testing.T) {
	if x.tg.FinishRefused == nil {
		t.Skip("the target cannot make a finish fail")
	}
	name, body := x.name("refused-inside"), fill(1000, 30)
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := u.Part(x.ctx, 1, body); err != nil {
		t.Fatalf("Part: %v", err)
	}
	x.tg.FinishRefused()
	if err := u.Finish(x.ctx); err == nil {
		t.Fatal("a finish answered with an error inside was taken for done")
	}
	x.noLength(t, name, "after the finish that failed")
	if !x.listed(t, name, u.ID()) {
		t.Fatal("the upload whose finish failed is no longer among the unfinished")
	}
	// The upload is as it was: it can still be finished.
	if err := u.Finish(x.ctx); err != nil {
		t.Fatalf("the finish said again: %v", err)
	}
	x.length(t, name, 1000, "after the finish said again")
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

// finishLost: a finish that was carried out and whose answer never came is
// an error to the caller, and the object is there: its length settles it.
func (x *suite) finishLost(t *testing.T) {
	if x.tg.FinishLost == nil {
		t.Skip("the target cannot lose a finish's answer")
	}
	name, body := x.name("answer-lost"), fill(1000, 31)
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := u.Part(x.ctx, 1, body); err != nil {
		t.Fatalf("Part: %v", err)
	}
	x.tg.FinishLost()
	if err := u.Finish(x.ctx); err == nil {
		t.Fatal("a finish whose answer was lost answered that it was done")
	}
	x.length(t, name, 1000, "after the finish whose answer was lost")
	if err := u.Abort(x.ctx); err != nil {
		t.Fatalf("Abort of the upload that was finished after all: %v", err)
	}
	got, length, err := x.read(x.s, name, 0, 1000)
	if err != nil || length != 1000 || !bytes.Equal(got, body) {
		t.Fatalf("after the abort: %d bytes of %d, %v; want the object whole", len(got), length, err)
	}
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

// partCut: a part can be refused by a connection that closes while it is
// sent. Whatever the failure, the part was not taken, and the same bytes
// sent again are.
func (x *suite) partCut(t *testing.T) {
	if x.tg.PartCut == nil {
		t.Skip("the target cannot cut a part off")
	}
	name, body := x.name("part-cut"), fill(1000, 32)
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	x.tg.PartCut()
	if err := u.Part(x.ctx, 1, body); err == nil {
		t.Fatal("a part that was cut off was taken")
	}
	if err := u.Part(x.ctx, 1, body); err != nil {
		t.Fatalf("the same part sent again: %v", err)
	}
	if err := u.Finish(x.ctx); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	got, length, err := x.read(x.s, name, 0, 1000)
	if err != nil || length != 1000 || !bytes.Equal(got, body) {
		t.Fatalf("read back %d bytes of %d, %v; want the part, once", len(got), length, err)
	}
	if err := x.s.Remove(x.ctx, name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

// notThere: of a bucket that cannot be reached, or that is not there,
// nothing is known. No call says "no object", and none says "done": a
// caller that heard either would forget objects the bucket still keeps.
func (x *suite) notThere(t *testing.T, store func() storage.Store) {
	if store == nil {
		t.Skip("the target has no such bucket")
	}
	// A real upload and a real object, so that what is asked of the other
	// bucket is something this one holds.
	name := x.name("out-of-reach")
	u, err := x.s.Begin(x.ctx, name)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = u.Abort(x.ctx) }()
	held := x.name("held")
	if err := x.s.Put(x.ctx, held, fill(10, 40)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	defer func() { _ = x.s.Remove(x.ctx, held) }()

	ctx, cancel := context.WithTimeout(x.ctx, 2*time.Minute)
	defer cancel()
	s := store()
	failed := func(what string, err error) {
		t.Helper()
		switch {
		case err == nil:
			t.Errorf("%s answered that it was done", what)
		case errors.Is(err, storage.ErrNoObject), errors.Is(err, storage.ErrNoRange):
			t.Errorf("%s answered %v: the bucket's own word, of a bucket that gave none", what, err)
		}
	}
	_, err = s.Length(ctx, held)
	failed("Length", err)
	_, _, err = s.Read(ctx, held, 0, 1)
	failed("Read", err)
	failed("Remove", s.Remove(ctx, held))
	failed("AbortUpload", s.AbortUpload(ctx, name, u.ID()))
	failed("Put", s.Put(ctx, x.name("out-of-reach-put"), fill(10, 41)))
	_, err = s.Begin(ctx, x.name("out-of-reach-begun"))
	failed("Begin", err)
	_, _, err = s.Unfinished(ctx, "")
	failed("Unfinished", err)
	_, _, err = s.Objects(ctx, "")
	failed("Objects", err)

	// The control: the bucket under test still holds both.
	x.length(t, held, 10, "the object, after the other bucket was asked to remove it")
	if !x.listed(t, name, u.ID()) {
		t.Error("the upload is gone after the other bucket was asked to abort it")
	}
}

// nothingLeft: the suite's own check of itself, and of every abort and
// remove above: the bucket holds nothing of what was made.
func (x *suite) nothingLeft(t *testing.T) {
	if uploads, _ := x.mine(t, x.s, 0); len(uploads) != 0 {
		t.Errorf("unfinished uploads are left: %v", uploads)
	}
	if names, _ := x.objects(t, x.s, 0); len(names) != 0 {
		t.Errorf("objects are left: %v", names)
	}
}
