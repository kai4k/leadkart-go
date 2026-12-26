package ports

import (
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
)

// Clients type their metric lists from these schemas, so each must name exactly what Go uses.
func TestSpecNamesEveryMetric(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Enum       []string             `yaml:"enum"`
				Properties map[string]yaml.Node `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	schemas := spec.Components.Schemas

	assert.ElementsMatch(t, query.BoardMetrics, schemas["LeaderboardMetric"].Enum)
	for name, want := range map[string][]string{
		"ActivityTargetValues":  activitytarget.Metrics,
		"ActivityTargetChanges": activitytarget.Metrics,
		"ActivityChanges":       slices.Collect(maps.Keys(metricsOf("billed", activity.Counts{}))),
		"ActivityMetrics":       slices.Collect(maps.Keys(metricsOf("billed", activity.Counts{}))),
		"GrowthFigures":         query.GrowthMetrics,
		"GrowthChanges":         query.GrowthMetrics,
	} {
		assert.ElementsMatch(t, want, slices.Collect(maps.Keys(schemas[name].Properties)), name)
	}
}
