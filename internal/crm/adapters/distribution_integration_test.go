//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
)

func manualLeadFor(t *testing.T, tid tenancy.ID, p crmlead.Profile) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, p, uuid.NewString(), importedAt)
	require.NoError(t, err)
	return l
}

// The rules round-trip with each rule's rotation position, advance under the update's lock, and a company without rules is not found.
func TestDistributionRepository_RulesRoundTripAndTheRotationAdvances(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewDistributionRepository(pool, pg.NewTransactor(pool))
	tid, a, b, by := tenancy.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString(), uuid.NewString()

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
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewDistributionRepository(pool, tx)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	tid, member := tenancy.ID(ids.NewV7().String()), uuid.NewString()

	pool1 := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Pool One", PhoneE164: "+919876500101", Pincode: "411001", District: "Pune", StateCode: "27"})
	open := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Open", PhoneE164: "+919876500102"})
	won := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Won", PhoneE164: "+919876500103"})
	lost := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Lost", PhoneE164: "+919876500104"})
	for _, l := range []*crmlead.CrmLead{open, won, lost} {
		require.NoError(t, l.Assign(member, member, "test", importedAt))
	}
	require.NoError(t, won.Convert(member, importedAt))
	require.NoError(t, lost.Lose(member, crmlead.LostOther, "no interest", importedAt))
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
	_, err = repo.RoutingFacts(t.Context(), tenancy.ID(ids.NewV7().String()), pool1.ID())
	require.ErrorIs(t, err, command.ErrLeadNotFound, "another company's lead is not read")

	pick := &distribution.Pick{Member: member, RuleIndex: 0}
	first, err := repo.RecordPick(t.Context(), tid, pool1.ID(), pick, importedAt)
	require.NoError(t, err)
	second, err := repo.RecordPick(t.Context(), tid, pool1.ID(), nil, importedAt)
	require.NoError(t, err)
	require.True(t, first)
	require.False(t, second, "a lead is decided once")

	refused, released, err := repo.ReleasePick(t.Context(), tid, pool1.ID(), member)
	require.NoError(t, err)
	require.True(t, released)
	require.Equal(t, []string{member}, refused)
	_, released, err = repo.ReleasePick(t.Context(), tid, pool1.ID(), member)
	require.NoError(t, err)
	require.False(t, released, "a replay finds it released")
	held, err := repo.OpenLeads(t.Context(), tid, []string{member})
	require.NoError(t, err)
	require.Equal(t, counts[member], held[member], "a released pick no longer counts against the member")

	other := uuid.NewString()
	require.NoError(t, repo.RepickLead(t.Context(), tid, pool1.ID(), distribution.Pick{Member: other, RuleIndex: 1}, importedAt))
	held, err = repo.OpenLeads(t.Context(), tid, []string{other})
	require.NoError(t, err)
	require.Equal(t, 1, held[other])

	has, err := repo.HasPendingForLead(t.Context(), tid, pool1.ID())
	require.NoError(t, err)
	require.False(t, has)
}

// capture records the events a handler raises.
type capture struct{ events []integrationevents.Event }

func (c *capture) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	c.events = append(c.events, evs...)
	return nil
}

// A burst of leads decided before any assignment lands is held to the cap: the picks already made count as the member's open leads, so
// with a cap of one over two members the third lead of a batch finds both full and stays in the pool.
func TestRouteLead_TheCapHoldsAcrossABurst(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewDistributionRepository(pool, tx)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	tid, a, b, by := tenancy.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString(), uuid.NewString()
	one := 1
	rules, err := distribution.NewRules(tid, distribution.Input{CapOpenLeads: &one, Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}}}, by, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), rules))

	out := &capture{}
	route := command.NewRouteLeadHandler(tx, repo, repo, repo, repo, out, func() time.Time { return importedAt })
	var routed []crmlead.ID
	for i := range 3 {
		l := manualLeadFor(t, tid, crmlead.Profile{ContactName: "Burst", PhoneE164: "+9198765002" + strconv.Itoa(10+i)})
		require.NoError(t, leads.Add(t.Context(), l))
		routed = append(routed, l.ID())
	}
	for _, id := range routed { // none of them is assigned yet: the assignment is the next step
		require.NoError(t, route.Handle(t.Context(), command.RouteLeadCommand{TenantID: tid, LeadID: id}))
	}
	require.Len(t, out.events, 2, "the third lead finds both members at the cap and stays in the pool")
	got := map[string]int{}
	for _, e := range out.events {
		got[e.(integrationevents.CrmLeadRoutedV1).Member.String()]++
	}
	require.Equal(t, map[string]int{a: 1, b: 1}, got)
}

// A customer that waits for the member its workbook named says so in its routing facts; and an assignment that only fills an empty
// owner leaves it waiting, so the member who arrives later still gets it.
func TestDistributionRepository_ACustomerAwaitingItsOwnerIsNotRoutedOrAssigned(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewDistributionRepository(pool, tx)
	leads := adapters.NewCrmLeadRepository(pool, tx)
	tid, importer, rep, joined := tenancy.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString(), uuid.NewString()
	keys := crmlead.OwnerKeys{Mobile: "+919829000777"}
	waiting := waitingCustomer(t, tid, "Waiting", "+919876500777", importer, keys)
	require.NoError(t, leads.AddMany(t.Context(), tid, []*crmlead.CrmLead{waiting}))

	facts, err := repo.RoutingFacts(t.Context(), tid, waiting.ID())
	require.NoError(t, err)
	require.True(t, facts.AwaitingOwner)

	assign := command.NewAssignLeadHandler(leads, adapters.NewAssignmentHistoryRepository(pool, tx), adapters.NewReminderRepository(pool, tx), tx, anyMember{},
		func() time.Time { return importedAt }, func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	_, err = assign.Handle(withTenantCtx(t.Context(), uuid.MustParse(tid.String())), command.AssignLeadCommand{TenantID: tid, LeadID: waiting.ID(), AssigneeMembershipID: rep, AssignedByMembershipID: rep, Reason: "distribution rule 1",
		Scope: leadscope.All(), OnlyIfUnassigned: true})
	require.NoError(t, err)
	got, err := leads.GetByID(t.Context(), tid, waiting.ID())
	require.NoError(t, err)
	require.Empty(t, got.AssigneeMembershipID(), "a rule does not end the wait for the named owner")
	require.Equal(t, keys, got.PendingOwner())

	require.NoError(t, leads.UpdateByID(t.Context(), tid, waiting.ID(), func(l *crmlead.CrmLead) (bool, error) {
		return l.ClaimOwner(keys, joined, uuid.NewString(), importedAt)
	}))
	got, err = leads.GetByID(t.Context(), tid, waiting.ID())
	require.NoError(t, err)
	require.Equal(t, joined, got.AssigneeMembershipID(), "the owner who joins later gets the customer")
}

type anyMember struct{}

func (anyMember) IsCurrentMember(context.Context, tenancy.ID, string) (bool, error) { return true, nil }

// Two first writes of a company's rules: the second finds the first and is told so, writing nothing.
func TestDistributionRepository_ASecondFirstWriteIsErrExists(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewDistributionRepository(pool, pg.NewTransactor(pool))
	tid, a, by := tenancy.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString()
	in := distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}}
	first, err := distribution.NewRules(tid, in, by, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), first))
	second, err := distribution.NewRules(tid, in, by, importedAt)
	require.NoError(t, err)
	require.ErrorIs(t, repo.Add(t.Context(), second), distribution.ErrExists)
}
