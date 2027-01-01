package notice

import (
	"crypto/ed25519"
	"encoding/base64"
)

// published are the public keys a notice may be signed with, base64. A key is
// replaced by adding its successor here one release before that one signs, and
// taking the old one out once no release signs with it: two at the most.
//
// With none, no release publishes a notice and no host believes one.
var published = []string{
	"xOIYATobn9/fwEn74POm9zfeO3mMXSWR/V2fOA3l5ls=", // January 2027
}

// Keys are the public keys compiled in.
func Keys() []ed25519.PublicKey {
	var keys []ed25519.PublicKey
	for _, s := range published {
		if k, err := base64.StdEncoding.DecodeString(s); err == nil && len(k) == ed25519.PublicKeySize {
			keys = append(keys, k)
		}
	}
	return keys
}
