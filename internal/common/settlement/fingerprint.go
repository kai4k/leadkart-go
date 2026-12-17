package settlement

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ErrInvalidFingerprint is a fingerprint this package did not produce.
var ErrInvalidFingerprint = errors.New("settlement: invalid fingerprint")

// ErrInvalidPartyID is a party id that is not a canonical lower-case hyphenated UUID, or one
// that two parties share.
var ErrInvalidPartyID = errors.New("settlement: invalid party id")

var fpEncoding = base64.RawURLEncoding.Strict()

const (
	fingerprintPrefix = "v1."
	recordLen         = 24 // 16 bytes party id + 8 bytes digest
)

// PartyDigest is the first 8 bytes of SHA-256 over the party's state, so any change to a
// credit or an open bill (id, date, amount) changes it. Encoding, in order: the credits
// sorted (bill date, then id), then the bills sorted (due date, bill date, then id); each
// string is a big-endian int64 length then its bytes, each date its Unix
// seconds as a big-endian int64 then its nanosecond as a big-endian int64 (so the zero time
// and 1970-01-01 differ and no range applies), each amount a big-endian int64; the credit count
// and the bill count (big-endian int64) precede their rows, so rows never move between
// the two lists. Row order in the input does not matter; the party id is not hashed (the
// fingerprint record carries it).
func PartyDigest(s PartyState) [8]byte {
	credits := slices.Clone(s.Credits)
	slices.SortStableFunc(credits, compareCredits)
	bills := slices.Clone(s.Bills)
	slices.SortStableFunc(bills, compareBills)

	h := sha256.New()
	putI64 := func(n int64) { _ = binary.Write(h, binary.BigEndian, n) } // a hash.Hash never errors
	putLen := func(n int) { putI64(int64(n)) }
	putStr := func(v string) {
		putLen(len(v))
		h.Write([]byte(v))
	}
	putDate := func(t time.Time) {
		putI64(t.Unix())
		putI64(int64(t.Nanosecond()))
	}
	putLen(len(credits))
	for _, c := range credits {
		putStr(c.ID)
		putDate(c.BillDate)
		putI64(c.CreditPaise)
	}
	putLen(len(bills))
	for _, b := range bills {
		putStr(b.ID)
		putDate(b.DueOn)
		putDate(b.BillDate)
		putI64(b.OutstandingPaise)
	}
	var d [8]byte
	copy(d[:], h.Sum(nil))
	return d
}

// Fingerprint is "v1." + unpadded URL-safe base64 of one 24-byte record per party, the
// records sorted by bytes: 16 bytes of the party id then the 8-byte PartyDigest. The same
// state gives the same string in any party order. Every party id must be a canonical UUID
// (lower-case, hyphenated, 36 characters) so that ParseFingerprint's keys equal the
// caller's own ids; any other id, or two parties with one id, is ErrInvalidPartyID.
func Fingerprint(parties []PartyState) (string, error) {
	digests := make(map[string][8]byte, len(parties))
	for _, p := range parties {
		if _, dup := digests[p.PartyID]; dup {
			return "", fmt.Errorf("%w: duplicate %q", ErrInvalidPartyID, p.PartyID)
		}
		digests[p.PartyID] = PartyDigest(p)
	}
	return FingerprintOfDigests(digests)
}

// FingerprintOfDigests is a [Fingerprint] of parties whose digests are already known: the reduced fingerprint of a
// confirm that did not reach every party carries the digests the person saw, not new ones. The same id rule applies.
func FingerprintOfDigests(digests map[string][8]byte) (string, error) {
	recs := make([][recordLen]byte, 0, len(digests))
	for id, d := range digests {
		key, ok := partyKey(id)
		if !ok {
			return "", fmt.Errorf("%w: %q", ErrInvalidPartyID, id)
		}
		var r [recordLen]byte
		copy(r[:16], key[:])
		copy(r[16:], d[:])
		recs = append(recs, r)
	}
	slices.SortFunc(recs, func(a, b [recordLen]byte) int { return slices.Compare(a[:], b[:]) })
	out := make([]byte, 0, len(recs)*recordLen)
	for _, r := range recs {
		out = append(out, r[:]...)
	}
	return fingerprintPrefix + fpEncoding.EncodeToString(out), nil
}

// ParseFingerprint reads a Fingerprint back into party id (canonical UUID text) to digest.
// ErrInvalidFingerprint on a wrong prefix, bad base64, a length that is not a multiple of
// 24 bytes, or two records naming one party. "v1." alone is valid: no parties.
func ParseFingerprint(fp string) (map[string][8]byte, error) {
	body, ok := strings.CutPrefix(fp, fingerprintPrefix)
	if !ok {
		return nil, ErrInvalidFingerprint
	}
	raw, err := fpEncoding.DecodeString(body)
	if err != nil || len(raw)%recordLen != 0 {
		return nil, ErrInvalidFingerprint
	}
	out := make(map[string][8]byte, len(raw)/recordLen)
	for rec := range slices.Chunk(raw, recordLen) {
		var d [8]byte
		copy(d[:], rec[16:])
		id := uuidText(rec[:16])
		if _, dup := out[id]; dup {
			return nil, ErrInvalidFingerprint
		}
		out[id] = d
	}
	return out, nil
}

// partyKey decodes a canonical lower-case hyphenated UUID.
func partyKey(id string) (k [16]byte, ok bool) {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return k, false
	}
	if id != strings.ToLower(id) {
		return k, false
	}
	b, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	if err != nil || len(b) != 16 {
		return k, false
	}
	copy(k[:], b)
	return k, true
}

func uuidText(b []byte) string {
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
