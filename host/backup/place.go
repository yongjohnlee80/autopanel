// Package backup is the machine side of core/backup: the restic repository,
// and the unit that restic runs in, which sees what it copies and nothing else
// of the host.
//
// Decision: docs/decisions/backups.md
package backup

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// Place is where the repository is: a folder of this host, or a bucket.
type Place struct {
	Folder string `json:"folder,omitempty"`

	Endpoint string `json:"endpoint,omitempty"` // https://host[:port]
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"` // a folder in the bucket
	Region   string `json:"region,omitempty"`
}

// Remote is a bucket's credential.
type Remote struct {
	KeyID  string `json:"key_id"`
	Secret string `json:"secret"`
}

// A path goes into a unit's properties, where a space, a ':' and a '%' mean
// something.
var (
	pathRE   = regexp.MustCompile(`^(/[A-Za-z0-9._@+-]+)+$`)
	bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	prefixRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	regionRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	secretRE = regexp.MustCompile(`^[!-~]+$`)
)

var errPlace = errors.New("backup: no place for a repository")

// plainPath reports whether p can be bound into a unit as it is.
func plainPath(p string) bool { return pathRE.MatchString(p) && filepath.Clean(p) == p }

// Check refuses a place that cannot be one.
func (p Place) Check() error {
	if p.Folder != "" {
		if p.Endpoint+p.Bucket+p.Prefix+p.Region != "" {
			return fmt.Errorf("%w: a folder or a bucket, and not both", errPlace)
		}
		if !plainPath(p.Folder) {
			return fmt.Errorf("%w: %q: an absolute path of letters, digits and . _ @ + - alone", errPlace, p.Folder)
		}
		return nil
	}
	u, err := url.Parse(p.Endpoint)
	switch {
	case err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("%w: the bucket's address is https:// and its host's name", errPlace)
	case !bucketRE.MatchString(p.Bucket):
		return fmt.Errorf("%w: %q is no bucket's name", errPlace, p.Bucket)
	case p.Prefix != "" && (!prefixRE.MatchString(p.Prefix) || strings.Contains("/"+p.Prefix+"/", "/../") || strings.Contains("/"+p.Prefix+"/", "/./")):
		return fmt.Errorf("%w: %q is no folder in a bucket", errPlace, p.Prefix)
	case p.Region != "" && !regionRE.MatchString(p.Region):
		return fmt.Errorf("%w: %q is no region", errPlace, p.Region)
	}
	return nil
}

// String is the repository as restic names it.
func (p Place) String() string {
	if p.Folder != "" {
		return p.Folder
	}
	return "s3:" + strings.TrimSuffix(p.Endpoint+"/"+p.Bucket+"/"+p.Prefix, "/")
}

// file is the credential as the file that restic reads it from.
func (r Remote) file() ([]byte, error) {
	if !secretRE.MatchString(r.KeyID) || !secretRE.MatchString(r.Secret) {
		return nil, errors.New("backup: the bucket's credential is missing, or has a space or a line's end in it")
	}
	return []byte("[default]\naws_access_key_id = " + r.KeyID + "\naws_secret_access_key = " + r.Secret + "\n"), nil
}
