package s3_test

import (
	"crypto/md5" //nolint:gosec // an ETag, as a bucket makes one
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// fakeBucket plays a bucket as Garage v2.6.0 behaved on a test host, for
// the calls the store makes: what it answers, with which status and which
// error, at each edge the store leans on. It checks no signature; a real
// bucket does, in the run against one.
//
//   - an upload that is finished or aborted is gone: a part, a finish or an
//     abort sent to it afterwards is NoSuchUpload (404);
//   - deleting an object that is not there succeeds;
//   - the length of an object that is not there is 404 with no body, and so
//     is the length of anything in a bucket that is not there;
//   - a range that ends past the end is cut there, and one that starts past
//     it is InvalidRange (416);
//   - a page of unfinished uploads that ends among one object's uploads goes
//     on from a key and an upload; one that ends between two objects, from a
//     key alone.
//
// In one thing it is stricter than that Garage, on purpose: every part of an
// upload but the last must be 5 MiB or more, which is the protocol's rule,
// and all of them of one size, which a stricter bucket asks. Garage finished
// two parts of 100 bytes. A store that passes here sends parts any of the
// three would take.
type fakeBucket struct {
	mu      sync.Mutex
	name    string
	keyID   string
	objects map[string][]byte
	uploads map[string]*fakeUpload // by id
	seq     int
	seen    []seenRequest

	// versions: "" for a bucket that never kept any, "Enabled", or
	// "Suspended", as the protocol says of each. Garage has only the first.
	versions string
	old      map[string][][]byte // the versions under a delete marker
}

type fakeUpload struct {
	key   string
	id    string
	begun time.Time
	parts map[int][]byte
}

// seenRequest is one request as it reached the bucket.
type seenRequest struct {
	Method, Path, Query string
	KeyID               string   // whose key signed it
	Region              string   // the region it was signed for
	Checksums           []string // the names of its checksum headers
	Payload             string   // x-amz-content-sha256: "a digest", or the word sent
}

func newFakeBucket(name, keyID string) *fakeBucket {
	return &fakeBucket{name: name, keyID: keyID, objects: map[string][]byte{}, uploads: map[string]*fakeUpload{}}
}

// requests answers what reached the bucket since the last call, and forgets
// it.
func (f *fakeBucket) requests() []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.seen
	f.seen = nil
	return out
}

