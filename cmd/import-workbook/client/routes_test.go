package client_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

// routePaths are the paths the client calls today. Lane X3 may rename a route; the spec test below
// then fails here and X updates this table with it.
var routePaths = map[string]string{
	"suppliers":           "/api/v1/purchase/suppliers/bulk",
	"products":            "/api/v1/inventory/products/bulk",
	"batches":             "/api/v1/inventory/batches/bulk",
	"customers":           "/api/v1/crm/customers/bulk",
	"customer_accounts":   "/api/v1/orders/customer-accounts/bulk",
	"opening_receivables": "/api/v1/orders/opening-receivables/bulk",
	"opening_payables":    "/api/v1/purchase/opening-payables/bulk",
}

// Every route the client calls is a POST operation of the contract file (api/openapi.yaml, read from
// disk, not a copy), and every kind a workbook v1 sheet lands as has exactly one.
func TestRoutes_MatchTheSpec(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	seen := map[string]bool{}
	for _, r := range client.Routes() {
		require.False(t, seen[r.Kind], "kind %s routed twice", r.Kind)
		seen[r.Kind] = true
		require.Equal(t, routePaths[r.Kind], r.Path, "%s is not the path the client is pinned to", r.Kind)
		ops, ok := spec.Paths[r.Path]
		require.True(t, ok, "%s: %s is not a path of api/openapi.yaml", r.Kind, r.Path)
		require.Contains(t, ops, "post", "%s: %s has no POST operation", r.Kind, r.Path)
		got, ok := client.PathOf(r.Kind)
		require.True(t, ok)
		require.Equal(t, r.Path, got)
	}
	for _, s := range workbook.V1() {
		for _, k := range s.Kinds {
			require.True(t, seen[k.Kind], "kind %s has no route", k.Kind)
		}
	}
	require.Len(t, client.Routes(), len(routePaths))
	_, ok := client.PathOf("users")
	require.False(t, ok, "the client lands only the workbook kinds")
}
