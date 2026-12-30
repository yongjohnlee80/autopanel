package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
)

// givenBucket is the throwaway bucket the environment gives, or the test is
// not run.
func givenBucket(t *testing.T) hostdrive.Settings {
	t.Helper()
	s := hostdrive.Settings{Endpoint: os.Getenv("AUTOPANEL_TEST_S3_ENDPOINT"), Region: os.Getenv("AUTOPANEL_TEST_S3_REGION"), Bucket: os.Getenv("AUTOPANEL_TEST_S3_BUCKET"),
		KeyID: os.Getenv("AUTOPANEL_TEST_S3_KEY_ID"), Secret: os.Getenv("AUTOPANEL_TEST_S3_SECRET"), PathStyle: os.Getenv("AUTOPANEL_TEST_S3_HOST_STYLE") == ""}
	if s.Endpoint == "" || s.Region == "" || s.Bucket == "" || s.KeyID == "" || s.Secret == "" {
		t.Skip("needs a throwaway bucket: AUTOPANEL_TEST_S3_ENDPOINT, _REGION, _BUCKET, _KEY_ID and _SECRET")
	}
	return s
}

// noSweep are the program's own times, and only the sweeps the test asks for.
func noSweep() hostdrive.Times {
	times := hostdrive.DefaultTimes()
	times.Sweep = 0
	return times
}

