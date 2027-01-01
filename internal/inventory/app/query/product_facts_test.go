package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

type factsFake struct {
	facts []query.ProductFact
	names []query.ProductName
	low   []query.LowStockProduct
	today time.Time
	limit int
}

func (f *factsFake) ProductFacts(context.Context, tenancy.ID, []string) ([]query.ProductFact, error) {
	return f.facts, nil
}

func (f *factsFake) ProductNames(context.Context, tenancy.ID, []string) ([]query.ProductName, error) {
	return f.names, nil
}

func (f *factsFake) ProductsBelowReorder(_ context.Context, _ tenancy.ID, today time.Time, _ map[string]int64, limit int) ([]query.LowStockProduct, error) {
	f.today, f.limit = today, limit
	return f.low, nil
}

func TestProductFacts_AnImportedProductWithoutRateAnswersRateNotSet(t *testing.T) {
	t.Parallel()
	f := &factsFake{facts: []query.ProductFact{
		{ProductID: "p1", Name: "A", GSTRateBps: 500, GSTRateSet: true, Active: true},
		{ProductID: "p2", Name: "B", Active: true},
	}}
	got, err := query.NewProductFactsHandler(f).Handle(t.Context(), query.ProductFactsQuery{TenantID: "t1", IDs: []string{"p1", "p2", "gone"}})
	require.NoError(t, err)
	require.True(t, got["p1"].GSTRateSet)
	require.False(t, got["p2"].GSTRateSet, "no rate is not a 0% rate")
	require.Contains(t, got, "p1")
	require.NotContains(t, got, "gone")
}

func TestProductFacts_RefusesNoTenantAndTooManyIDs(t *testing.T) {
	t.Parallel()
	h := query.NewProductFactsHandler(&factsFake{})
	_, err := h.Handle(t.Context(), query.ProductFactsQuery{IDs: []string{"p"}})
	require.Error(t, err)
	_, err = h.Handle(t.Context(), query.ProductFactsQuery{TenantID: "t1", IDs: make([]string, query.MaxFactProducts+1)})
	require.Error(t, err)
}
