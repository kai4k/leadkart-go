package pagination_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// A cursor is a position in the list as it was filtered: under another filter it is refused.
func TestBinding_WithFilters(t *testing.T) {
	t.Parallel()
	base := pagination.BindTenant("x.list", "t1")
	a := base.With("status", "live", "supplier_id", "s1")
	token, err := pagination.Encode(pagination.Cursor{ID: "0190b0a0-0000-7000-8000-000000000001", SortValue: time.Unix(0, 0)}, a)
	require.NoError(t, err)

	_, err = pagination.Decode(token, base.With("supplier_id", "s1", "status", "live", "q", ""))
	require.NoError(t, err, "the order of the pairs and an unset filter change nothing")
	for name, other := range map[string]pagination.Binding{
		"another value":   base.With("status", "cancelled", "supplier_id", "s1"),
		"a filter less":   base.With("status", "live"),
		"no filter":       base,
		"a forged joiner": base.With("status", "live\x1fsupplier_id=\"s1\""),
	} {
		_, err = pagination.Decode(token, other)
		require.ErrorIs(t, err, pagination.ErrInvalidCursor, name)
	}
	_, err = pagination.Encode(pagination.Cursor{ID: "0190b0a0-0000-7000-8000-000000000001", SortValue: time.Unix(0, 0)}, pagination.Binding{}.With("status", "live"))
	require.ErrorIs(t, err, pagination.ErrUnbound)
}
