//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func manualLeadFor(t *testing.T, tid tenant.ID, p crmlead.Profile) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, p, uuid.NewString(), importedAt)
	require.NoError(t, err)
	return l
}

// The rules round-trip with each rule's rotation position, advance under the update's lock, and a company without rules is not found.
func TestDistributionRepository_RulesRoundTripAndTheRotationAdvances(t *testing.T) {
	pool := crmRepoFixture(t)
	repo := adapters.NewDistributionRepository(pool, pg.NewTransactor(pool))
	tid, a, b, by := tenant.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString(), uuid.NewString()

	_, err := repo.GetByTenant(t.Context(), tid)
	require.ErrorIs(t, err, distribution.ErrNotFound)
	require.ErrorIs(t, repo.UpdateByID(t.Context(), tid, func(*distribution.Rules) (bool, error) { return true, nil }), distribution.ErrNotFound)

	hours, limit := 24, 3
	rules, err := distribution.NewRules(tid, distribution.Input{
		Rules:        []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}},
		CapOpenLeads: &limit, FallbackMembershipID: a, FirstCallHours: &hours,
	}, by, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), rules))

	var picked []string
	for range 3 {
		require.NoError(t, repo.UpdateByID(t.Context(), tid, func(r *distribution.Rules) (bool, error) {
			p, ok := r.Pick(distribution.LeadFacts{}, func(string) int { return 0 })
			require.True(t, ok)
			picked = append(picked, p.Member)
			return true, nil
		}))
	}
	require.Equal(t, []string{a, b, a}, picked, "the rotation is stored between updates")

	got, err := repo.GetByTenant(t.Context(), tid)
	require.NoError(t, err)
	require.Equal(t, &limit, got.CapOpenLeads())
	require.Equal(t, &hours, got.FirstCallHours())
	require.Equal(t, a, got.FallbackMembershipID())
	require.Equal(t, by, got.UpdatedByMembershipID())

	require.NoError(t, repo.UpdateByID(t.Context(), tid, func(*distribution.Rules) (bool, error) { return false, nil }))
}

// A lead is decided once; the open-lead count skips converted and lost leads; the facts read what routing decides on.
func TestDistributionRepository_PicksOpenLeadsAndFacts(t *testing.T) {
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewDistributionRepository(pool, tx)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	tid, member := tenant.ID(ids.NewV7().String()), uuid.NewString()

	pool1 := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Pool One", PhoneE164: "+919876500101", Pincode: "411001", District: "Pune", StateCode: "27"})
	open := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Open", PhoneE164: "+919876500102"})
	won := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Won", PhoneE164: "+919876500103"})
	lost := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Lost", PhoneE164: "+919876500104"})
	for _, l := range []*crmlead.CrmLead{open, won, lost} {
		require.NoError(t, l.Assign(member, member, "test", importedAt))
	}
	require.NoError(t, won.Convert(member, importedAt))
	require.NoError(t, lost.Lose(member, "no interest", importedAt))
	for _, l := range []*crmlead.CrmLead{pool1, open, won, lost} {
		require.NoError(t, leads.Add(t.Context(), l))
	}

	counts, err := repo.OpenLeads(t.Context(), tid, []string{member, uuid.NewString()})
	require.NoError(t, err)
	require.Equal(t, map[string]int{member: 1}, counts, "converted and lost leads are not open")

	facts, err := repo.RoutingFacts(t.Context(), tid, pool1.ID())
	require.NoError(t, err)
	require.Equal(t, command.RoutingFacts{Facts: distribution.LeadFacts{Pincode: "411001", District: "Pune", StateCode: "27"}}, facts)
	facts, err = repo.RoutingFacts(t.Context(), tid, won.ID())
	require.NoError(t, err)
	require.True(t, facts.Assigned)
	require.False(t, facts.Lost)
	facts, err = repo.RoutingFacts(t.Context(), tid, lost.ID())
	require.NoError(t, err)
	require.True(t, facts.Lost)
	_, err = repo.RoutingFacts(t.Context(), tid, crmlead.ID(ids.NewV7().String()))
	require.ErrorIs(t, err, command.ErrLeadNotFound)
	_, err = repo.RoutingFacts(t.Context(), tenant.ID(ids.NewV7().String()), pool1.ID())
	require.ErrorIs(t, err, command.ErrLeadNotFound, "another company's lead is not read")

	pick := &distribution.Pick{Member: member, RuleIndex: 0}
	first, err := repo.RecordPick(t.Context(), tid, pool1.ID(), pick, importedAt)
	require.NoError(t, err)
	second, err := repo.RecordPick(t.Context(), tid, pool1.ID(), nil, importedAt)
	require.NoError(t, err)
	require.True(t, first)
	require.False(t, second, "a lead is decided once")

	has, err := repo.HasPendingForLead(t.Context(), tid, pool1.ID())
	require.NoError(t, err)
	require.False(t, has)
}