// TestTheProcessOverAGivenBucket: the program's own way to a bucket, against
// a real one when it is given (sdk/s3's TestAGivenBucketConforms says how):
// the try passes; a wrong secret does not and is not repeated; files of the
// real chunk go up and come down, whole and by a range; and nothing of the
// run is left.
func TestTheProcessOverAGivenBucket(t *testing.T) {
	s := givenBucket(t)
	in, _ := json.Marshal(s)
	if err := driveCheck(bytes.NewReader(in)); err != nil {
		t.Fatalf("the try of a good bucket: %v", err)
	}
	bad := s
	bad.Secret = strings.Repeat("0", len(s.Secret))
	in, _ = json.Marshal(bad)
	if err := driveCheck(bytes.NewReader(in)); err == nil || strings.Contains(err.Error(), bad.Secret) {
		t.Fatalf("the try with a wrong secret: %v", err)
	}
	real, err := openBucket(s)
	if err != nil {
		t.Fatal(err)
	}
	limits := coredrive.DefaultLimits()
	p := newProcessWith(t, limits, noSweep(), func(storage.Store) storage.Store { return real })
	ctx, vera := context.Background(), p.member("vera")
	// Other tests may use the bucket at the same time: a content's object is
	// known by its name's form, and only those this run made are its own.
	mine := func() (objects, uploads map[string]bool) {
		t.Helper()
		objects, uploads = map[string]bool{}, map[string]bool{}
		o, _, err := real.Objects(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range o {
			if len(n) == 52 && !strings.Contains(n, "-") {
				objects[n] = true
			}
		}
		u, _, err := real.Unfinished(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range u {
			if len(n.Object) == 52 && !strings.Contains(n.Object, "-") {
				uploads[n.Object] = true
			}
		}
		return objects, uploads
	}
	before, pending := mine()
	t.Cleanup(func() {
		after, _ := mine()
		for o := range after {
			if !before[o] {
				_ = real.Remove(ctx, o)
			}
		}
	})
	for i, size := range []int{0, 5, limits.Chunk + 1, 2 * limits.Chunk, 5*limits.Chunk + 7} {
		body := noise(size)
		id := p.kept(vera, "f"+string(rune('0'+i)), body)
		if a := p.do(p.get(vera, id)); a.status != http.StatusOK || a.err != nil || !bytes.Equal(a.body, body) {
			t.Fatalf("%d bytes came down as %d, %d bytes, %v", size, a.status, len(a.body), a.err)
		}
		if size > limits.Chunk {
			at := limits.Chunk - 3
			if a := p.do(p.get(vera, id, "Range", "bytes=4194301-4194304")); a.status != http.StatusPartialContent || !bytes.Equal(a.body, body[at:at+4]) {
				t.Errorf("a range across two chunks: %d, %d bytes", a.status, len(a.body))
			}
		}
	}
	short := p.put(ctx, vera, p.ticket(vera, coredrive.Upload{Name: "short", Size: int64(3 * limits.Chunk)}), bytes.NewReader(noise(3*limits.Chunk-1)), -1)
	if a := p.do(short); a.status != http.StatusBadRequest {
		t.Errorf("a short body: %d %s", a.status, a.body)
	}
	objects, uploads := mine()
	if len(objects) != len(before)+5 || len(uploads) != len(pending) {
		t.Errorf("%d objects and %d unfinished uploads; want %d and %d", len(objects), len(uploads), len(before)+5, len(pending))
	}
}

// TestNoRequestLeavesAfterItsLease: over the program's own client, a call
// whose lease ended is not sent, and a second try the client makes by itself
// is not either. The control: with the lease kept, the second try is made.
func TestNoRequestLeavesAfterItsLease(t *testing.T) {
	var asked atomic.Int32
	over := errors.New("the lease is over")
	var alive atomic.Bool
	ends := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if ends {
			alive.Store(false)
		}
		w.WriteHeader(http.StatusServiceUnavailable) // one the client tries again
	}))
	defer srv.Close()
	b, err := openBucket(hostdrive.Settings{Endpoint: srv.URL, Region: "r", Bucket: "files", KeyID: "id", Secret: "s", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := hostdrive.While(context.Background(), func() error {
		if !alive.Load() {
			return over
		}
		return nil
	})
	for _, c := range []struct {
		name        string
		alive, ends bool
		want        int32
	}{{"kept", true, false, 2}, {"over before", false, false, 0}, {"over between two tries", true, true, 1}} {
		asked.Store(0)
		alive.Store(c.alive)
		ends = c.ends
		if err := b.Put(ctx, "o", []byte("x")); err == nil || (c.want < 2) != errors.Is(err, over) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := asked.Load(); got != c.want {
			t.Errorf("%s: the bucket was asked %d times, want %d", c.name, got, c.want)
		}
	}
}

// TestNothingDeadIsLeftInAGivenBucket: the sweep against a real bucket, when
// one is given. Uploads that ended in every way are made for real, and each is
// seen there first: a purged file of one part and of several, parts of a dead
// upload, a write that lands after the first removal, and a removal the bucket
// refuses once. After the grace its two lists and its own word about each
// object have none of them, and the core has forgotten them all. A file that
// lives and a try in progress are there as before.
func TestNothingDeadIsLeftInAGivenBucket(t *testing.T) {
	s := givenBucket(t)
	real, err := openBucket(s)
	if err != nil {
		t.Fatal(err)
	}
	limits := coredrive.DefaultLimits()
	limits.Grace, limits.Lease = 3*time.Second, 0
	refused := &refusing{Store: real}
	p := newProcessWith(t, limits, noSweep(), func(storage.Store) storage.Store { return refused })
	ctx, vera := context.Background(), p.member("vera")

	// What the bucket holds, listed whole.
	objects := func() (all []string) {
		t.Helper()
		for after := ""; ; {
			page, next, err := real.Objects(ctx, after)
			if err != nil {
				t.Fatal(err)
			}
			if all = append(all, page...); next == "" {
				return all
			}
			after = next
		}
	}
	uploads := func() (all []string) {
		t.Helper()
		for after := ""; ; {
			page, next, err := real.Unfinished(ctx, after)
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range page {
				all = append(all, u.Object)
			}
			if next == "" {
				return all
			}
			after = next
		}
	}
	made := func(name string, size int) (id int64, object string) {
		t.Helper()
		before := objects()
		id = p.kept(vera, name, noise(size))
		for _, o := range objects() {
			if !slices.Contains(before, o) {
				return id, o
			}
		}
		t.Fatalf("%s made no object", name)
		return 0, ""
	}
	alive, stays := made("stays", 1000)
	t.Cleanup(func() { _ = real.Remove(ctx, stays) })
	dead := map[string]string{}
	for name, size := range map[string]int{"one part": 1000, "parts": 11 << 20, "late": 10, "refused": 10} {
		id, object := made(name, size)
		dead[name] = object
		t.Cleanup(func() { _ = real.Remove(ctx, object) })
		if err := errors.Join(p.drive.Trash(ctx, p.ids["vera"], id), p.drive.Purge(ctx, p.ids["vera"], id, false)); err != nil {
			t.Fatal(err)
		}
	}
	begin := func(object string) storage.Upload {
		t.Helper()
		u, err := real.Begin(ctx, object)
		if err == nil {
			err = u.Part(ctx, 1, noise(1000))
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = u.Abort(ctx) })
		return u
	}
	begin(dead["parts"])
	late := begin(dead["late"])
	try := "try-" + rand.Text()
	begin(try)
	there, listed := objects(), uploads()
	for name, o := range dead {
		if !slices.Contains(there, o) {
			t.Fatalf("%s: its object is not there to be removed", name)
		}
	}
	if !slices.Contains(listed, dead["parts"]) || !slices.Contains(listed, dead["late"]) || !slices.Contains(listed, try) {
		t.Fatal("the uploads are not there to be aborted")
	}

	refused.set(func() { refused.object = dead["refused"] })
	if err := p.srv.Sweep(ctx); err == nil {
		t.Error("a sweep with a removal refused said nothing")
	}
	there, listed = objects(), uploads()
	for name, o := range dead {
		if slices.Contains(there, o) != (name == "refused") || slices.Contains(listed, o) {
			t.Errorf("%s, after the first sweep: an object %v, an upload %v", name, slices.Contains(there, o), slices.Contains(listed, o))
		}
	}
	if err := late.Finish(ctx); err == nil {
		t.Error("an upload was finished after it was aborted")
	}
	if err := real.Put(ctx, dead["late"], []byte("late")); err != nil { // as a write that was on its way
		t.Fatal(err)
	}
	refused.set(func() { refused.object = "" })
	for end := time.Now().Add(30 * time.Second); p.owing(); time.Sleep(time.Second) {
		if err := p.srv.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(end) {
			t.Fatalf("a dead content is never forgotten\n%s", p.logs)
		}
	}
	there, listed = objects(), uploads()
	for name, o := range dead {
		if _, err := real.Length(ctx, o); !errors.Is(err, storage.ErrNoObject) || slices.Contains(there, o) || slices.Contains(listed, o) {
			t.Errorf("%s, after the last sweep: %v, listed %v, an upload %v", name, err, slices.Contains(there, o), slices.Contains(listed, o))
		}
	}
	if !slices.Contains(there, stays) || !slices.Contains(listed, try) {
		t.Errorf("the living file is there: %v; the try's upload: %v", slices.Contains(there, stays), slices.Contains(listed, try))
	}
	if a := p.do(p.get(vera, alive)); a.status != http.StatusOK || len(a.body) != 1000 {
		t.Errorf("the living file: %d, %d bytes", a.status, len(a.body))
	}
}
