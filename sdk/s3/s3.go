// Package s3 keeps the drive's contents in an S3-compatible bucket. It is
// the one implementation of storage.Store, and the one place that speaks
// the protocol: the calls are the AWS SDK for Go v2's, and no other package
// imports it.
//
// Everything is given explicitly: the endpoint, the region, the bucket, the
// key, and how the bucket is addressed. Nothing is read from the
// environment, from a shared configuration file or from a proxy setting. A
// request carries a checksum only where the protocol requires one, and a
// call is tried twice at most.
//
// What a bucket does at the edges is written from what Garage v2.6.0 did on
// a test host, and checked there again by the conformance suite.
//
// Decision: docs/decisions/drive.md#where-contents-are-kept
package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"

	"github.com/yongjohnlee80/autopanel/core/drive/storage"
)

// Config says where the bucket is and who asks.
type Config struct {
	// Endpoint is the address the bucket is served at: a scheme and a host,
	// with a port if it has one.
	Endpoint string
	Region   string
	Bucket   string
	KeyID    string
	Secret   string
	// PathStyle: the bucket is the first part of the path, not a name under
	// the endpoint's host.
	PathStyle bool
	// Page is how many entries a page of a list holds; 0 is the bucket's
	// own size, and 1000 the most a bucket gives.
	Page int
	// Transport carries the requests. nil is the store's own, which obeys no
	// proxy setting.
	Transport http.RoundTripper
}

// attempts is how often one call is tried: once more after a failure that
// may pass.
const attempts = 2

// Store is a bucket reached over S3.
type Store struct {
	client *awss3.Client
	bucket string
	page   int32
}

// New is the bucket c names. It asks the bucket nothing.
func New(c Config) (*Store, error) {
	u, err := url.Parse(c.Endpoint)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "":
		return nil, errors.New("drive storage: the endpoint is not an http or https address of a host")
	case c.Region == "" || c.Bucket == "" || c.KeyID == "" || c.Secret == "":
		return nil, errors.New("drive storage: the region, the bucket and the key are all required")
	case c.Page < 0 || c.Page > 1000:
		return nil, errors.New("drive storage: a page holds 1 to 1000 entries")
	}
	rt := c.Transport
	if rt == nil {
		rt = transport()
	}
	client := awss3.New(awss3.Options{
		Region:                     c.Region,
		BaseEndpoint:               aws.String(c.Endpoint),
		UsePathStyle:               c.PathStyle,
		Credentials:                credentials.NewStaticCredentialsProvider(c.KeyID, c.Secret, ""),
		HTTPClient:                 &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, // a bucket is where it was said to be
		RetryMaxAttempts:           attempts,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		Logger:                     logging.Nop{},
	})
	return &Store{client: client, bucket: c.Bucket, page: int32(c.Page)}, nil
}

// transport is the store's own way to the bucket: to the address it was
// given and no other, so no proxy of the environment's is obeyed. A call's
// time is its context's; only reaching the bucket has a time of its own.
//
// It speaks HTTP/1.1, a connection a transfer, also to a bucket that offers
// HTTP/2: what a transfer holds is its part and the socket's buffers, and
// one slow transfer does not hold up another.
func transport() *http.Transport {
	only := new(http.Protocols)
	only.SetHTTP1(true)
	return &http.Transport{
		Protocols:             only,
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
	}
}

// code is the bucket's own word for why it refused, or "" when the error is
// not the bucket's answer.
func code(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func failed(what, object string, err error) error {
	return fmt.Errorf("drive storage: %s %s: %w", what, object, err)
}

func (s *Store) Put(ctx context.Context, object string, body []byte) error {
	_, err := s.client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: &s.bucket, Key: &object,
		Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body))),
	})
	if err != nil {
		return failed("put", object, err)
	}
	return nil
}

func (s *Store) Begin(ctx context.Context, object string) (storage.Upload, error) {
	out, err := s.client.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{Bucket: &s.bucket, Key: &object})
	if err != nil {
		return nil, failed("begin", object, err)
	}
	if aws.ToString(out.UploadId) == "" {
		return nil, failed("begin", object, errors.New("the bucket named no upload"))
	}
	return &upload{s: s, object: object, id: *out.UploadId}, nil
}

