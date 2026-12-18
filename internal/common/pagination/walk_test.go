package pagination_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

func row(key string, n int32, matched, last bool, scanned int64) pagination.WalkRow[string] {
	return pagination.WalkRow[string]{Key: key, N: n, Matched: matched, IsLast: last, Scanned: scanned}
}

func TestResolveWalk(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		rows     []pagination.WalkRow[string]
		limit    int
		wantKeys []string
		wantStop string
	}{
		{"a walk that reached the end of its index has no resume", []pagination.WalkRow[string]{row("b", 2, true, false, 2), row("a", 1, true, false, 2)}, 3, []string{"a", "b"}, ""},
		{"a walk that filled its page stops at its last match", []pagination.WalkRow[string]{row("a", 1, true, false, 2), row("b", 2, true, false, 2)}, 2, []string{"a", "b"}, "b"},
		{"a walk past its budget stops at the last row it scanned", []pagination.WalkRow[string]{row("a", 1, false, false, 4), row("c", 3, false, true, 4), row("b", 2, true, false, 4)}, 5, []string{"b"}, "c"},
		{"a walk that spent exactly its budget ends with the index", []pagination.WalkRow[string]{row("a", 1, false, false, 3), row("c", 3, false, true, 3)}, 5, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			budget := 3
			keys, stop := pagination.ResolveWalk(c.rows, c.limit, budget)
			require.Equal(t, c.wantKeys, keys)
			if c.wantStop == "" {
				require.Nil(t, stop)
				return
			}
			require.NotNil(t, stop)
			require.Equal(t, c.wantStop, *stop)
		})
	}
}

func TestBuildWalkPage(t *testing.T) {
	t.Parallel()
	cur := func(s string) pagination.Cursor { return pagination.Cursor{Key: "k:asc", ID: s} }
	short, err := pagination.BuildWalkPage([]string{}, 2, &pagination.Cursor{Key: "k:asc", ID: "0197f000-0000-7000-8000-000000000001"}, cur)
	require.NoError(t, err)
	require.True(t, short.HasMore, "an empty page that stopped at the budget goes on")
	require.NotEmpty(t, short.NextCursor)
	full, err := pagination.BuildWalkPage([]string{"a", "b", "c"}, 2, nil, func(s string) pagination.Cursor { return cur("0197f000-0000-7000-8000-00000000000" + s[:0] + "2") })
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, full.Items)
	require.True(t, full.HasMore)
	end, err := pagination.BuildWalkPage([]string{"a"}, 2, nil, cur)
	require.NoError(t, err)
	require.False(t, end.HasMore)
}
