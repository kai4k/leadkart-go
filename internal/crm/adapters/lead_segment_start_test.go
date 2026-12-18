package adapters_test

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
)

// A walk that spends its budget exactly where one segment ends issues the start of the next as its cursor (review I1): it must open, under the list's own
// binding and the sort's own kind, for every nullable sort and in both directions, or the client that keeps asking while has_more is true meets a 400.
func TestLeadWalks_ASegmentStartCursorOpensUnderEveryNullableSort(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	bind := pagination.BindTenant(pagination.ListCrmLeads, tid)
	starts := adapters.LeadSegmentStarts()
	require.Len(t, starts, 3, "the sorts with a null segment")
	for sort, cs := range starts {
		for i, c := range cs {
			c.Key = sort
			sealed, err := pagination.Encode(c, bind)
			require.NoError(t, err, "%s #%d", sort, i)
			_, err = pagination.DecodeFor(sealed, bind, sort, pagination.ValueTime.Nullable())
			require.NoError(t, err, "%s #%d: the cursor at the start of a segment opens", sort, i)
		}
	}
}

// The hand-written dispatch table (lead_walk_table_pg.go) is tied to the statements (review M3): its keys are exactly the statements the sorts run, each statement
// is the one its sort, direction and segment name, and every identifier inside an entry is that entry's statement, so an entry filed under another statement's
// name (which compiles, and pages in another sort's order with that sort's cursor) fails here.
func TestLeadWalkTable_EveryEntryIsItsOwnStatement(t *testing.T) {
	t.Parallel()
	camel := map[string]string{"created": "Created", "last_contacted": "LastContacted", "next_follow_up": "NextFollowUp", "name": "Name", "temperature": "Temperature"}
	want := map[string]bool{}
	for _, s := range adapters.LeadSegmentStatements() {
		key, dir, _ := strings.Cut(s.Sort, ":")
		name := "WalkCrmLeadsBy" + camel[key]
		if s.Nulls {
			name += "Nulls"
		}
		name += strings.ToUpper(dir[:1]) + dir[1:]
		require.Equal(t, name, s.Statement, "the segment of %s", s.Sort)
		want[s.Statement] = true
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), adapters.LeadWalkerKeys(), "the table holds the statements the sorts run, no more, no fewer")
	src, err := os.ReadFile("lead_walk_table_pg.go")
	require.NoError(t, err)
	entries := regexp.MustCompile(`(?s)\t"(WalkCrmLeadsBy\w+)": \{(.*?)\n\t\},`).FindAllStringSubmatch(string(src), -1)
	require.Len(t, entries, len(want))
	own := regexp.MustCompile(`WalkCrmLeadsBy\w+`)
	for _, e := range entries {
		for _, id := range own.FindAllString(e[2], -1) {
			bare := strings.TrimSuffix(strings.TrimSuffix(id, "Row"), "Batch")
			require.Equal(t, e[1], bare, "an identifier inside the entry of %s names another statement", e[1])
		}
	}
}
