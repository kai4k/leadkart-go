package adapters_test

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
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
	sql, err := os.ReadFile("sql/orders_home_figures.sql")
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

// Every field of a list filter reaches the list statement: the builder binds it, so a field added to a
// filter fails here until the reader binds it (a filter the reader dropped would list rows the caller
// asked to leave out, and for a scope-like field, rows the caller may not see). A field another field
// carries to the statement is named with that field.
func TestListPageParams_BindEveryFilterField(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	// the handler resolves the customer name to lead ids: it reaches the statement as RestrictToLeads + LeadIDs
	carriedByLeadIDs := map[string]bool{"Customer": true}
	amount := listquery.Sort{Key: "amount", Dir: listquery.Asc}
	t.Run("orders", func(t *testing.T) {
		t.Parallel()
		requireEveryFieldBinds(t, func(f query.OrderListFilter) (any, error) {
			return adapters.ListPageParams(tid, f, pagination.Cursor{}, 51)
		}, carriedByLeadIDs, amount)
	})
	t.Run("quotations", func(t *testing.T) {
		t.Parallel()
		requireEveryFieldBinds(t, func(f query.QuotationListFilter) (any, error) {
			return adapters.QuotationPageParams(tid, f, pagination.Cursor{}, 51)
		}, carriedByLeadIDs, amount)
	})
	t.Run("receivables", func(t *testing.T) {
		t.Parallel()
		requireEveryFieldBinds(t, func(f query.ReceivableFilter) (any, error) {
			return adapters.ReceivablesPageParams(tid, f, pagination.Cursor{}, 51)
		}, nil, listquery.Sort{Key: query.ReceivableSortOutstanding, Dir: listquery.Asc})
	})
}

// requireEveryFieldBinds sets each field of the filter F in turn (the others at their zero value) and
// requires the bound parameters to differ from those of the empty filter. sortSample is a sort the list offers.
func requireEveryFieldBinds[F any](t *testing.T, build func(F) (any, error), carried map[string]bool, sortSample listquery.Sort) {
	t.Helper()
	var empty F
	base, err := build(empty)
	if err != nil {
		t.Fatalf("bind the empty filter: %v", err)
	}
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	ft := reflect.TypeFor[F]()
	for i := range ft.NumField() {
		field := ft.Field(i)
		if carried[field.Name] {
			continue
		}
		var f F
		v := reflect.ValueOf(&f).Elem().Field(i)
		switch v.Interface().(type) {
		case *int64:
			v.Set(reflect.ValueOf(new(int64(7))))
		case listquery.Sort:
			v.Set(reflect.ValueOf(sortSample))
		case string:
			v.SetString(uuid.NewString())
		case bool:
			v.SetBool(true)
		case *time.Time:
			v.Set(reflect.ValueOf(&now))
		case []string:
			v.Set(reflect.ValueOf([]string{uuid.NewString()}))
		default:
			t.Fatalf("%s.%s: no sample value for %s; add one here", ft.Name(), field.Name, field.Type)
		}
		got, err := build(f)
		if err != nil {
			t.Fatalf("%s.%s: bind: %v", ft.Name(), field.Name, err)
		}
		if cmp.Diff(base, got) == "" {
			t.Errorf("%s.%s does not reach the list statement: the reader binds the same parameters with and without it", ft.Name(), field.Name)
		}
	}
}
