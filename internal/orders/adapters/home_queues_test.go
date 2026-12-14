package adapters_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// HomeQueues reads only the pipeline's states (its literal is the predicate of
// idx_orders_orders_tenant_pipeline), so another asked state would answer an empty queue that is not
// empty. The adapter refuses it before any statement runs: no pool, no transaction is reached here.
func TestHomeFactsQueues_RefusesAStateOutsideThePipeline(t *testing.T) {
	t.Parallel()
	facts := adapters.NewHomeFacts(nil, nil)
	for _, state := range []string{"delivered", "complete", "cancelled", "quotation_draft", "quotation_approved", "token_paid", "", "Confirmed"} {
		got, err := facts.Queues(t.Context(), tenancy.ID(uuid.NewString()), homefacts.LeadRestriction{}, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), []string{"confirmed", state}, 3)
		require.ErrorContains(t, err, "not a pipeline state", "asked %q", state)
		require.ErrorContains(t, err, `"`+state+`"`, "the refusal names the state")
		require.Nil(t, got)
	}
}

// The states the adapter lets through are exactly the literal HomeQueues filters on.
func TestHomeQueues_PipelineIsTheStatementsLiteral(t *testing.T) {
	t.Parallel()
	sql, err := os.ReadFile("sql/home_facts.sql")
	require.NoError(t, err)
	start := strings.Index(string(sql), "-- name: HomeQueues ")
	require.GreaterOrEqual(t, start, 0)
	block, _, _ := strings.Cut(string(sql)[start+len("-- name:"):], "-- name:")
	m := regexp.MustCompile(`o\.state IN \(([^)]*)\)`).FindStringSubmatch(block)
	require.Len(t, m, 2, "HomeQueues filters on a literal list of states")
	var literal []string
	for _, s := range strings.Split(m[1], ",") {
		literal = append(literal, strings.Trim(strings.TrimSpace(s), "'"))
	}
	require.Equal(t, slices.Sorted(slices.Values(literal)), slices.Sorted(slices.Values(adapters.PipelineQueueStates())))
}
