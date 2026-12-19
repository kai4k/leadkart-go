package adapters_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Every field of a list filter reaches the list statement: the builder binds it, so a field added to a
// filter fails here until the reader binds it (a filter the reader dropped would list rows the caller
// asked to leave out, and for a scope-like field, rows the caller may not see). A field another field
// carries to the statement is named with that field.
func TestListPageParams_BindEveryFilterField(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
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
