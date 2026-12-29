// Package license verifies Torqbit license tokens offline. The format and
// the states are described in docs/design/ee-boundary-and-license.md.
package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	prefix   = "torqbit-license-v1"
	maxToken = 16 << 10

	// GracePeriod is how long paid features keep working after expiry.
	GracePeriod = 14 * 24 * time.Hour
	// renewNotice is how long before expiry admins are told.
	renewNotice = 30 * 24 * time.Hour
)

// Feature is a paid feature. Names are part of issued licenses and must not
// be renamed.
type Feature string

// Known features.
const (
	SSO          Feature = "sso"
	SCIM         Feature = "scim"
	RBAC         Feature = "rbac"
	AuditLog     Feature = "audit_log"
	MultiCluster Feature = "multi_cluster"
	Alerts       Feature = "alerts"
	Chargeback   Feature = "chargeback"
)

var known = []Feature{SSO, SCIM, RBAC, AuditLog, MultiCluster, Alerts, Chargeback}

// License is the verified content of a token.
type License struct {
	ID        string         `json:"id"`
	KeyID     string         `json:"key_id"`
	Customer  string         `json:"customer"`
	Features  []Feature      `json:"features"` // known ones only, sorted
	Limits    map[string]int `json:"limits"`   // shown, not enforced
	IssuedAt  time.Time      `json:"issued_at"`
	NotBefore time.Time      `json:"not_before"` // IssuedAt when absent
	ExpiresAt time.Time      `json:"expires_at"`
}

// Errors never contain any part of the token, so they are safe to log.
var (
	errFormat    = errors.New("the text is not a Torqbit license")
	errTooLarge  = errors.New("the license is too large")
	errSignature = errors.New("the signature does not match")
	errContent   = errors.New("the license content is malformed")
	errFields    = errors.New("the license is missing required fields")
	errDates     = errors.New("the license dates are inconsistent")
)

// parse verifies a token with the given keys and decodes it. It does not
// look at the current time.
func parse(token string, keys map[string]ed25519.PublicKey) (*License, error) {
	token = strings.TrimSpace(token)
	if len(token) > maxToken {
		return nil, errTooLarge
	}
	parts := strings.Split(token, ".")
	// The base64 decoder skips line breaks; a token has exactly one spelling.
	if len(parts) != 3 || parts[0] != prefix || strings.ContainsAny(token, "\r\n") {
		return nil, errFormat
	}
	enc := base64.RawURLEncoding.Strict()
	payload, err1 := enc.DecodeString(parts[1])
	sig, err2 := enc.DecodeString(parts[2])
	if err1 != nil || err2 != nil || len(sig) != ed25519.SignatureSize {
		return nil, errFormat
	}
	// Nothing in the payload is read before the signature is verified, so
	// key_id cannot choose the key. There are only ever a few to try.
	signed := []byte(parts[0] + "." + parts[1])
	keyID, ok := "", false
	for id, k := range keys {
		if ed25519.Verify(k, signed, sig) {
			keyID, ok = id, true
			break
		}
	}
	if !ok {
		return nil, errSignature
	}

	var l License
	if err := json.Unmarshal(payload, &l); err != nil {
		return nil, errContent
	}
	if l.ID == "" || l.Customer == "" || l.Features == nil || l.IssuedAt.IsZero() || l.ExpiresAt.IsZero() {
		return nil, errFields
	}
	if l.KeyID != keyID {
		return nil, errContent
	}
	if l.NotBefore.IsZero() {
		l.NotBefore = l.IssuedAt
	}
	if !l.NotBefore.Before(l.ExpiresAt) {
		return nil, errDates
	}
	l.Features = slices.DeleteFunc(l.Features, func(f Feature) bool { return !slices.Contains(known, f) })
	slices.Sort(l.Features)
	l.Features = slices.Compact(l.Features)
	return &l, nil
}

// State says whether a license is in force.
type State string

// License states.
const (
	StateNone        State = "none"
	StateNotYetValid State = "not_yet_valid"
	StateValid       State = "valid"
	StateGrace       State = "grace"
	StateExpired     State = "expired"
	StateInvalid     State = "invalid"
)

func (l *License) state(now time.Time) State {
	switch {
	case now.Before(l.NotBefore):
		return StateNotYetValid
	case now.Before(l.ExpiresAt):
		return StateValid
	case now.Before(l.ExpiresAt.Add(GracePeriod)):
		return StateGrace
	default:
		return StateExpired
	}
}

// Status describes the license at one moment.
type Status struct {
	State   State
	License *License // nil when none or invalid
	// Problem says why the license file could not be used. With a License, it
	// is about a newer file, and the earlier license is still in use.
	Problem string
	// Notice is what an admin should know or do, if anything.
	Notice string
}
