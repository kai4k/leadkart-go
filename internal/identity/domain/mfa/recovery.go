package mfa

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// recoveryAlphabet is base32's lower-case letters and digits 2-7: no 0/O or 1/l to misread.
const recoveryAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// recoveryHalf is the length of each half of a code (xxxxx-xxxxx: 50 bits).
const recoveryHalf = 5

// RecoveryCode is one single-use recovery code of a factor, kept only as an HMAC under the MFA key
// keyID names.
type RecoveryCode struct {
	keyID     string
	hmac      []byte
	createdAt time.Time
	usedAt    time.Time
	revokedAt time.Time
}

// UnmarshalRecoveryCodeFromDB rehydrates a stored code; usedAt and revokedAt are zero when unset.
func UnmarshalRecoveryCodeFromDB(keyID string, hmac []byte, createdAt, usedAt, revokedAt time.Time) RecoveryCode {
	return RecoveryCode{keyID: keyID, hmac: hmac, createdAt: createdAt.UTC(), usedAt: utcOrZero(usedAt), revokedAt: utcOrZero(revokedAt)}
}

// KeyID is the MFA key the HMAC was made under.
func (c RecoveryCode) KeyID() string { return c.keyID }

// HMAC is the code's HMAC (a copy).
func (c RecoveryCode) HMAC() []byte { return append([]byte(nil), c.hmac...) }

// CreatedAt is when the set was issued.
func (c RecoveryCode) CreatedAt() time.Time { return c.createdAt }

// UsedAt is when it was spent, zero while unused.
func (c RecoveryCode) UsedAt() time.Time { return c.usedAt }

// RevokedAt is when its set was replaced or its factor revoked, zero while live.
func (c RecoveryCode) RevokedAt() time.Time { return c.revokedAt }

// String names the code's key and state, never its HMAC.
func (c RecoveryCode) String() string {
	return fmt.Sprintf("mfa.RecoveryCode{key:%s live:%t hmac:[REDACTED]}", c.keyID, c.IsLive())
}

// GoString is [RecoveryCode.String].
func (c RecoveryCode) GoString() string { return c.String() }

// Format prints [RecoveryCode.String] for every verb.
func (c RecoveryCode) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, c.String()) }

// MarshalText is the code in a log line or a JSON body, without its HMAC (see [Factor.MarshalText]).
func (c RecoveryCode) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// IsLive reports whether it is neither used nor revoked.
func (c RecoveryCode) IsLive() bool { return c.usedAt.IsZero() && c.revokedAt.IsZero() }

func (c *RecoveryCode) revoke(now time.Time) {
	if c.IsLive() {
		c.revokedAt = now.UTC()
	}
}

// NewRecoveryCodes makes a set of [RecoveryCodeCount] distinct codes (xxxxx-xxxxx over [a-z2-7]) from
// rand, and their HMACs under the first MFA key, which keyID names. plain is shown once and never kept.
func NewRecoveryCodes(rand io.Reader, box SecretBox) (plain []string, keyID string, hashed [][]byte, err error) {
	seen := make(map[string]bool, RecoveryCodeCount)
	buf := make([]byte, 2*recoveryHalf)
	for len(plain) < RecoveryCodeCount {
		if _, err := io.ReadFull(rand, buf); err != nil {
			return nil, "", nil, fmt.Errorf("mfa: recovery code randomness: %w", err)
		}
		var b strings.Builder
		for i, v := range buf {
			if i == recoveryHalf {
				b.WriteByte('-')
			}
			b.WriteByte(recoveryAlphabet[v&31]) // 32 divides 256: uniform
		}
		code := b.String()
		if seen[code] {
			continue
		}
		seen[code] = true
		id, sum := box.MAC([]byte(normalizeRecoveryCode(code)))
		if keyID != "" && id != keyID {
			return nil, "", nil, fmt.Errorf("%w: the keyring changed while a set was made", ErrInvalidFactor)
		}
		keyID = id
		plain = append(plain, code)
		hashed = append(hashed, sum)
	}
	return plain, keyID, hashed, nil
}

// RecoveryCandidates is what a typed recovery code matches: its HMAC under every configured key, by
// key id. Case, spaces and the dash do not matter.
func RecoveryCandidates(typed string, box SecretBox) map[string][]byte {
	return box.MACAll([]byte(normalizeRecoveryCode(typed)))
}

func normalizeRecoveryCode(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ' || r == '\t':
			return -1
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
