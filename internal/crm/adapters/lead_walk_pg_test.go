package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// A city asked twice in other spellings is one unit, whoever built the filter (the list parser reduces them too): two units of one
// city_key would read the same leads twice and show each of them twice on a page.
func TestFilterUnits_ACityInOtherSpellingsIsOneUnit(t *testing.T) {
	t.Parallel()
	units := adapters.FilterUnits(crmlead.ListFilter{Cities: []string{"Pune", "pune", " PUNE "}})
	require.Len(t, units, 1)
	require.Equal(t, []string{"pune"}, units[0].Cities)

	units = adapters.FilterUnits(crmlead.ListFilter{Cities: []string{"Pune", "NASHIK", "pune", "nashik"}})
	require.Len(t, units, 2, "two cities, each once")
	require.Equal(t, []string{"pune"}, units[0].Cities)
	require.Equal(t, []string{"nashik"}, units[1].Cities)
}
