package backup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"strings"
)

// letters are a recovery key's: no i, l, o or u, which are read for others.
var letters = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

const group = 4 // letters

// NewKey is 256 random bits, as a person can type them: thirteen groups of four
// with a hyphen between. The repository's key is the text, hyphens and all.
func NewKey() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // it never fails
	s := letters.EncodeToString(b[:])
	var out []string
	for ; len(s) > 0; s = s[min(group, len(s)):] {
		out = append(out, s[:min(group, len(s))])
	}
	return strings.Join(out, "-")
}

// LastGroup is what AutoPanel keeps of a recovery key: a hash of its last
// group, by which somebody can show that they have it. It does not help to
// guess the rest.
func LastGroup(key string) string {
	g := strings.ToLower(strings.TrimSpace(key))
	g = g[strings.LastIndexByte(g, '-')+1:]
	h := sha256.Sum256([]byte("autopanel recovery " + g))
	return hex.EncodeToString(h[:])
}