func (s *Store) Read(ctx context.Context, object string, from, to int64) (io.ReadCloser, int64, error) {
	if from < 0 || from >= to {
		return nil, 0, storage.ErrNoRange
	}
	out, err := s.client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: &s.bucket, Key: &object,
		Range: aws.String("bytes=" + strconv.FormatInt(from, 10) + "-" + strconv.FormatInt(to-1, 10)),
	})
	switch code(err) {
	case "NoSuchKey":
		return nil, 0, storage.ErrNoObject
	case "InvalidRange":
		return nil, 0, storage.ErrNoRange
	}
	if err != nil {
		return nil, 0, failed("read", object, err)
	}
	length, err := answered(aws.ToString(out.ContentRange), from, to)
	if err != nil {
		_ = out.Body.Close()
		return nil, 0, failed("read", object, err)
	}
	return out.Body, length, nil
}

// answered reads a Content-Range header, "bytes 0-9/100", and answers the
// object's length. A bucket that sent the whole object, or another range
// than the one asked for, did not answer the question.
func answered(header string, from, to int64) (length int64, err error) {
	span, total, ok := strings.Cut(strings.TrimPrefix(header, "bytes "), "/")
	first, last, ok2 := strings.Cut(span, "-")
	a, errA := strconv.ParseInt(first, 10, 64)
	b, errB := strconv.ParseInt(last, 10, 64)
	n, errN := strconv.ParseInt(total, 10, 64)
	switch {
	case !strings.HasPrefix(header, "bytes ") || !ok || !ok2 || errA != nil || errB != nil || errN != nil:
		return 0, fmt.Errorf("the bucket did not answer with the range asked for (Content-Range %q)", header)
	case a != from || b != min(to, n)-1:
		return 0, fmt.Errorf("the bucket answered bytes %d to %d of %d; bytes %d to %d were asked for", a, b, n, from, to-1)
	}
	return n, nil
}

// Length asks for the object's length. When the bucket answers that there
// is no such object, it is asked once more, in another way, before that is
// believed: the first answer has no body, and a bucket that is not there
// gives the same one.
func (s *Store) Length(ctx context.Context, object string) (int64, error) {
	out, err := s.client.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: &s.bucket, Key: &object})
	if err == nil {
		return aws.ToInt64(out.ContentLength), nil
	}
	var none *types.NotFound
	if !errors.As(err, &none) && code(err) != "NotFound" && code(err) != "NoSuchKey" {
		return 0, failed("length", object, err)
	}
	list, err := s.client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &object, MaxKeys: aws.Int32(1)})
	if err != nil {
		return 0, failed("length", object, err)
	}
	for _, o := range list.Contents {
		if aws.ToString(o.Key) == object {
			return aws.ToInt64(o.Size), nil
		}
	}
	return 0, storage.ErrNoObject
}

// Remove deletes the object, and believes it only of a bucket that keeps no
// versions. One that does, or once did, puts a delete marker over the object
// and says so in its answer, at every delete: no other question is needed,
// nor a right to ask one. A version's name in the answer proves nothing.
func (s *Store) Remove(ctx context.Context, object string) error {
	out, err := s.client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &s.bucket, Key: &object})
	if err != nil {
		return failed("remove", object, err)
	}
	if aws.ToBool(out.DeleteMarker) {
		return failed("remove", object, storage.ErrKeepsOld)
	}
	return nil
}

// Where a page of unfinished uploads goes on from is the bucket's own: an
// object's name and an upload, or the name alone. Both are kept, in one
// string, and given back as they came.
const (
	markKey    = "key"
	markUpload = "upload"
)

