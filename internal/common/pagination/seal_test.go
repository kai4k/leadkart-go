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
	got, err := pagination.DecodeFor(token, pagination.TestBinding, "amount:desc", pagination.ValueTimeNum)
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
		_, err := pagination.DecodeFor(bad, pagination.TestBinding, "date:desc", pagination.ValueTime)
		require.ErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
}

func TestDecodeFor_RefusesACursorOfAnotherSort(t *testing.T) {
	t.Parallel()
	token := encode(t, pagination.Cursor{Key: "date:desc", SortValue: time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC), ID: cursorID})
	_, err := pagination.DecodeFor(token, pagination.TestBinding, "date:asc", pagination.ValueTime)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor)
	_, err = pagination.Decode(token, pagination.TestBinding)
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

// Re-review m1 (LF-SB-2): every list binds its cursors to its key and tenant, and the zero binding mints nothing: a cursor opens only for the list
// and tenant it was issued for, a platform list's only for its list, and a list that forgot to bind is refused when it mints.
func TestBinding_ACursorOpensOnlyForItsListAndTenant(t *testing.T) {
	t.Parallel()
	num := ptr(int64(500))
	mine := pagination.BindTenant("orders.receipts", "tenant-a")
	token, err := pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: cursorID}, mine)
	require.NoError(t, err)

	got, err := pagination.DecodeFor(token, mine, "amount:desc", pagination.ValueNum)
	require.NoError(t, err, "the list and tenant it was issued for")
	require.Equal(t, cursorID, got.ID)

	for name, b := range map[string]pagination.Binding{
		"another list":      pagination.BindTenant("purchase.payments", "tenant-a"),
		"another tenant":    pagination.BindTenant("orders.receipts", "tenant-b"),
		"a platform list":   pagination.BindPlatform("orders.receipts"),
		"a person's list":   pagination.BindPerson("orders.receipts", "tenant-a"),
		"no binding at all": {},
	} {
		_, err := pagination.DecodeFor(token, b, "amount:desc", pagination.ValueNum)
		require.ErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
	_, err = pagination.DecodeFor(token, mine, "amount:asc", pagination.ValueNum)
	require.ErrorIs(t, err, pagination.ErrInvalidCursor, "and the sort still binds")

	platform := pagination.BindPlatform("platform.unverified_contacts")
	token, err = pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: cursorID}, platform)
	require.NoError(t, err)
	_, err = pagination.DecodeFor(token, platform, "amount:desc", pagination.ValueNum)
	require.NoError(t, err, "a platform list's own cursor")

	_, err = pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: cursorID}, pagination.Binding{})
	require.ErrorIs(t, err, pagination.ErrUnbound, "a list that forgot to bind")
	_, err = pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: cursorID}, pagination.BindTenant("orders.receipts", ""))
	require.ErrorIs(t, err, pagination.ErrUnbound, "a tenant list with no tenant")
	_, err = pagination.Encode(pagination.Cursor{Key: "amount:desc", Num: num, ID: cursorID}, pagination.BindPerson("identity.my_audit_events", ""))
	require.ErrorIs(t, err, pagination.ErrUnbound, "a person's list with no person")
}
