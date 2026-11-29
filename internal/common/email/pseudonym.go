package email

import (
	"crypto/hmac"
	"crypto/sha256"
	"strings"
)

// Pseudonymizer gives an address a keyed, non-reversible stand-in (ADR 0068 D12): the
// HMAC-SHA-256 of its canonical form under a key derived as HMAC-SHA-256(server secret,
// purpose label). Whoever reads a stand-in learns no address and cannot test a guess
// without the server secret, and the label keeps two purposes under one secret from
// sharing stand-ins. The phantom failed-login counter keys its rows with it; the
// sign-in rate limit keys its per-account buckets with it, so neither ever holds an
// address, plain or unsalted-hashed.
//
// The zero value is unusable; build one with [NewPseudonymizer].
type Pseudonymizer struct {
	key []byte
}

// NewPseudonymizer derives the stand-in key of one purpose. serverSecret is a
// server-only secret (never stored); label names the purpose and its version.
func NewPseudonymizer(serverSecret []byte, label string) Pseudonymizer {
	if len(serverSecret) == 0 {
		panic("email: NewPseudonymizer serverSecret required")
	}
	if label == "" {
		panic("email: NewPseudonymizer label required")
	}
	mac := hmac.New(sha256.New, serverSecret)
	mac.Write([]byte(label))
	return Pseudonymizer{key: mac.Sum(nil)}
}

// Of is the stand-in of a parsed address.
func (p Pseudonymizer) Of(a Address) []byte { return p.sum(a.String()) }

// OfInput is the stand-in of what a person typed: its address's stand-in when it
// parses (so " Alice@Example.com" and "alice@example.com" are one stand-in), otherwise
// the stand-in of the input trimmed and lowercased. Every input has one, so a caller
// that keys on it before the handler runs (a rate limit) treats addresses and
// non-addresses alike and reveals nothing about which inputs parse.
func (p Pseudonymizer) OfInput(raw string) []byte {
	if a, err := New(raw); err == nil {
		return p.Of(a)
	}
	return p.sum(raw)
}

func (p Pseudonymizer) sum(s string) []byte {
	if p.key == nil {
		panic("email: Pseudonymizer used without NewPseudonymizer")
	}
	mac := hmac.New(sha256.New, p.key)
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(s))))
	return mac.Sum(nil)
}
