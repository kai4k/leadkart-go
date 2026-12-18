package leadlistsgen

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The generated files are exactly what the spec renders: nobody edits them by hand.
func TestGeneratedFilesAreCurrent(t *testing.T) {
	t.Parallel()
	sql, err := SQL()
	require.NoError(t, err)
	args, err := GoArgs()
	require.NoError(t, err)
	walkers, err := GoWalkers()
	require.NoError(t, err)
	for path, want := range map[string]string{
		filepath.Join("..", "sql", "crm_lead_lists.sql"): sql,
		filepath.Join("..", "lead_list_args_gen.go"):     string(args),
		filepath.Join("..", "lead_walks_gen.go"):         string(walkers),
	} {
		got, err := os.ReadFile(path) //nolint:gosec // fixed repo paths
		require.NoError(t, err)
		require.Equal(t, want, string(got), "%s is stale: run go generate ./internal/crm/adapters, go tool sqlc generate, and commit the result", path)
	}
}

// Every walk statement answers the filters its seek serves from the list of filters (never one the list does not name), and no statement serves a
// filter twice: the oracle of the reader's has_residual is this list.
func TestServedFiltersAreFiltersOfTheList(t *testing.T) {
	t.Parallel()
	names := FilterNames()
	require.Len(t, slices.Compact(slices.Sorted(slices.Values(names))), len(names), "a filter is named twice")
	for _, st := range statementNames() {
		served := servedOf(st)
		for _, f := range served {
			require.Contains(t, names, f, st)
		}
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(served))), len(served), st)
	}
}

// A statement that serves a filter in its seek does not judge it again as a residual, and one that does not, does (the residual is what keeps the
// answer exact).
func TestResidualsAreTheFiltersLessTheServed(t *testing.T) {
	t.Parallel()
	sql, err := SQL()
	require.NoError(t, err)
	body := func(name string) string {
		_, rest, ok := strings.Cut(sql, "-- name: "+name+" :many")
		require.True(t, ok, name)
		b, _, _ := strings.Cut(rest, "-- name: ")
		return b
	}
	// residual is what a statement judges on the row its seek returned; seek is what the index serves
	residual := func(name string) string {
		r, _, _ := strings.Cut(body(name), "AS matched")
		_, r, _ = strings.Cut(r, "COALESCE((")
		return r
	}
	seek := func(name string) string {
		_, s, _ := strings.Cut(body(name), "AS matched")
		s, _, _ = strings.Cut(s, "ORDER  BY")
		return s
	}
	// a name sort serves the prefix in its seek only; every other sort judges it as a residual
	require.Contains(t, seek("WalkCrmLeadsByNameAsc"), "name_prefix")
	require.NotContains(t, residual("WalkCrmLeadsByNameAsc"), "name_prefix")
	for _, st := range []string{"CreatedDesc", "LastContactedDesc", "NextFollowUpAsc", "TemperatureDesc"} {
		require.NotContains(t, seek("WalkCrmLeadsBy"+st), "name_prefix", st)
		require.Contains(t, residual("WalkCrmLeadsBy"+st), "name_prefix", st+" judges the name prefix as a residual")
	}
	// a sort serves its key's range in the seek of its value segment, and judges it in the null segment (which no row passes: the reader skips it)
	require.Contains(t, seek("WalkCrmLeadsByLastContactedDesc"), "last_contacted_from")
	require.NotContains(t, residual("WalkCrmLeadsByLastContactedDesc"), "last_contacted_from")
	require.NotContains(t, seek("WalkCrmLeadsByLastContactedNullsDesc"), "last_contacted_from")
	require.Contains(t, residual("WalkCrmLeadsByLastContactedNullsDesc"), "last_contacted_from")
}

// A composite key's cursor binds every parameter its statement takes: the temperature walk takes the rank and the creation time.
func TestCompositeKeyCursorParams(t *testing.T) {
	t.Parallel()
	st, ok := Statement("WalkCrmLeadsByTemperatureDesc")
	require.True(t, ok)
	require.Equal(t, []string{"cursor_num", "cursor_time", "cursor_id"}, st.CursorParams())
	nulls, ok := Statement("WalkCrmLeadsByLastContactedNullsAsc")
	require.True(t, ok)
	require.Equal(t, []string{"cursor_id"}, nulls.CursorParams())
}
