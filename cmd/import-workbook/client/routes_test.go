package client_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/api"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
)

// Every route the client calls is a POST operation of the contract, and every workbook v1 sheet kind
// has exactly one (the Open bills sheet on the customers' route until Task X3 splits it by party kind).
func TestRoutes_MatchTheSpec(t *testing.T) {
	t.Parallel()
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(api.OpenAPIYAML, &spec))
	seen := map[string]bool{}
	for _, r := range client.Routes() {
		require.False(t, seen[r.Kind], "kind %s routed twice", r.Kind)
		seen[r.Kind] = true
		ops, ok := spec.Paths[r.Path]
		require.True(t, ok, "%s: %s is not a path of api/openapi.yaml", r.Kind, r.Path)
		require.Contains(t, ops, "post", "%s: %s has no POST operation", r.Kind, r.Path)
		got, ok := client.PathOf(r.Kind)
		require.True(t, ok)
		require.Equal(t, r.Path, got)
	}
	for _, s := range workbook.V1() {
		require.True(t, seen[s.Kind], "sheet kind %s has no route", s.Kind)
	}
	require.Len(t, client.Routes(), len(workbook.V1()))
	_, ok := client.PathOf("users")
	require.False(t, ok, "the client lands only the workbook kinds")
}
