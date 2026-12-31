// Package notice is a release's notice: one small signed file published beside
// the tarballs. It says which version was released, which mail server that
// release pins, and what the project has to say. The core reads the newest one
// and believes it only when its signature holds.
//
// A notice is words. It names no file to fetch, no command to run and no
// address, so the most a false one could do is say something untrue; and a
// false one is not believed.
//
// Decision: docs/decisions/updates.md#a-notice-is-believed-only-when-its-signature-holds
package notice

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The bounds of a notice. One past any of them is dropped whole.
const (
	MaxBytes = 64 << 10
	MaxItems = 20
)

// The names of the two files a release publishes.
const (
	File    = "notice.json"
	SigFile = "notice.json.sig"
)

// Notice is what a release says.
type Notice struct {
	Version   string `json:"version"`    // the release it is published with: "v0.2.20"
	Published int64  `json:"published"`  // Unix seconds
	MailImage string `json:"mail_image"` // the mail server's image that release pins, by digest; shown, and decides nothing
	News      []Item `json:"news"`       // newest first
}

// Item is one item of the news.
type Item struct {
	Kind  string   `json:"kind"`  // "release", "security" or "changelog"
	Title string   `json:"title"` // one line
	Body  []string `json:"body"`  // plain lines; nothing in them is run, followed or read as markup
	At    int64    `json:"at"`    // when it was written, Unix seconds
}

var (
	// ErrSignature is a notice no known key signed.
	ErrSignature = errors.New("notice: no known key signed it")
	// ErrShape is a signed notice that is not one: past a bound, or of no release.
	ErrShape = errors.New("notice: it is not a release's notice")
)

// Verify answers the notice in raw when sig (base64) is a signature of exactly
// those bytes by one of keys. Nothing of raw is read before the signature holds.
func Verify(raw, sig []byte, keys []ed25519.PublicKey) (Notice, error) {
	if len(raw) > MaxBytes {
		return Notice{}, fmt.Errorf("%w: it is longer than %d bytes", ErrShape, MaxBytes)
	}
	s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(s) != ed25519.SignatureSize {
		return Notice{}, ErrSignature
	}
	for _, k := range keys {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, raw, s) {
			return parse(raw)
		}
	}
	return Notice{}, ErrSignature
}

// Sign answers raw's signature by key, as Verify reads it.
func Sign(raw []byte, key ed25519.PrivateKey) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, raw)) + "\n")
}

// Encode is the notice's file. It refuses a notice Verify would drop, so a
// release does not publish one that no host believes.
func Encode(n Notice) ([]byte, error) {
	raw, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("%w: it is longer than %d bytes", ErrShape, MaxBytes)
	}
	_, err = parse(raw)
	return raw, err
}

// parse reads a notice and checks its shape. A field it does not know is left
// alone: a later release may say more.
func parse(raw []byte) (Notice, error) {
	var n Notice
	if err := json.Unmarshal(raw, &n); err != nil {
		return Notice{}, fmt.Errorf("%w: %v", ErrShape, err)
	}
	switch {
	case !Released(n.Version):
		return Notice{}, fmt.Errorf("%w: its version is no release's", ErrShape)
	case n.Published <= 0:
		return Notice{}, fmt.Errorf("%w: it has no date", ErrShape)
	case len(n.News) > MaxItems:
		return Notice{}, fmt.Errorf("%w: it has more than %d items", ErrShape, MaxItems)
	}
	return n, nil
}

// After reports whether n replaces the notice held: the later by its date,
// then by its version. An equal one replaces nothing.
func (n Notice) After(held Notice) bool {
	if n.Published != held.Published {
		return n.Published > held.Published
	}
	return compare(n.Version, held.Version) > 0
}

// Newer reports whether release is a later version than running, what a
// binary says it is. A build between two releases, as git describes it
// ("v0.2.19-3-gabc123"), counts as the release it follows; a pre-release
// ("v0.2.20-rc1") comes before its release. A build that names no version is
// never behind: nothing is known of it.
func Newer(release, running string) bool {
	if !Released(release) {
		return false
	}
	base, rest, pre := strings.Cut(running, "-")
	if !Released(base) {
		return false
	}
	if c := compare(release, base); c != 0 {
		return c > 0
	}
	return pre && !sinceRelease(rest)
}

// sinceRelease reports whether rest, what follows a version and its dash, is
// git's own: "dirty", or "<commits>-g<hash>" with or without it.
func sinceRelease(rest string) bool {
	rest = strings.TrimSuffix(rest, "-dirty")
	if rest == "dirty" {
		return true
	}
	n, hash, ok := strings.Cut(rest, "-g")
	if _, err := strconv.ParseUint(n, 10, 32); err != nil || !ok || hash == "" {
		return false
	}
	return strings.Trim(hash, "0123456789abcdef") == ""
}

// Released reports whether v is a release's version: vX.Y.Z and nothing more.
func Released(v string) bool {
	_, ok := parts(v)
	return ok
}

func parts(v string) (p [3]uint64, ok bool) {
	rest, ok := strings.CutPrefix(v, "v")
	f := strings.Split(rest, ".")
	if !ok || len(f) != len(p) {
		return p, false
	}
	for i, s := range f {
		n, err := strconv.ParseUint(s, 10, 32) // digits only: it takes no sign
		if err != nil || (len(s) > 1 && s[0] == '0') {
			return p, false
		}
		p[i] = n
	}
	return p, true
}

// compare orders two releases' versions.
func compare(a, b string) int {
	x, _ := parts(a)
	y, _ := parts(b)
	for i := range x {
		switch {
		case x[i] > y[i]:
			return 1
		case x[i] < y[i]:
			return -1
		}
	}
	return 0
}