func etag(b []byte) string {
	sum := md5.Sum(b) //nolint:gosec // an ETag
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

const xmlns = "http://s3.amazonaws.com/doc/2006-03-01/"

func refuse(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message><Resource>%s</Resource></Error>`, code, code, r.URL.Path)
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(v)
}

func (f *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()

	seen := seenRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Payload: r.Header.Get("X-Amz-Content-Sha256")}
	if len(seen.Payload) == 64 {
		seen.Payload = "a digest"
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=") {
		scope, _, _ := strings.Cut(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 Credential="), ",")
		if f := strings.Split(scope, "/"); len(f) == 5 {
			seen.KeyID, seen.Region = f[0], f[2]
		}
	}
	for name := range r.Header {
		if l := strings.ToLower(name); strings.HasPrefix(l, "x-amz-checksum") || l == "x-amz-sdk-checksum-algorithm" || l == "x-amz-trailer" || l == "content-md5" {
			seen.Checksums = append(seen.Checksums, l)
		}
	}
	sort.Strings(seen.Checksums)
	f.seen = append(f.seen, seen)

	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	switch {
	case seen.KeyID != f.keyID:
		refuse(w, r, http.StatusForbidden, "AccessDenied")
	case bucket != f.name:
		refuse(w, r, http.StatusNotFound, "NoSuchBucket")
	case key == "" && r.Method == http.MethodGet && q.Has("uploads"):
		f.listUploads(w, q)
	case key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2":
		f.listObjects(w, q)
	case key == "":
		refuse(w, r, http.StatusBadRequest, "InvalidRequest")
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.seq++
		u := &fakeUpload{key: key, id: fmt.Sprintf("%032x", f.seq), begun: time.Now().UTC(), parts: map[int][]byte{}}
		f.uploads[u.id] = u
		answer(w, http.StatusOK, struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			Xmlns    string   `xml:"xmlns,attr"`
			Bucket   string
			Key      string
			UploadId string
		}{Xmlns: xmlns, Bucket: bucket, Key: key, UploadId: u.id})
	case q.Has("uploadId"):
		u := f.uploads[q.Get("uploadId")]
		if u == nil || u.key != key {
			refuse(w, r, http.StatusNotFound, "NoSuchUpload")
			return
		}
		switch {
		case r.Method == http.MethodPut && q.Has("partNumber"):
			n, err := strconv.Atoi(q.Get("partNumber"))
			if err != nil || n < 1 || n > 10000 {
				refuse(w, r, http.StatusBadRequest, "InvalidArgument")
				return
			}
			u.parts[n] = body
			w.Header().Set("ETag", etag(body))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost:
			f.finish(w, r, u, body)
		case r.Method == http.MethodDelete:
			delete(f.uploads, u.id)
			w.WriteHeader(http.StatusNoContent)
		default:
			refuse(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed")
		}
	case r.Method == http.MethodPut:
		f.objects[key] = body
		w.Header().Set("ETag", etag(body))
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete:
		if o, ok := f.objects[key]; ok && f.versions == "Enabled" {
			if f.old == nil {
				f.old = map[string][][]byte{}
			}
			f.old[key] = append(f.old[key], o)
		}
		delete(f.objects, key)
		switch f.versions {
		case "Enabled":
			f.seq++
			w.Header().Set("X-Amz-Delete-Marker", "true")
			w.Header().Set("X-Amz-Version-Id", fmt.Sprintf("v%d", f.seq))
		case "Suspended":
			w.Header().Set("X-Amz-Delete-Marker", "true")
			w.Header().Set("X-Amz-Version-Id", "null")
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		f.get(w, r, key)
	default:
		refuse(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func (f *fakeBucket) finish(w http.ResponseWriter, r *http.Request, u *fakeUpload, body []byte) {
	var in struct {
		Part []struct {
			ETag       string
			PartNumber int
		}
	}
	if err := xml.Unmarshal(body, &in); err != nil || len(in.Part) == 0 {
		refuse(w, r, http.StatusBadRequest, "MalformedXML")
		return
	}
	var object []byte
	for i, p := range in.Part {
		have, ok := u.parts[p.PartNumber]
		switch {
		case !ok || etag(have) != p.ETag:
			refuse(w, r, http.StatusBadRequest, "InvalidPart")
			return
		case i > 0 && p.PartNumber <= in.Part[i-1].PartNumber:
			refuse(w, r, http.StatusBadRequest, "InvalidPartOrder")
			return
		case i < len(in.Part)-1 && len(have) < 5<<20:
			refuse(w, r, http.StatusBadRequest, "EntityTooSmall")
			return
		case i < len(in.Part)-1 && len(have) != len(u.parts[in.Part[0].PartNumber]):
			refuse(w, r, http.StatusBadRequest, "InvalidPart")
			return
		}
		object = append(object, have...)
	}
	f.objects[u.key] = object
	delete(f.uploads, u.id)
	answer(w, http.StatusOK, struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		Xmlns   string   `xml:"xmlns,attr"`
		Bucket  string
		Key     string
		ETag    string
	}{Xmlns: xmlns, Bucket: f.name, Key: u.key, ETag: etag(object)})
}

func (f *fakeBucket) get(w http.ResponseWriter, r *http.Request, key string) {
	o, ok := f.objects[key]
	if !ok {
		refuse(w, r, http.StatusNotFound, "NoSuchKey")
		return
	}
	w.Header().Set("ETag", etag(o))
	w.Header().Set("Accept-Ranges", "bytes")
	from, to, status := 0, len(o), http.StatusOK
	if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		first, last, _ := strings.Cut(spec, "-")
		a, errA := strconv.Atoi(first)
		b, errB := strconv.Atoi(last)
		if errA != nil || errB != nil || a > b || a >= len(o) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(o)))
			refuse(w, r, http.StatusRequestedRangeNotSatisfiable, "InvalidRange")
			return
		}
		from, to, status = a, min(b+1, len(o)), http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to-1, len(o)))
	}
	w.Header().Set("Content-Length", strconv.Itoa(to-from))
	w.WriteHeader(status)
	if r.Method == http.MethodGet {
		_, _ = w.Write(o[from:to])
	}
}

// most is how many entries a page holds: what was asked for, up to 1000.
func most(asked string) int {
	if n, err := strconv.Atoi(asked); err == nil && n > 0 && n < 1000 {
		return n
	}
	return 1000
}

func (f *fakeBucket) listUploads(w http.ResponseWriter, q map[string][]string) {
	get := func(name string) string {
		if v := q[name]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	all := make([]*fakeUpload, 0, len(f.uploads))
	for _, u := range f.uploads {
		all = append(all, u)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].key != all[j].key {
			return all[i].key < all[j].key
		}
		return all[i].id < all[j].id
	})
	type listed struct {
		Key       string
		UploadId  string
		Initiated string
	}
	out := struct {
		XMLName            xml.Name `xml:"ListMultipartUploadsResult"`
		Xmlns              string   `xml:"xmlns,attr"`
		Bucket             string
		NextKeyMarker      string `xml:",omitempty"`
		NextUploadIdMarker string `xml:",omitempty"`
		IsTruncated        bool
		Upload             []listed
	}{Xmlns: xmlns, Bucket: f.name}
	keyMark, idMark := get("key-marker"), get("upload-id-marker")
	for _, u := range all {
		switch {
		case keyMark == "":
		case u.key < keyMark, u.key == keyMark && idMark == "", u.key == keyMark && u.id <= idMark:
			continue
		}
		if len(out.Upload) == most(get("max-uploads")) {
			// The page is full and there is more. It goes on from the last
			// upload listed when the next one is of the same object, and from
			// that object's name alone when it is not.
			last := out.Upload[len(out.Upload)-1]
			out.IsTruncated, out.NextKeyMarker = true, last.Key
			if u.key == last.Key {
				out.NextUploadIdMarker = last.UploadId
			}
			break
		}
		out.Upload = append(out.Upload, listed{Key: u.key, UploadId: u.id, Initiated: u.begun.Format("2006-01-02T15:04:05.000Z")})
	}
	answer(w, http.StatusOK, out)
}

func (f *fakeBucket) listObjects(w http.ResponseWriter, q map[string][]string) {
	get := func(name string) string {
		if v := q[name]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	keys := make([]string, 0, len(f.objects))
	for k := range f.objects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	type listed struct {
		Key  string
		Size int
		ETag string
	}
	out := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Xmlns                 string   `xml:"xmlns,attr"`
		Name                  string
		Prefix                string
		KeyCount              int
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []listed
	}{Xmlns: xmlns, Name: f.name, Prefix: get("prefix")}
	// A token is the last key of the page before, behind a word of the
	// bucket's own: nothing a caller could have made up.
	after, _ := strings.CutPrefix(get("continuation-token"), "token-")
	for _, k := range keys {
		if !strings.HasPrefix(k, out.Prefix) || (after != "" && k <= after) {
			continue
		}
		if len(out.Contents) == most(get("max-keys")) {
			out.IsTruncated, out.NextContinuationToken = true, "token-"+out.Contents[len(out.Contents)-1].Key
			break
		}
		out.Contents = append(out.Contents, listed{Key: k, Size: len(f.objects[k]), ETag: etag(f.objects[k])})
	}
	out.KeyCount = len(out.Contents)
	answer(w, http.StatusOK, out)
}
