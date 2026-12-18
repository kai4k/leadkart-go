package pagination_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// key32 is a 32-byte key of a label: a distinct, fixed key per name.
func key32(label string) []byte {
	sum := sha256.Sum256([]byte(label))
	return sum[:]
}

// A cursor can stand on a row the caller may not see (a short page's resume key), so what it holds
// must not be readable: not the id, not the sort value, not the sort's name.
func TestEncode_RevealsNothing(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 5, 18, 12, 34, 56, 0, time.UTC)
	c := pagination.Cursor{Key: "amount:desc", SortValue: at, ID: cursorID, Num: ptr(int64(123456789))}
	token := encode(t, c)
	raw, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err)
	for _, secret := range []string{cursorID, "2026-05-18", "amount", "123456789", `"v"`} {
		require.NotContains(t, token, secret)
		require.False(t, bytes.Contains(raw, []byte(secret)), "the decoded token holds %q", secret)
	}
	require.NotEqual(t, token, encode(t, c), "a fresh nonce on every seal")
	got, err := pagination.DecodeFor(token, "amount:desc", pagination.ValueTimeNum)
	require.NoError(t, err)
	require.Equal(t, cursorID, got.ID)
}

func TestDecode_RefusesATamperedSealedCursor(t *testing.T) {
	t.Parallel()
	token := encode(t, pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC), ID: cursorID})
	flip := func(s string, at int) string {
		b := []byte(s)
		if b[at] == 'A' {
			b[at] = 'B'
		} else {
			b[at] = 'A'
		}
		return string(b)
	}
	for name, bad := range map[string]string{
		"the key id":   flip(token, 0),
		"the nonce":    flip(token, 6),
		"the body":     flip(token, len(token)/2),
		"the tag":      flip(token, len(token)-3),
		"cut short":    token[:len(token)-4],
		"extended":     token + "AAAA",
		"plain base64": plainToken(`{"v":2,"s":"2026-05-18T00:00:00Z","i":"` + cursorID + `","k":"date:desc"}`),
	} {
		_, err := pagination.DecodeFor(bad, "date:desc", pagination.ValueTime)
		require.ErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
}

func TestDecodeFor_RefusesACursorOfAnotherSort(t *testing.T) {
	t.Parallel()
	token := encode(t, pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC), ID: cursorID})
	_, err := pagination.DecodeFor(token, "date:asc", pagination.ValueTime)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor)
	_, err = pagination.Decode(token)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor)
}

func TestCursorKeys_ARotatedRingOpensWhatThePreviousKeyMade(t *testing.T) {
	t.Parallel()
	oldKey := pagination.CursorKey{ID: "k1", Key: key32("k1")}
	newKey := pagination.CursorKey{ID: "k2", Key: key32("k2")}
	before, err := pagination.NewSealer([]pagination.CursorKey{oldKey})
	require.NoError(t, err)
	rotated, err := pagination.NewSealer([]pagination.CursorKey{newKey, oldKey})
	require.NoError(t, err)
	after, err := pagination.NewSealer([]pagination.CursorKey{newKey})
	require.NoError(t, err)

	token, err := before.Seal([]byte("payload"), "sort")
	require.NoError(t, err)
	got, err := rotated.Open(token, "sort")
	require.NoError(t, err, "the previous key is still configured")
	require.Equal(t, "payload", string(got))

	_, err = after.Open(token, "sort")
	require.ErrorIs(t, err, pagination.ErrInvalidCursor, "the previous key is gone")

	fresh, err := rotated.Seal([]byte("payload"), "sort")
	require.NoError(t, err)
	_, err = after.Open(fresh, "sort")
	require.NoError(t, err, "the front key seals")
	require.NotEqual(t, token[:2], fresh[:2], "the key id byte names the key")
}

func TestNewSealer_RefusesAWeakRing(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string][]pagination.CursorKey{
		"none":         nil,
		"short":        {{ID: "a", Key: []byte("short")}},
		"duplicate id": {{ID: "a", Key: bytes.Repeat([]byte{1}, 32)}, {ID: "a", Key: bytes.Repeat([]byte{2}, 32)}},
		"no id":        {{ID: "", Key: bytes.Repeat([]byte{1}, 32)}},
		"long id":      {{ID: strings.Repeat("a", 33), Key: bytes.Repeat([]byte{1}, 32)}},
	} {
		_, err := pagination.NewSealer(keys)
		require.Error(t, err, name)
		require.NotErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
}

// Re-review m1: a list that binds its cursors (the list's key and the tenant) refuses a cursor of another list, another tenant, or none: the
// bound text is part of what the seal authenticates, beside the sort.
func TestDecodeBound_RefusesACursorOfAnotherListOrTenant(t *testing.T) {
	t.Parallel()
	id := cursorID
	num := ptr(int64(500))
	token, err := pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: id, Bind: "orders.receipts|tenant-a"})
	require.NoError(t, err)

	got, err := pagination.DecodeBound(token, "orders.receipts|tenant-a", "amount:desc", pagination.ValueNum)
	require.NoError(t, err, "the list and tenant it was issued for")
	require.Equal(t, id, got.ID)

	for name, bind := range map[string]string{"another list": "purchase.payments|tenant-a", "another tenant": "orders.receipts|tenant-b", "none": ""} {
		_, err := pagination.DecodeBound(token, bind, "amount:desc", pagination.ValueNum)
		require.ErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
	_, err = pagination.DecodeFor(token, "amount:desc", pagination.ValueNum)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor, "a bound cursor does not open unbound")
	_, err = pagination.DecodeBound(token, "orders.receipts|tenant-a", "amount:asc", pagination.ValueNum)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor, "and the sort still binds")
}
