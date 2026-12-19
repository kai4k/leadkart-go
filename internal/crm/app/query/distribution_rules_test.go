package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution/distributiontest"
)

// A company that never wrote rules reads an empty set; one that did reads them without the rotation positions.
func TestGetDistributionRules_EmptyUntilWrittenAndNeverTheRotation(t *testing.T) {
	t.Parallel()
	repo := distributiontest.NewFakeRepository()
	h := query.NewGetDistributionRulesHandler(repo)

	empty, err := h.Handle(t.Context(), query.GetDistributionRulesQuery{TenantID: testTenantID})
	require.NoError(t, err)
	require.Empty(t, empty.Rules)
	require.NotNil(t, empty.Rules, "an empty list is [], not null")
	require.Zero(t, empty.Version)

	member, by := ids.NewV7().String(), ids.NewV7().String()
	hours := 24
	r, err := distribution.NewRules(testTenantID, distribution.Input{
		Rules:          []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{member}}},
		FirstCallHours: &hours,
	}, by, time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), r))

	got, err := h.Handle(t.Context(), query.GetDistributionRulesQuery{TenantID: testTenantID})
	require.NoError(t, err)
	require.Len(t, got.Rules, 1)
	require.Equal(t, []string{member}, got.Rules[0].Members)
	require.NotNil(t, got.Rules[0].States, "a group with nothing named is [], not null")
	require.Equal(t, &hours, got.FirstCallHours)
	require.Equal(t, by, got.UpdatedBy)
	require.EqualValues(t, 1, got.Version)
}
