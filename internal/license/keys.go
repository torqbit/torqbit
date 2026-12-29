package license

import (
	"crypto/ed25519"
	"encoding/base64"
)

// PLACEHOLDER: this is not a real signing key. Its private half was thrown
// away when it was generated, so no license verifies in builds that embed it.
// Replace it with the real public key, keyed by its key_id, and set
// placeholderKey to false. Never put a private key in this repository.
const placeholderKey = true

var publicKeys = map[string]ed25519.PublicKey{
	"placeholder": mustKey("YKUc4ibX+LnL1dW0EZn5nK+Ph6/LJLeje3VzcHDCR+c="),
}

func mustKey(s string) ed25519.PublicKey {
	k, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(k) != ed25519.PublicKeySize {
		panic("license: malformed embedded public key")
	}
	return k
}
