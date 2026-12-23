package crmtest

import (
	"crypto/sha256"

	"github.com/google/uuid"
)

// MD5UUID is the id the seed queries give a row keyed by s: the first 16 bytes of its SHA-256, as
// left(encode(sha256(s), 'hex'), 32)::uuid in SQL. (The name is historical.)
func MD5UUID(s string) uuid.UUID {
	h := sha256.Sum256([]byte(s))
	return uuid.UUID(h[:16])
}

// ParseUUIDs reads the text ids a seed query returns as uuids; the seed queries only ever return valid ones.
func ParseUUIDs(ss []string) []uuid.UUID {
	out := make([]uuid.UUID, len(ss))
	for i, s := range ss {
		out[i] = uuid.MustParse(s)
	}
	return out
}

// UUIDPtrString renders an optional uuid as the optional text the seed queries take (nil stays NULL).
func UUIDPtrString(u *uuid.UUID) *string {
	if u == nil {
		return nil
	}
	s := u.String()
	return &s
}
