package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
)

// TestTheProcessOverAGivenBucket: the program's own way to a bucket, against
// a real one when it is given (sdk/s3's TestAGivenBucketConforms says how):
// the try passes; a wrong secret does not and is not repeated; files of the
// real chunk go up and come down, whole and by a range; and nothing of the
// run is left.
func TestTheProcessOverAGivenBucket(t *testing.T) {
	s := hostdrive.Settings{Endpoint: os.Getenv("AUTOPANEL_TEST_S3_ENDPOINT"), Region: os.Getenv("AUTOPANEL_TEST_S3_REGION"), Bucket: os.Getenv("AUTOPANEL_TEST_S3_BUCKET"),
		KeyID: os.Getenv("AUTOPANEL_TEST_S3_KEY_ID"), Secret: os.Getenv("AUTOPANEL_TEST_S3_SECRET"), PathStyle: os.Getenv("AUTOPANEL_TEST_S3_HOST_STYLE") == ""}
	if s.Endpoint == "" || s.Region == "" || s.Bucket == "" || s.KeyID == "" || s.Secret == "" {
		t.Skip("needs a throwaway bucket: AUTOPANEL_TEST_S3_ENDPOINT, _REGION, _BUCKET, _KEY_ID and _SECRET")
	}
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
	p := newProcessWith(t, limits, hostdrive.DefaultTimes(), func(storage.Store) storage.Store { return real })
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
