package settlement

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
)

// ErrInvalidFingerprint is a fingerprint this package did not produce.
var ErrInvalidFingerprint = errors.New("settlement: invalid fingerprint")

const (
	fingerprintPrefix = "v1."
	recordLen         = 24 // 16 bytes party id + 8 bytes digest
)

// PartyDigest is the first 8 bytes of SHA-256 over the party's state, so any change to a
// credit or an open bill (id, date, amount) changes it. Encoding, in order: the credits
// sorted (bill date, then id), then the bills sorted (due date, bill date, then id); each
// string is a big-endian int64 length then its bytes, each date its UnixNano as a
// big-endian int64 (the zero time as 0), each amount a big-endian int64; the credit count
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
		if t.IsZero() {
			putI64(0)
			return
		}
		putI64(t.UnixNano())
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
// records sorted by party id bytes: 16 bytes of the party id (a UUID, 32 hex digits with
// optional hyphens; any other id is replaced by the first 16 bytes of its SHA-256) then
// the 8-byte PartyDigest. The same state gives the same string in any party order.
func Fingerprint(parties []PartyState) string {
	recs := make([][recordLen]byte, 0, len(parties))
	for _, p := range parties {
		var r [recordLen]byte
		id := partyKey(p.PartyID)
		d := PartyDigest(p)
		copy(r[:16], id[:])
		copy(r[16:], d[:])
		recs = append(recs, r)
	}
	slices.SortFunc(recs, func(a, b [recordLen]byte) int { return slices.Compare(a[:], b[:]) })
	out := make([]byte, 0, len(recs)*recordLen)
	for _, r := range recs {
		out = append(out, r[:]...)
	}
	return fingerprintPrefix + base64.RawURLEncoding.EncodeToString(out)
}

// ParseFingerprint reads a Fingerprint back into party id (canonical lower-case UUID text)
// to digest. ErrInvalidFingerprint on a wrong prefix, bad base64 or a length that is not a
// multiple of 24 bytes.
func ParseFingerprint(fp string) (map[string][8]byte, error) {
	body, ok := strings.CutPrefix(fp, fingerprintPrefix)
	if !ok {
		return nil, ErrInvalidFingerprint
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw)%recordLen != 0 {
		return nil, ErrInvalidFingerprint
	}
	out := make(map[string][8]byte, len(raw)/recordLen)
	for rec := range slices.Chunk(raw, recordLen) {
		var d [8]byte
		copy(d[:], rec[16:])
		out[uuidText(rec[:16])] = d
	}
	return out, nil
}

func partyKey(id string) [16]byte {
	var k [16]byte
	if b, err := hex.DecodeString(strings.ReplaceAll(id, "-", "")); err == nil && len(b) == 16 {
		copy(k[:], b)
		return k
	}
	sum := sha256.Sum256([]byte(id))
	copy(k[:], sum[:16])
	return k
}

func uuidText(b []byte) string {
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
