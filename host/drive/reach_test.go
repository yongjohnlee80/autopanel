package drive

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/memory"
)

func addrs(in ...string) (out []netip.Addr) {
	for _, s := range in {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// TestTheProcessDialsTheBucketAlone: what a request may name, what an
// address may be, and that the address that was checked is the one dialled.
func TestTheProcessDialsTheBucketAlone(t *testing.T) {
	var dialled []string
	reach := func(endpoint, bucket string, path bool, answers ...string) *Reach {
		r, err := NewReach(endpoint, bucket, path)
		if err != nil {
			t.Fatalf("%s: %v", endpoint, err)
		}
		r.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
			if n := strings.ToLower(name); n+":443" != r.host && n+":9000" != r.host {
				t.Errorf("%q was looked up for %s", name, r.host)
			}
			return addrs(answers...), nil
		}
		r.dial = func(_ context.Context, _, a string) (net.Conn, error) {
			dialled = append(dialled, a)
			return nil, errors.New("dialled")
		}
		return r
	}
	try := func(r *Reach, url string) (string, error) {
		dialled = nil
		q, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.RoundTrip(q)
		return strings.Join(dialled, " "), err
	}
	for name, c := range map[string]struct {
		r    *Reach
		url  string
		want string // what is dialled; "" for a refusal
	}{
		"the endpoint":               {reach("https://s3.example.com", "files", true, "203.0.113.5"), "https://s3.example.com/files/x", "203.0.113.5:443"},
		"its port said":              {reach("https://s3.example.com", "files", true, "203.0.113.5"), "https://S3.example.com:443/files/x", "203.0.113.5:443"},
		"the bucket under it":        {reach("https://s3.example.com", "files", false, "203.0.113.5"), "https://files.s3.example.com/x", "203.0.113.5:443"},
		"a private address":          {reach("https://nas.example.com:9000", "files", true, "10.0.0.5"), "https://nas.example.com:9000/files/x", "10.0.0.5:9000"},
		"a mapped address":           {reach("https://s3.example.com", "files", true, "::ffff:203.0.113.5"), "https://s3.example.com/x", "203.0.113.5:443"},
		"a loopback endpoint":        {reach("http://127.0.0.1:3900", "files", true), "http://127.0.0.1:3900/files/x", "127.0.0.1:3900"},
		"another host":               {reach("https://s3.example.com", "files", true, "203.0.113.5"), "https://evil.example.net/", ""},
		"the endpoint, not under it": {reach("https://s3.example.com", "files", false, "203.0.113.5"), "https://s3.example.com/x", ""},
		"another bucket":             {reach("https://s3.example.com", "files", false, "203.0.113.5"), "https://others.s3.example.com/x", ""},
		"another port":               {reach("https://s3.example.com", "files", true, "203.0.113.5"), "https://s3.example.com:8443/", ""},
		"no TLS":                     {reach("https://s3.example.com", "files", true, "203.0.113.5"), "http://s3.example.com:443/", ""},
		"a name of this host's":      {reach("https://s3.example.com", "files", true, "127.0.0.1", "::1", "::ffff:127.0.0.1"), "https://s3.example.com/", ""},
		"a metadata service":         {reach("https://s3.example.com", "files", true, "169.254.169.254", "fe80::1", "fd00:ec2::254", "::ffff:169.254.169.254"), "https://s3.example.com/", ""},
		"no address at all":          {reach("https://s3.example.com", "files", true, "0.0.0.0", "::", "0.1.2.3", "::ffff:0.1.2.3", "255.255.255.255", "224.0.0.1", "ff02::1"), "https://s3.example.com/", ""},
		"a bad one before a good":    {reach("https://s3.example.com", "files", true, "127.0.0.1", "203.0.113.5"), "https://s3.example.com/", "203.0.113.5:443"},
	} {
		got, err := try(c.r, c.url)
		if got != c.want || (c.want == "") != errors.Is(err, errReach) {
			t.Errorf("%s: dialled %q, %v; want %q", name, got, err, c.want)
		}
	}
	for _, bad := range []string{"http://s3.example.com", "http://localhost:3900", "ftp://127.0.0.1", "http://10.0.0.1", ""} {
		if _, err := NewReach(bad, "files", true); err == nil {
			t.Errorf("a way to %q", bad)
		}
	}
}

// TestTheWayToABucketWorks: a real connection to a loopback endpoint, and an
// answer that sends it elsewhere leads nowhere else.
func TestTheWayToABucketWorks(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the other host was reached") }))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/go" {
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, r.Proto)
	}))
	defer srv.Close()
	r, err := NewReach(srv.URL, "files", true)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: r}
	res, err := c.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(b) != "HTTP/1.1" {
		t.Errorf("it answered %q", b)
	}
	if res, err := c.Get(srv.URL + "/go"); !errors.Is(err, errReach) {
		_ = res.Body.Close()
		t.Errorf("a redirect was followed: %v", err)
	}
}

// lacking is a bucket that does all but one thing.
type lacking struct {
	storage.Store
	what string
}

var errDenied = errors.New("access denied")

func (l lacking) Put(ctx context.Context, o string, b []byte) error {
	if l.what == "write" {
		return errDenied
	}
	if l.what == "measure" {
		b = b[1:]
	}
	return l.Store.Put(ctx, o, b)
}

func (l lacking) Read(ctx context.Context, o string, from, to int64) (io.ReadCloser, int64, error) {
	if l.what == "read" {
		from, to = from+1, to+1
	}
	return l.Store.Read(ctx, o, from, to)
}

func (l lacking) Remove(ctx context.Context, o string) error {
	if l.what == "remove" {
		return nil // it says so, and the object stays
	}
	return l.Store.Remove(ctx, o)
}

func (l lacking) Begin(ctx context.Context, o string) (storage.Upload, error) {
	if l.what == "begin an upload" {
		return nil, errDenied
	}
	return l.Store.Begin(ctx, o)
}

func (l lacking) Unfinished(ctx context.Context, after string) ([]storage.Unfinished, string, error) {
	if l.what == "list the uploads" {
		return nil, "", errDenied
	}
	return l.Store.Unfinished(ctx, after)
}

// TestABucketIsTried: a good one passes; one that can't do one of the things
// the drive needs is named by it; and nothing is left that could be removed.
func TestABucketIsTried(t *testing.T) {
	ctx := context.Background()
	for _, what := range []string{"", "write", "measure", "read", "remove", "begin an upload", "list the uploads"} {
		b := memory.New()
		err := Try(ctx, lacking{b, what})
		if (err == nil) != (what == "") || what != "" && (!errors.Is(err, ErrTry) || !strings.Contains(err.Error(), what)) {
			t.Errorf("a bucket that does not %q: %v", what, err)
		}
		objects, _, _ := b.Objects(ctx, "")
		uploads, _, _ := b.Unfinished(ctx, "")
		if len(uploads) != 0 || (len(objects) != 0) != (what == "remove") {
			t.Errorf("after a bucket that does not %q: %v, %v", what, objects, uploads)
		}
		for _, o := range objects {
			if !strings.HasPrefix(o, tryName) {
				t.Errorf("the try's object is %q", o)
			}
		}
	}
	down := memory.New()
	down.Down(errors.New("no route"))
	if err := Try(ctx, down); !errors.Is(err, ErrTry) {
		t.Errorf("a bucket out of reach: %v", err)
	}
}
