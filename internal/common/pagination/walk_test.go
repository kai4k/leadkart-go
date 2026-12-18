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
	short, err := pagination.BuildWalkPage([]string{}, 2, &pagination.Cursor{Key: "k:asc", ID: "0197f000-0000-7000-8000-000000000001"}, pagination.TestBinding, cur)
	require.NoError(t, err)
	require.True(t, short.HasMore, "an empty page that stopped at the budget goes on")
	require.NotEmpty(t, short.NextCursor)
	full, err := pagination.BuildWalkPage([]string{"a", "b", "c"}, 2, nil, pagination.TestBinding, func(s string) pagination.Cursor { return cur("0197f000-0000-7000-8000-00000000000" + s[:0] + "2") })
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b"}, full.Items)
	require.True(t, full.HasMore)
	end, err := pagination.BuildWalkPage([]string{"a"}, 2, nil, pagination.TestBinding, cur)
	require.NoError(t, err)
	require.False(t, end.HasMore)
}

// Several walks of one sort (a rep's customers, a request's states) merge into one page that is complete only up to the earliest key a walk
// stopped at before the end of its index: past it a walk has not looked, so the keys there are read again by the next page.
func TestMergeWalks_CutsAtTheEarliestStop(t *testing.T) {
	t.Parallel()
	asc := func(a, b int) int { return a - b }
	stop := func(n int) *int { return &n }
	for name, tc := range map[string]struct {
		outcomes []pagination.WalkOutcome[int]
		limit    int
		keys     []int
		horizon  *int
	}{
		"all walks reached their end": {
			[]pagination.WalkOutcome[int]{{Keys: []int{1, 5, 9}}, {Keys: []int{2, 3}}}, 10, []int{1, 2, 3, 5, 9}, nil},
		"the page cuts the merge": {
			[]pagination.WalkOutcome[int]{{Keys: []int{1, 5, 9}}, {Keys: []int{2, 3}}}, 3, []int{1, 2, 3}, nil},
		"a walk that stopped hides what lies past its stop": {
			[]pagination.WalkOutcome[int]{{Keys: []int{1, 5}, Stop: stop(6)}, {Keys: []int{2, 7, 8}}}, 10, []int{1, 2, 5}, stop(6)},
		"the earliest stop is the horizon": {
			[]pagination.WalkOutcome[int]{{Keys: []int{4}, Stop: stop(9)}, {Keys: []int{1, 3}, Stop: stop(3)}}, 10, []int{1, 3}, stop(3)},
		"no keys, a stop": {
			[]pagination.WalkOutcome[int]{{Stop: stop(40)}}, 10, nil, stop(40)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys, horizon := pagination.MergeWalks(tc.outcomes, asc, tc.limit)
			require.Equal(t, tc.keys, keys)
			require.Equal(t, tc.horizon, horizon)
		})
	}
}

// How a read of several walks is run is one rule for every list that splits by member, customer or lead: the boundaries are the receipts' (k > 200
// is the company's walk; no residual and k x limit within 10,200 is one batch of exact walks; k within the budget share is one budgeted batch).
func TestPathOfWalks_BothSidesOfEveryBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		arms     int
		residual bool
		limit    int
		want     pagination.WalkPath
		budget   int
	}{
		{"no arm", 0, false, 51, pagination.WalkOne, 1000},
		{"one arm, a residual", 1, true, 51, pagination.WalkOne, 1000},
		{"200 arms of 51, no residual: 10,200", 200, false, 51, pagination.WalkExact, 1000},
		{"201 arms, no residual", 201, false, 51, pagination.WalkCompany, 1000},
		{"200 arms of 52, no residual: 10,400 entries", 200, false, 52, pagination.WalkCompany, 0},
		{"18 arms of 52, a residual: 18 x 53 = 954", 18, true, 52, pagination.WalkBudgeted, 1000/18 - 1},
		{"19 arms of 52, a residual: 19 x 53 = 1,007", 19, true, 52, pagination.WalkCompany, 0},
		{"19 arms of 51, a residual: 19 x 52 = 988", 19, true, 51, pagination.WalkBudgeted, 1000/19 - 1},
		{"20 arms of 51, a residual", 20, true, 51, pagination.WalkCompany, 1000},
		{"4 arms of 201, a residual: 4 x 202 = 808", 4, true, 201, pagination.WalkBudgeted, 1000/4 - 1},
		{"5 arms of 201, a residual", 5, true, 201, pagination.WalkCompany, 1000},
		{"2 arms, a residual", 2, true, 51, pagination.WalkBudgeted, 1000/2 - 1},
		{"2 arms, none", 2, false, 51, pagination.WalkExact, 1000},
	} {
		got := pagination.PathOfWalks(tc.arms, tc.residual, tc.limit, pagination.ScanBudget)
		if got != tc.want {
			t.Errorf("%s: path %v, want %v", tc.name, got, tc.want)
			continue
		}
		if got == pagination.WalkBudgeted && tc.budget != 0 {
			if b := pagination.WalkBudget(got, tc.arms, pagination.ScanBudget); b != tc.budget || tc.arms*(b+1) > pagination.ScanBudget {
				t.Errorf("%s: budget %d, want %d (k x (budget+1) within %d)", tc.name, b, tc.budget, pagination.ScanBudget)
			}
		}
	}
	if pagination.WalkBudget(pagination.WalkExact, 50, pagination.ScanBudget) != pagination.ScanBudget || pagination.WalkBudget(pagination.WalkOne, 1, 640) != 640 {
		t.Error("an exact batch and one walk keep the whole budget they are given")
	}
	// what an earlier segment left: 4 arms of 51 need 4 x 52 = 208
	if pagination.PathOfWalks(4, true, 51, 207) != pagination.WalkCompany || pagination.PathOfWalks(4, true, 51, 208) != pagination.WalkBudgeted {
		t.Error("the boundary of a budgeted batch moves with the budget left")
	}
}
