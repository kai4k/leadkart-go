package adapters_test

import (
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/followupwalksqlgen"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The walks of a follow-ups read and which of them judge a residual, over every combination of the filters (types, owners, mine, searched leads, lead
// scope): the oracle is the one fact each index serves, restated here, not the reader's own expression. A walk that judges no residual stops at its page,
// so a wrong answer is a wrong page (a walk that judges a filter it believes its index serves skips it) or a wasted budget. The filters are checked against
// the generator's own residual list, so a filter added there with no row here fails.
func TestFollowUpWalks_ResidualsAreWhatTheIndexDoesNotServe(t *testing.T) {
	t.Parallel()
	owners := []string{uuid.NewString(), uuid.NewString()}
	mine := uuid.NewString()
	leads := []string{uuid.NewString(), uuid.NewString()}
	scope := []string{uuid.NewString(), uuid.NewString(), crmlead.UnassignedPool}
	apply := map[string]func(*reminder.FollowUpFilter){
		"types":  func(f *reminder.FollowUpFilter) { f.Types = []string{"call"} },
		"owners": func(f *reminder.FollowUpFilter) { f.Owners = owners },
		"mine":   func(f *reminder.FollowUpFilter) { f.Mine = mine },
		"leads":  func(f *reminder.FollowUpFilter) { f.LeadIDs = leads },
		"scope":  func(f *reminder.FollowUpFilter) { f.LeadScope = scope },
	}
	names := followupwalksqlgen.FilterNames()
	got := make([]string, 0, len(apply))
	for k := range apply {
		got = append(got, k)
	}
	slices.Sort(names)
	slices.Sort(got)
	require.Equal(t, names, got, "every filter the statements judge by a residual has a row here")

	// the filter each walk's index serves, by the member it names
	served := func(w adapters.FollowUpWalk, filter string) bool {
		switch w.Walk {
		case "assignee":
			return (filter == "owners" && slices.Contains(owners, w.Member)) || (filter == "mine" && w.Member == mine)
		case "held":
			return filter == "mine" && w.Member == mine
		case "owner", "pool":
			return filter == "scope"
		}
		return false
	}
	for mask := range 1 << len(names) {
		var f reminder.FollowUpFilter
		var active []string
		for i, n := range names {
			if mask&(1<<i) != 0 {
				apply[n](&f)
				active = append(active, n)
			}
		}
		walks := adapters.FollowUpWalks(f)
		require.NotEmpty(t, walks, "filters %v", active)
		for _, w := range walks {
			want := w.Walk == "lead" // the lead's index holds every state: the pending state is its residual
			for _, n := range active {
				want = want || !served(w, n)
			}
			assert.Equal(t, want, w.Residual, "filters %v, walk %s of %q", active, w.Walk, w.Member+w.Lead)
		}
	}
}

// The walk each filter shape starts: the axis that has an index is the walk, the others its residuals.
func TestFollowUpWalks_EachShapeIsTheWalkOfItsIndex(t *testing.T) {
	t.Parallel()
	o1, o2, m, l1, s1 := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		name string
		f    reminder.FollowUpFilter
		want []string
	}{
		{"the company", reminder.FollowUpFilter{}, []string{"company "}},
		{"types only", reminder.FollowUpFilter{Types: []string{"call"}}, []string{"company "}},
		{"two owners", reminder.FollowUpFilter{Owners: []string{o1, o2}}, []string{"assignee " + o1, "assignee " + o2}},
		{"a repeated owner is one walk", reminder.FollowUpFilter{Owners: []string{o1, o1}}, []string{"assignee " + o1}},
		{"mine", reminder.FollowUpFilter{Mine: m}, []string{"assignee " + m, "held " + m}},
		{"mine over a scope is still the two arms", reminder.FollowUpFilter{Mine: m, LeadScope: []string{s1, crmlead.UnassignedPool}}, []string{"assignee " + m, "held " + m}},
		{"a scope", reminder.FollowUpFilter{LeadScope: []string{s1, crmlead.UnassignedPool}}, []string{"owner " + s1, "pool "}},
		{"the pool alone", reminder.FollowUpFilter{LeadScope: []string{crmlead.UnassignedPool}}, []string{"pool "}},
		{"a searched lead", reminder.FollowUpFilter{LeadIDs: []string{l1}}, []string{"lead " + l1}},
		{"a lead of an owner", reminder.FollowUpFilter{LeadIDs: []string{l1}, Owners: []string{o1}}, []string{"lead " + l1}},
	} {
		var got []string
		for _, w := range adapters.FollowUpWalks(tc.f) {
			got = append(got, fmt.Sprintf("%s %s", w.Walk, w.Member+w.Lead))
		}
		assert.Equal(t, tc.want, got, tc.name)
	}
}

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