func (s *Store) Unfinished(ctx context.Context, after string) ([]storage.Unfinished, string, error) {
	in := &awss3.ListMultipartUploadsInput{Bucket: &s.bucket}
	if s.page > 0 {
		in.MaxUploads = aws.Int32(s.page)
	}
	if after != "" {
		mark, err := url.ParseQuery(after)
		if err != nil || !mark.Has(markKey) {
			return nil, "", errors.New("drive storage: not a place a list of uploads goes on from")
		}
		in.KeyMarker = aws.String(mark.Get(markKey))
		if mark.Has(markUpload) {
			in.UploadIdMarker = aws.String(mark.Get(markUpload))
		}
	}
	out, err := s.client.ListMultipartUploads(ctx, in)
	if err != nil {
		return nil, "", fmt.Errorf("drive storage: list the unfinished uploads: %w", err)
	}
	page := make([]storage.Unfinished, 0, len(out.Uploads))
	for _, u := range out.Uploads {
		page = append(page, storage.Unfinished{Object: aws.ToString(u.Key), Upload: aws.ToString(u.UploadId), Begun: aws.ToTime(u.Initiated)})
	}
	if !aws.ToBool(out.IsTruncated) {
		return page, "", nil
	}
	next := url.Values{}
	switch {
	case aws.ToString(out.NextKeyMarker) != "":
		next.Set(markKey, *out.NextKeyMarker)
		if aws.ToString(out.NextUploadIdMarker) != "" {
			next.Set(markUpload, *out.NextUploadIdMarker)
		}
	case len(page) > 0:
		// A bucket that says there is more and not where: go on after the
		// last upload it listed.
		next.Set(markKey, page[len(page)-1].Object)
		next.Set(markUpload, page[len(page)-1].Upload)
	default:
		return nil, "", errors.New("drive storage: the bucket says there are more unfinished uploads and not where")
	}
	return page, next.Encode(), nil
}

func (s *Store) AbortUpload(ctx context.Context, object, id string) error {
	_, err := s.client.AbortMultipartUpload(ctx, &awss3.AbortMultipartUploadInput{Bucket: &s.bucket, Key: &object, UploadId: &id})
	if err != nil && code(err) != "NoSuchUpload" {
		return failed("abort the upload of", object, err)
	}
	return nil
}

func (s *Store) Objects(ctx context.Context, after string) ([]string, string, error) {
	in := &awss3.ListObjectsV2Input{Bucket: &s.bucket}
	if s.page > 0 {
		in.MaxKeys = aws.Int32(s.page)
	}
	if after != "" {
		in.ContinuationToken = &after
	}
	out, err := s.client.ListObjectsV2(ctx, in)
	if err != nil {
		return nil, "", fmt.Errorf("drive storage: list the objects: %w", err)
	}
	page := make([]string, 0, len(out.Contents))
	for _, o := range out.Contents {
		page = append(page, aws.ToString(o.Key))
	}
	if !aws.ToBool(out.IsTruncated) {
		return page, "", nil
	}
	if aws.ToString(out.NextContinuationToken) == "" {
		return nil, "", errors.New("drive storage: the bucket says there are more objects and not where")
	}
	return page, *out.NextContinuationToken, nil
}

// upload is one object being sent in parts. The bucket names each part it
// takes, and the finish gives the names back.
type upload struct {
	s      *Store
	object string
	id     string
	parts  []types.CompletedPart
}

func (u *upload) ID() string { return u.id }

func (u *upload) Part(ctx context.Context, n int, body []byte) error {
	if n != len(u.parts)+1 {
		return storage.ErrOrder
	}
	out, err := u.s.client.UploadPart(ctx, &awss3.UploadPartInput{
		Bucket: &u.s.bucket, Key: &u.object, UploadId: &u.id, PartNumber: aws.Int32(int32(n)),
		Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body))),
	})
	if err != nil {
		return failed("send a part of", u.object, err)
	}
	if aws.ToString(out.ETag) == "" {
		return failed("send a part of", u.object, errors.New("the bucket named no part"))
	}
	u.parts = append(u.parts, types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(int32(n))})
	return nil
}

func (u *upload) Finish(ctx context.Context) error {
	if len(u.parts) == 0 {
		return failed("finish", u.object, errors.New("no part was sent"))
	}
	_, err := u.s.client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket: &u.s.bucket, Key: &u.object, UploadId: &u.id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: u.parts},
	})
	if err != nil {
		return failed("finish", u.object, err)
	}
	return nil
}

func (u *upload) Abort(ctx context.Context) error { return u.s.AbortUpload(ctx, u.object, u.id) }
