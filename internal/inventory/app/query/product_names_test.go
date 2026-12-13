package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

func TestProductNames_ActiveExcludesDeactivated(t *testing.T) {
	t.Parallel()
	f := &factsFake{names: []query.ProductName{{ProductID: "p1", Name: "A", Active: true}, {ProductID: "p2", Name: "B"}}}
	h := query.NewProductNamesHandler(f)
	all, err := h.Handle(t.Context(), query.ProductNamesQuery{TenantID: "t1", IDs: []string{"p1", "p2"}})
	require.NoError(t, err)
	require.Len(t, all, 2)
	active, err := h.Handle(t.Context(), query.ProductNamesQuery{TenantID: "t1", IDs: []string{"p1", "p2"}, ActiveOnly: true})
	require.NoError(t, err)
	require.Equal(t, map[string]query.ProductName{"p1": {ProductID: "p1", Name: "A", Active: true}}, active)
}
