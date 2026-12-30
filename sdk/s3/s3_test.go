package s3_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
	"github.com/yongjohnlee80/autopanel/core/drive/storage/conformance"
	"github.com/yongjohnlee80/autopanel/sdk/s3"
)

// The store against a bucket of the test's own, which behaves as Garage
// v2.6.0 did on a test host, in every run; and the same suite against a real
// bucket, when one is given.

const (
	fakeName   = "drive"
	fakeKeyID  = "GK0123456789abcdef"
	fakeSecret = "a-secret-no-line-may-show"
)

// served is a fake bucket behind a listener, and how to reach it.
func served(t *testing.T) (*fakeBucket, s3.Config) {
	t.Helper()
	f := newFakeBucket(fakeName, fakeKeyID)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, s3.Config{Endpoint: srv.URL, Region: "garage", Bucket: fakeName, KeyID: fakeKeyID, Secret: fakeSecret, PathStyle: true}
}

func store(t *testing.T, c s3.Config) *s3.Store {
	t.Helper()
	s, err := s3.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// faults stands between the store and a bucket, and makes the bucket fail
// as the conformance suite asks: once, at the next call of a kind, and at
// every try of that call.
type faults struct {
	next http.RoundTripper

	mu    sync.Mutex
	armed string // the fault the next call of its kind meets: "refuse", "lose" or "cut"
	kind  string // the fault of the call that is failing
	call  string // that call, as the client names it on every try
}

func (f *faults) arm(kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = kind
}

func (f *faults) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.URL.Query()
	finish := req.Method == http.MethodPost && q.Has("uploadId")
	part := req.Method == http.MethodPut && q.Has("partNumber")
	id := req.Header.Get("Amz-Sdk-Invocation-Id")
	f.mu.Lock()
	kind := ""
	switch {
	case f.call != "" && id == f.call:
		kind = f.kind
	case (f.armed == "refuse" || f.armed == "lose") && finish, f.armed == "cut" && part:
		kind, f.kind, f.call, f.armed = f.armed, f.armed, id, ""
	}
	f.mu.Unlock()

	switch kind {
	case "refuse":
		// The bucket is not asked: it answers as done, with an error inside.
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return &http.Response{
			Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header:  http.Header{"Content-Type": {"application/xml"}},
			Body:    io.NopCloser(strings.NewReader(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>InternalError</Code><Message>We encountered an internal error. Please try again.</Message></Error>`)),
			Request: req,
		}, nil
	case "lose":
		// The bucket is asked and does it; its answer never arrives.
		if res, err := f.next.RoundTrip(req); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	case "cut":
		// The connection closes while the part is sent.
		if req.Body != nil {
			_, _ = io.CopyN(io.Discard, req.Body, 100)
			_ = req.Body.Close()
		}
		return nil, &net.OpError{Op: "write", Net: "tcp", Err: syscall.EPIPE}
	}
	return f.next.RoundTrip(req)
}

// nowhere is the address of a port nothing listens on.
func nowhere(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

// target is the conformance suite's view of the bucket c names.
func target(t *testing.T, c s3.Config) conformance.Target {
	f := &faults{next: s3.Transport()}
	c.Transport = f
	return conformance.Target{
		New: func(page int) storage.Store {
			paged := c
			paged.Page = page
			return store(t, paged)
		},
		FinishRefused: func() { f.arm("refuse") },
		FinishLost:    func() { f.arm("lose") },
		PartCut:       func() { f.arm("cut") },
		Unreachable: func() storage.Store {
			away := c
			away.Endpoint, away.Transport = nowhere(t), nil
			return store(t, away)
		},
		Missing: func() storage.Store {
			other := c
			other.Bucket = "conformance-no-such-bucket"
			return store(t, other)
		},
	}
}

// TestTheStoreConforms: the store keeps the storage's contract against a
// bucket that behaves as that Garage did.
func TestTheStoreConforms(t *testing.T) {
	_, c := served(t)
	conformance.Run(t, target(t, c))
}

// TestAGivenBucketConforms: the same suite against a real bucket: a
// throwaway one, which the suite leaves as it found it.
func TestAGivenBucketConforms(t *testing.T) {
	c := s3.Config{
		Endpoint: os.Getenv("AUTOPANEL_TEST_S3_ENDPOINT"), Region: os.Getenv("AUTOPANEL_TEST_S3_REGION"),
		Bucket: os.Getenv("AUTOPANEL_TEST_S3_BUCKET"), KeyID: os.Getenv("AUTOPANEL_TEST_S3_KEY_ID"), Secret: os.Getenv("AUTOPANEL_TEST_S3_SECRET"),
		PathStyle: os.Getenv("AUTOPANEL_TEST_S3_HOST_STYLE") == "",
	}
	if c.Endpoint == "" || c.Region == "" || c.Bucket == "" || c.KeyID == "" || c.Secret == "" {
		t.Skip("needs a throwaway bucket: AUTOPANEL_TEST_S3_ENDPOINT, _REGION, _BUCKET, _KEY_ID and _SECRET")
	}
	conformance.Run(t, target(t, c))
}

// TestWhatTheBucketIsAsked: every verb is one request, signed with the key
// given for the region given, with no checksum of the client's choosing.
// The one verb that asks twice is the length of an object that is not
// there: the first answer is not believed alone.
func TestWhatTheBucketIsAsked(t *testing.T) {
	ctx := context.Background()
	f, c := served(t)
	s := store(t, c)
	var u storage.Upload
	body := bytes.Repeat([]byte("x"), 1000)
	for _, step := range []struct {
		what string
		do   func() error
		want []string
	}{
		{"Put", func() error { return s.Put(ctx, "a", body) }, []string{"PUT /drive/a"}},
		{"Begin", func() (err error) { u, err = s.Begin(ctx, "b"); return err }, []string{"POST /drive/b"}},
		{"Part", func() error { return u.Part(ctx, 1, body) }, []string{"PUT /drive/b"}},
		{"Unfinished", func() error { _, _, err := s.Unfinished(ctx, ""); return err }, []string{"GET /drive"}},
		{"Finish", func() error { return u.Finish(ctx) }, []string{"POST /drive/b"}},
		{"Abort", func() error { return u.Abort(ctx) }, []string{"DELETE /drive/b"}},
		{"AbortUpload", func() error { return s.AbortUpload(ctx, "b", u.ID()) }, []string{"DELETE /drive/b"}},
		{"Read", func() error {
			r, _, err := s.Read(ctx, "b", 10, 20)
			if err == nil {
				_ = r.Close()
			}
			return err
		}, []string{"GET /drive/b"}},
		{"Length", func() error { _, err := s.Length(ctx, "b"); return err }, []string{"HEAD /drive/b"}},
		{"Objects", func() error { _, _, err := s.Objects(ctx, ""); return err }, []string{"GET /drive"}},
		{"Remove", func() error { return s.Remove(ctx, "b") }, []string{"DELETE /drive/b"}},
		{"Length of none", func() error {
			if _, err := s.Length(ctx, "b"); !errors.Is(err, storage.ErrNoObject) {
				return fmt.Errorf("%v, want ErrNoObject", err)
			}
			return nil
		}, []string{"HEAD /drive/b", "GET /drive"}},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		var got []string
		for _, r := range f.requests() {
			got = append(got, r.Method+" "+strings.TrimSuffix(r.Path, "/"))
			if r.KeyID != fakeKeyID || r.Region != "garage" {
				t.Errorf("%s: signed with key %q for region %q", step.what, r.KeyID, r.Region)
			}
			if len(r.Checksums) != 0 {
				t.Errorf("%s: sent with the checksum headers %v", step.what, r.Checksums)
			}
			if r.Method == http.MethodPut && r.Payload != "a digest" {
				t.Errorf("%s: a body sent over plain HTTP was signed as %q, not by its digest", step.what, r.Payload)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(step.want) {
			t.Errorf("%s asked the bucket %v, want %v", step.what, got, step.want)
		}
	}
}

// TestNothingOfTheEnvironment: the store goes where it was told, as who it
// was told, whatever the environment says: no variable of the SDK's, no
// shared file and no proxy changes a request.
func TestNothingOfTheEnvironment(t *testing.T) {
	f, c := served(t)
	away := nowhere(t)
	for name, value := range map[string]string{
		"AWS_ACCESS_KEY_ID": "AKIAOTHER", "AWS_SECRET_ACCESS_KEY": "another-secret", "AWS_SESSION_TOKEN": "a-token",
		"AWS_REGION": "elsewhere-1", "AWS_DEFAULT_REGION": "elsewhere-1", "AWS_PROFILE": "nobody",
		"AWS_ENDPOINT_URL": away, "AWS_ENDPOINT_URL_S3": away,
		"AWS_CONFIG_FILE": "/nonexistent/config", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent/credentials",
		"AWS_REQUEST_CHECKSUM_CALCULATION": "when_supported", "AWS_RESPONSE_CHECKSUM_VALIDATION": "when_supported",
		"AWS_MAX_ATTEMPTS": "9", "AWS_S3_USE_ARN_REGION": "true",
		"HTTP_PROXY": away, "HTTPS_PROXY": away, "ALL_PROXY": away, "NO_PROXY": "",
	} {
		t.Setenv(name, value)
	}
	ctx := context.Background()
	s := store(t, c)
	if err := s.Put(ctx, "a", []byte("the body")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if n, err := s.Length(ctx, "a"); err != nil || n != 8 {
		t.Fatalf("Length = %d, %v", n, err)
	}
	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("the bucket saw %d requests, want the put and the length", len(reqs))
	}
	for _, r := range reqs {
		if r.KeyID != fakeKeyID || r.Region != "garage" || len(r.Checksums) != 0 {
			t.Errorf("%s %s: key %q, region %q, checksums %v", r.Method, r.Path, r.KeyID, r.Region, r.Checksums)
		}
	}
	// The store's own transport obeys no proxy, and the standard one would.
	if s3.Transport().Proxy != nil {
		t.Error("the store's transport has a proxy setting")
	}
	if http.DefaultTransport.(*http.Transport).Proxy == nil {
		t.Error("the control: the standard transport has no proxy setting to differ from")
	}
}

// TestABucketThatOffersHTTP2: the store speaks HTTP/1.1 to it all the same,
// a connection a transfer.
func TestABucketThatOffersHTTP2(t *testing.T) {
	var mu sync.Mutex
	var spoke []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		spoke = append(spoke, r.Proto)
		mu.Unlock()
		w.Header().Set("Content-Length", "3")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	trusted := x509.NewCertPool()
	trusted.AddCert(srv.Certificate())
	ask := func(tr *http.Transport) string {
		t.Helper()
		tr.TLSClientConfig = &tls.Config{RootCAs: trusted}
		t.Cleanup(tr.CloseIdleConnections)
		s := store(t, s3.Config{Endpoint: srv.URL, Region: "garage", Bucket: fakeName, KeyID: fakeKeyID, Secret: fakeSecret, PathStyle: true, Transport: tr})
		if n, err := s.Length(context.Background(), "a"); err != nil || n != 3 {
			t.Fatalf("Length = %d, %v", n, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return spoke[len(spoke)-1]
	}
	if got := ask(s3.Transport()); got != "HTTP/1.1" {
		t.Errorf("the store spoke %s to a bucket that offers HTTP/2, want HTTP/1.1", got)
	}
	both := s3.Transport()
	both.Protocols.SetHTTP2(true)
	if got := ask(both); got != "HTTP/2.0" {
		t.Errorf("the control: a transport that may speak HTTP/2 spoke %s, so the bucket did not offer it", got)
	}
}

// counted counts the requests that pass, and answers each with status.
type counted struct {
	mu     sync.Mutex
	n      int
	status int
	code   string
}

func (c *counted) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
	}
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return canned(req, c.status, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>`+c.code+`</Code><Message>no</Message></Error>`, nil), nil
}

func canned(req *http.Request, status int, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	header.Set("Content-Type", "application/xml")
	return &http.Response{
		Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), StatusCode: status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

// TestACallIsTriedTwiceAtMost: a failure that may pass is tried once more,
// and one that will not is not tried again.
func TestACallIsTriedTwiceAtMost(t *testing.T) {
	t.Setenv("AWS_MAX_ATTEMPTS", "9")
	_, c := served(t)
	for _, tc := range []struct {
		status int
		code   string
		tries  int
	}{
		{http.StatusInternalServerError, "InternalError", s3.Attempts},
		{http.StatusServiceUnavailable, "ServiceUnavailable", s3.Attempts},
		{http.StatusForbidden, "AccessDenied", 1},
	} {
		tr := &counted{status: tc.status, code: tc.code}
		c.Transport = tr
		err := store(t, c).Put(context.Background(), "a", []byte("the body"))
		if err == nil || tr.n != tc.tries {
			t.Errorf("a bucket that answers %d: %v after %d tries, want an error after %d", tc.status, err, tr.n, tc.tries)
		}
	}
	if s3.Attempts != 2 {
		t.Errorf("a call is tried %d times", s3.Attempts)
	}
}

// TestTheConfigIsChecked: a store is made only of a whole configuration,
// and what it says of a bad one names no secret.
func TestTheConfigIsChecked(t *testing.T) {
	good := s3.Config{Endpoint: "https://bucket.example.com", Region: "auto", Bucket: "drive", KeyID: fakeKeyID, Secret: fakeSecret}
	if _, err := s3.New(good); err != nil {
		t.Fatalf("the control: %v", err)
	}
	for name, change := range map[string]func(*s3.Config){
		"no endpoint":                func(c *s3.Config) { c.Endpoint = "" },
		"an endpoint with no scheme": func(c *s3.Config) { c.Endpoint = "bucket.example.com" },
		"another scheme":             func(c *s3.Config) { c.Endpoint = "ftp://bucket.example.com" },
		"an endpoint with a path":    func(c *s3.Config) { c.Endpoint = "https://bucket.example.com/drive" },
		"an endpoint with a user":    func(c *s3.Config) { c.Endpoint = "https://user:" + fakeSecret + "@bucket.example.com" },
		"an endpoint with a query":   func(c *s3.Config) { c.Endpoint = "https://bucket.example.com?x=1" },
		"not an address":             func(c *s3.Config) { c.Endpoint = "https://bucket example" },
		"no region":                  func(c *s3.Config) { c.Region = "" },
		"no bucket":                  func(c *s3.Config) { c.Bucket = "" },
		"no key":                     func(c *s3.Config) { c.KeyID = "" },
		"no secret":                  func(c *s3.Config) { c.Secret = "" },
		"a page below none":          func(c *s3.Config) { c.Page = -1 },
		"a page above the most":      func(c *s3.Config) { c.Page = 1001 },
	} {
		c := good
		change(&c)
		s, err := s3.New(c)
		if err == nil || s != nil {
			t.Errorf("%s: a store was made", name)
		} else if strings.Contains(err.Error(), fakeSecret) {
			t.Errorf("%s: the error names the secret", name)
		}
	}
	for _, endpoint := range []string{"http://127.0.0.1:3900", "https://bucket.example.com/", "https://bucket.example.com:8443"} {
		c := good
		c.Endpoint = endpoint
		if _, err := s3.New(c); err != nil {
			t.Errorf("%s: %v", endpoint, err)
		}
	}
}

// TestAnErrorNamesNoSecret: what a failed call says holds the bucket's word
// and the object's name, and never the secret.
func TestAnErrorNamesNoSecret(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	wrong := c
	wrong.KeyID = "GKsomeoneelse"
	away := c
	away.Endpoint = nowhere(t)
	for name, s := range map[string]*s3.Store{"a bucket that refuses the key": store(t, wrong), "a bucket out of reach": store(t, away)} {
		for what, err := range map[string]error{
			"Put":    s.Put(ctx, "a", []byte("x")),
			"Remove": s.Remove(ctx, "a"),
			"Length": func() error { _, err := s.Length(ctx, "a"); return err }(),
		} {
			switch {
			case err == nil:
				t.Errorf("%s: %s was done", name, what)
			case strings.Contains(err.Error(), fakeSecret):
				t.Errorf("%s: %s names the secret: %v", name, what, err)
			case errors.Is(err, storage.ErrNoObject):
				t.Errorf("%s: %s says there is no object", name, what)
			}
		}
	}
}

// TestACallEndsWithItsContext: a call whose context is over is not made,
// and says so.
func TestACallEndsWithItsContext(t *testing.T) {
	f, c := served(t)
	s := store(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Put(ctx, "a", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put with a context that is over: %v", err)
	}
	if reqs := f.requests(); len(reqs) != 0 {
		t.Fatalf("the bucket was asked: %v", reqs)
	}
	if _, err := s.Length(context.Background(), "a"); !errors.Is(err, storage.ErrNoObject) {
		t.Fatalf("the object after it: %v, want ErrNoObject", err)
	}
}

// TestAnUploadOfNoPart is not finished, and the bucket is not asked to.
func TestAnUploadOfNoPart(t *testing.T) {
	ctx := context.Background()
	f, c := served(t)
	s := store(t, c)
	u, err := s.Begin(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f.requests()
	if err := u.Finish(ctx); err == nil {
		t.Fatal("an upload of no part was finished")
	}
	if reqs := f.requests(); len(reqs) != 0 {
		t.Fatalf("the bucket was asked: %v", reqs)
	}
	if err := u.Abort(ctx); err != nil {
		t.Fatal(err)
	}
}

// rewritten passes requests on and changes the answers that change wants
// changed.
type rewritten struct {
	next   http.RoundTripper
	change func(req *http.Request, res *http.Response) *http.Response
}

func (r rewritten) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := r.next.RoundTrip(req)
	if err != nil {
		return res, err
	}
	return r.change(req, res), nil
}

// TestTheLengthIsNotBelievedAtOnce: "no such object" is the bucket's answer
// to two questions. When the second finds the object, or fails, the first
// was not the truth.
func TestTheLengthIsNotBelievedAtOnce(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	plain := store(t, c)
	if err := plain.Put(ctx, "abcd", []byte("four")); err != nil {
		t.Fatal(err)
	}
	// An object whose name begins with the one asked for is another object.
	if _, err := plain.Length(ctx, "abc"); !errors.Is(err, storage.ErrNoObject) {
		t.Errorf("an object that is not there, beside one whose name begins with its name: %v, want ErrNoObject", err)
	}
	// The first question answered wrongly: the second finds the object.
	blind := c
	blind.Transport = rewritten{next: s3.Transport(), change: func(req *http.Request, res *http.Response) *http.Response {
		if req.Method != http.MethodHead {
			return res
		}
		_ = res.Body.Close()
		return canned(req, http.StatusNotFound, "", nil)
	}}
	if n, err := store(t, blind).Length(ctx, "abcd"); err != nil || n != 4 {
		t.Errorf("an object the first answer missed: %d, %v; want its 4 bytes", n, err)
	}
	// The second question fails: nothing is known.
	broken := c
	broken.Transport = rewritten{next: s3.Transport(), change: func(req *http.Request, res *http.Response) *http.Response {
		_ = res.Body.Close()
		if req.Method == http.MethodHead {
			return canned(req, http.StatusNotFound, "", nil)
		}
		return canned(req, http.StatusInternalServerError, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>InternalError</Code><Message>no</Message></Error>`, nil)
	}}
	if _, err := store(t, broken).Length(ctx, "abcd"); err == nil || errors.Is(err, storage.ErrNoObject) {
		t.Errorf("a second answer that failed: %v, want an error that is not ErrNoObject", err)
	}
	// A length that fails for another reason is asked once.
	denied := &counted{status: http.StatusForbidden, code: "AccessDenied"}
	refused := c
	refused.Transport = denied
	if _, err := store(t, refused).Length(ctx, "abcd"); err == nil || errors.Is(err, storage.ErrNoObject) || denied.n != 1 {
		t.Errorf("a length that is refused: %v after %d requests", err, denied.n)
	}
}

// closing notes whether a body was closed.
type closing struct {
	io.ReadCloser
	closed *bool
}

func (c closing) Close() error { *c.closed = true; return c.ReadCloser.Close() }

// TestAnAnswerThatIsNotTheRange: a bucket that sends the whole object, or
// another range than the one asked for, did not answer. Its bytes are not
// given to the caller as if it had.
func TestAnAnswerThatIsNotTheRange(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	if err := store(t, c).Put(ctx, "a", bytes.Repeat([]byte("0123456789"), 10)); err != nil {
		t.Fatal(err)
	}
	for name, header := range map[string]string{
		"the whole object, with no range": "",
		"another start":                   "bytes 1-19/100",
		"a shorter range":                 "bytes 10-18/100",
		"a length that is not a number":   "bytes 10-19/*",
		"not bytes":                       "items 10-19/100",
	} {
		closed := false
		odd := c
		odd.Transport = rewritten{next: s3.Transport(), change: func(_ *http.Request, res *http.Response) *http.Response {
			res.Header.Del("Content-Range")
			if header != "" {
				res.Header.Set("Content-Range", header)
			}
			res.Body = closing{res.Body, &closed}
			return res
		}}
		body, _, err := store(t, odd).Read(ctx, "a", 10, 20)
		if err == nil || body != nil || errors.Is(err, storage.ErrNoRange) || errors.Is(err, storage.ErrNoObject) {
			t.Errorf("%s: %v; want an error of its own and no body", name, err)
		}
		if !closed {
			t.Errorf("%s: the answer's body was left open", name)
		}
	}
	for _, tc := range []struct {
		header   string
		from, to int64
		length   int64
	}{
		{"bytes 0-9/100", 0, 10, 100},
		{"bytes 90-99/100", 90, 100, 100},
		{"bytes 90-99/100", 90, 500, 100}, // cut at the end
		{"bytes 0-0/1", 0, 1, 1},
	} {
		if n, err := s3.Answered(tc.header, tc.from, tc.to); err != nil || n != tc.length {
			t.Errorf("Answered(%q, %d, %d) = %d, %v; want %d", tc.header, tc.from, tc.to, n, err, tc.length)
		}
	}
	for _, tc := range []struct {
		header   string
		from, to int64
	}{
		{"", 0, 10}, {"bytes", 0, 10}, {"bytes 0-9", 0, 10}, {"bytes 0/100", 0, 10}, {"bytes a-9/100", 0, 10}, {"bytes 0-b/100", 0, 10},
		{"bytes 0-9/100", 1, 10}, {"bytes 0-9/100", 0, 11}, {"bytes 0-9/100", 0, 9}, {"0-9/100", 0, 10},
	} {
		if n, err := s3.Answered(tc.header, tc.from, tc.to); err == nil {
			t.Errorf("Answered(%q, %d, %d) = %d; want an error", tc.header, tc.from, tc.to, n)
		}
	}
	// A range of no bytes is not asked for at all.
	f, c := served(t)
	for _, r := range [][2]int64{{5, 5}, {6, 5}, {-1, 5}} {
		if _, _, err := store(t, c).Read(ctx, "a", r[0], r[1]); !errors.Is(err, storage.ErrNoRange) {
			t.Errorf("bytes %d to %d: %v, want ErrNoRange", r[0], r[1], err)
		}
	}
	if reqs := f.requests(); len(reqs) != 0 {
		t.Errorf("the bucket was asked for a range of no bytes: %v", reqs)
	}
}

// TestAListThatDoesNotSayWhereItGoesOn: a bucket that says there is more
// and not where. For uploads the list goes on after the last one it gave;
// with nothing to go on from, the list fails. It never ends as if it were
// whole.
func TestAListThatDoesNotSayWhereItGoesOn(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	var asked []string
	answers := func(body string) s3.Config {
		odd := c
		odd.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
			asked = append(asked, req.URL.RawQuery)
			return canned(req, http.StatusOK, xmlHead+body, nil), nil
		})
		return odd
	}
	more := store(t, answers(`<ListMultipartUploadsResult><IsTruncated>true</IsTruncated><Upload><Key>a</Key><UploadId>1</UploadId></Upload><Upload><Key>b &amp; c</Key><UploadId>2=3</UploadId></Upload></ListMultipartUploadsResult>`))
	page, next, err := more.Unfinished(ctx, "")
	if err != nil || len(page) != 2 || next == "" {
		t.Fatalf("a page that does not say where it goes on: %v, %q, %v; want its two uploads and a place", page, next, err)
	}
	asked = nil
	if _, _, err := more.Unfinished(ctx, next); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 {
		t.Fatalf("the next page took %d requests", len(asked))
	}
	if q, err := url.ParseQuery(asked[0]); err != nil || q.Get("key-marker") != "b & c" || q.Get("upload-id-marker") != "2=3" {
		t.Errorf("the next page was asked for with %q; want it to go on after the last upload, b & c and 2=3", asked[0])
	}
	none := store(t, answers(`<ListMultipartUploadsResult><IsTruncated>true</IsTruncated></ListMultipartUploadsResult>`))
	if page, next, err := none.Unfinished(ctx, ""); err == nil {
		t.Errorf("more uploads, none listed and no place to go on from: %v, %q; want an error", page, next)
	}
	objects := store(t, answers(`<ListBucketResult><IsTruncated>true</IsTruncated><Contents><Key>a</Key><Size>1</Size></Contents></ListBucketResult>`))
	if page, next, err := objects.Objects(ctx, ""); err == nil {
		t.Errorf("more objects and no place to go on from: %v, %q; want an error", page, next)
	}
	// A place that no list gave is refused before the bucket is asked.
	asked = nil
	for _, after := range []string{"%zz", "upload=1", "nothing"} {
		if _, _, err := more.Unfinished(ctx, after); err == nil {
			t.Errorf("Unfinished(%q) was answered", after)
		}
	}
	if len(asked) != 0 {
		t.Errorf("the bucket was asked from a place no list gave: %q", asked)
	}
}

const xmlHead = `<?xml version="1.0" encoding="UTF-8"?>`

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestAPartIsNotCopied: the store sends a part from where it lies. Eight
// parts of the real size cost less memory than one of them, so what an
// upload holds is the one part its sender holds.
func TestAPartIsNotCopied(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	var sent int64
	c.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			n, _ := io.Copy(io.Discard, req.Body)
			sent += n
			_ = req.Body.Close()
		}
		if req.URL.Query().Has("uploads") {
			return canned(req, http.StatusOK, xmlHead+`<InitiateMultipartUploadResult><UploadId>an-upload</UploadId></InitiateMultipartUploadResult>`, nil), nil
		}
		return canned(req, http.StatusOK, "", http.Header{"Etag": {`"a-part"`}}), nil
	})
	u, err := store(t, c).Begin(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	const parts = 8
	part := make([]byte, 8<<20+32)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for n := 1; n <= parts; n++ {
		if err := u.Part(ctx, n, part); err != nil {
			t.Fatalf("Part %d: %v", n, err)
		}
	}
	runtime.ReadMemStats(&after)
	if sent != int64(parts*len(part)) {
		t.Fatalf("the control: %d bytes were sent, want %d parts of %d", sent, parts, len(part))
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > uint64(len(part)) {
		t.Errorf("sending %d parts of %d bytes allocated %d bytes: more than one part", parts, len(part), got)
	} else {
		t.Logf("sending %d parts of %d bytes allocated %d bytes, %.1f%% of what was sent", parts, len(part), got, 100*float64(got)/float64(parts*len(part)))
	}
}

// TestABucketThatNamesNothing: an upload with no name, and a part with
// none, are failures: the store could not finish either.
func TestABucketThatNamesNothing(t *testing.T) {
	ctx := context.Background()
	_, c := served(t)
	nameless := c
	nameless.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		return canned(req, http.StatusOK, xmlHead+`<InitiateMultipartUploadResult><Bucket>drive</Bucket><Key>a</Key></InitiateMultipartUploadResult>`, nil), nil
	})
	if u, err := store(t, nameless).Begin(ctx, "a"); err == nil {
		t.Errorf("an upload with no name was begun: %v", u)
	}
	untagged := c
	untagged.Transport = rewritten{next: s3.Transport(), change: func(req *http.Request, res *http.Response) *http.Response {
		if req.Method == http.MethodPut {
			res.Header.Del("ETag")
		}
		return res
	}}
	s := store(t, untagged)
	u, err := s.Begin(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u.Abort(ctx) }()
	if err := u.Part(ctx, 1, []byte("x")); err == nil {
		t.Error("a part the bucket did not name was taken")
	}
	// It was not counted: the same part is still the next.
	if err := u.Part(ctx, 2, []byte("x")); !errors.Is(err, storage.ErrOrder) {
		t.Errorf("part 2 after a part 1 that failed: %v, want ErrOrder", err)
	}
}

// TestABucketThatKeepsOldVersions: a removal that only hid the object is not
// one, although the bucket then says that it holds no such object. So it is
// at every removal, and also after the versions were turned off again. A
// bucket that names a version and hides nothing is believed.
func TestABucketThatKeepsOldVersions(t *testing.T) {
	ctx := context.Background()
	f, c := served(t)
	s := store(t, c)
	put := func(object string) {
		t.Helper()
		if err := s.Put(ctx, object, []byte("bytes")); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(to string) { f.mu.Lock(); f.versions = to; f.mu.Unlock() }

	put("before")
	if err := s.Remove(ctx, "before"); err != nil {
		t.Fatalf("a bucket that keeps none: %v", err)
	}
	put("a") // and versions are turned on after it
	turn("Enabled")
	for _, when := range []string{"the first removal", "the next", "versions turned off again"} {
		if when == "versions turned off again" {
			turn("Suspended")
		}
		if err := s.Remove(ctx, "a"); !errors.Is(err, storage.ErrKeepsOld) {
			t.Errorf("%s: %v, want ErrKeepsOld", when, err)
		}
		if _, err := s.Length(ctx, "a"); !errors.Is(err, storage.ErrNoObject) {
			t.Errorf("%s: its length: %v, want ErrNoObject: the bucket hides it", when, err)
		}
		if n := len(f.old["a"]); n != 1 {
			t.Errorf("%s: the bucket holds %d old versions, want 1", when, n)
		}
	}

	c.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		return canned(req, http.StatusNoContent, "", http.Header{"X-Amz-Version-Id": {"v1"}, "X-Amz-Delete-Marker": {"false"}}), nil
	})
	if err := store(t, c).Remove(ctx, "a"); err != nil {
		t.Errorf("a version named and nothing hidden: %v", err)
	}
}
