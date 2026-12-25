package query_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

// drillList is the list operation each drill's app opens; a report drill names its report.
var drillList = map[string]string{
	"orders":      "/api/v1/orders/orders",
	"leads":       "/api/v1/crm/leads",
	"follow_ups":  "/api/v1/crm/reminders",
	"calls":       "/api/v1/crm/calls",
	"leaderboard": "/api/v1/analytics/leaderboards",
}

func TestDrillFilters_AreQueryParamsOfTheListTheyOpen(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../../../api/openapi.yaml")
	require.NoError(t, err)
	type param struct{ Ref, Name string }
	var spec struct {
		Paths map[string]struct {
			Get struct {
				Parameters []map[string]any
			}
		}
		Components struct{ Parameters map[string]param }
	}
	require.NoError(t, yaml.Unmarshal(b, &spec))

	placed := &memberlayout.Layout{Lanes: [][]string{{"team_follow_ups", "lead_load", "lead_pool", "hot_not_called", "pipeline", "leaderboard", "team_activity"}}}
	s := askWith(t, deps{ly: &fakeLayouts{stored: placed}}, query.KindOwner,
		"crm.leads.read_all", "crm.leads.read_unassigned", "reports.performance.view_team", "reports.leaderboard.view",
		"orders.orders.read_all", "inventory.catalog.read")
	raw, err := json.Marshal(s.Widgets)
	require.NoError(t, err)
	var tree any
	require.NoError(t, json.Unmarshal(raw, &tree))

	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, child := range x {
				walk(child)
			}
		case map[string]any:
			app, isDrill := x["app"].(string)
			if !isDrill {
				for _, child := range x {
					walk(child)
				}
				return
			}
			filters, _ := x["filters"].(map[string]any)
			path := drillList[app]
			if app == "reports" {
				report := filters["report"].([]any)[0].(string)
				delete(filters, "report")
				if path = drillList[report]; path == "" {
					path = "/api/v1/orders/reports/" + report
				}
			}
			require.Contains(t, spec.Paths, path, "app %q", app)
			names := map[string]bool{}
			for _, p := range spec.Paths[path].Get.Parameters {
				if ref, ok := p["$ref"].(string); ok {
					names[spec.Components.Parameters[ref[strings.LastIndex(ref, "/")+1:]].Name] = true
				} else {
					names[p["name"].(string)] = true
				}
			}
			for f := range filters {
				require.True(t, names[f], "%s has no query parameter %q", path, f)
			}
			seen[path] = true
		}
	}
	walk(tree)
	require.Contains(t, seen, "/api/v1/crm/leads")
	require.Contains(t, seen, "/api/v1/analytics/leaderboards")
}
