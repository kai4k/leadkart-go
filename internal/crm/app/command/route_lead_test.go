package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution/distributiontest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/stretchr/testify/require"
)

// tenantUoW runs the closure inline, as a tenant transaction would.
type tenantUoW struct{}

func (tenantUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// scene is a company with rules, and the fakes of what routing reads and writes.
type scene struct {
	rules   *distributiontest.FakeRepository
	facts   map[crmlead.ID]command.RoutingFacts
	open    map[string]int
	picks   map[crmlead.ID]*distribution.Pick
	refused map[crmlead.ID][]string
	events  []integrationevents.Event
	asked   []command.CreateReminderCommand
	pending bool
	author  string
}

func newScene(t *testing.T, in distribution.Input) *scene {
	t.Helper()
	s := &scene{rules: distributiontest.NewFakeRepository(), facts: map[crmlead.ID]command.RoutingFacts{}, open: map[string]int{}, picks: map[crmlead.ID]*distribution.Pick{}, refused: map[crmlead.ID][]string{}, author: ids.NewV7().String()}
	if in.Rules != nil || in.FallbackMembershipID != "" || in.FirstCallHours != nil {
		r, err := distribution.NewRules(testTenantID, in, s.author, fixedTime())
		require.NoError(t, err)
		require.NoError(t, s.rules.Add(t.Context(), r))
	}
	return s
}

func (s *scene) RoutingFacts(_ context.Context, _ tenancy.ID, id crmlead.ID) (command.RoutingFacts, error) {
	f, ok := s.facts[id]
	if !ok {
		return command.RoutingFacts{}, command.ErrLeadNotFound
	}
	return f, nil
}

func (s *scene) OpenLeads(_ context.Context, _ tenancy.ID, _ []string) (map[string]int, error) {
	return s.open, nil
}

func (s *scene) RecordPick(_ context.Context, _ tenancy.ID, id crmlead.ID, p *distribution.Pick, _ time.Time) (bool, error) {
	if _, dup := s.picks[id]; dup {
		return false, nil
	}
	s.picks[id] = p
	return true, nil
}

func (s *scene) ReleasePick(_ context.Context, _ tenancy.ID, id crmlead.ID, member string) ([]string, bool, error) {
	if p := s.picks[id]; p == nil || p.Member != member {
		return nil, false, nil
	}
	s.picks[id] = nil
	s.refused[id] = append(s.refused[id], member)
	return s.refused[id], true, nil
}

func (s *scene) RepickLead(_ context.Context, _ tenancy.ID, id crmlead.ID, p distribution.Pick, _ time.Time) error {
	s.picks[id] = &p
	return nil
}

func (s *scene) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	s.events = append(s.events, evs...)
	return nil
}

func (s *scene) HasPendingForLead(context.Context, tenancy.ID, crmlead.ID) (bool, error) {
	return s.pending, nil
}

func (s *scene) Handle(_ context.Context, cmd command.CreateReminderCommand) (command.CreateReminderResult, error) {
	s.asked = append(s.asked, cmd)
	return command.CreateReminderResult{}, nil
}

func (s *scene) route() command.RouteLeadHandler {
	return command.NewRouteLeadHandler(tenantUoW{}, s.rules, s, s, s, s, fixedTime)
}

func (s *scene) lead() crmlead.ID {
	id := crmlead.ID(ids.NewV7().String())
	s.facts[id] = command.RoutingFacts{Facts: distribution.LeadFacts{Pincode: "411001"}}
	return id
}

func twoMembers() (string, string) { return ids.NewV7().String(), ids.NewV7().String() }

// A lead is decided once: the replay of its routing step finds the pick recorded, raises no second event and does not move the
// rotation again.
func TestRouteLead_ReplayIsANoOp(t *testing.T) {
	t.Parallel()
	a, b := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}}})
	first, second := s.lead(), s.lead()
	h := s.route()

	require.NoError(t, h.Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: first}))
	require.NoError(t, h.Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: first}))
	require.Len(t, s.events, 1, "one event for the one decision")
	ev, ok := s.events[0].(integrationevents.CrmLeadRoutedV1)
	require.True(t, ok)
	require.Equal(t, a, ev.Member.String())
	require.Equal(t, 0, ev.RuleIndex)

	require.NoError(t, h.Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: second}))
	require.Len(t, s.events, 2)
	require.Equal(t, b, s.events[1].(integrationevents.CrmLeadRoutedV1).Member.String(), "the replay did not use up a's turn twice")
}

// What routing leaves alone: a lead that is gone, assigned, ended, or of a company with no rules; and a lead no rule takes, which is
// recorded as decided (the pool) and raises nothing.
func TestRouteLead_LeavesWhatIsNotItsToRoute(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindTerritory, Match: distribution.Match{PincodePrefixes: []string{"110"}}, Members: []string{a}}}})
	h := s.route()

	assigned, ended := s.lead(), s.lead()
	s.facts[assigned] = command.RoutingFacts{Assigned: true}
	s.facts[ended] = command.RoutingFacts{Lost: true}
	for _, id := range []crmlead.ID{assigned, ended, crmlead.ID(ids.NewV7().String())} {
		require.NoError(t, h.Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: id}))
	}
	require.Empty(t, s.events)
	require.Empty(t, s.picks, "nothing was decided")

	elsewhere := s.lead() // 411001 matches no rule
	require.NoError(t, h.Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: elsewhere}))
	require.Empty(t, s.events)
	require.Contains(t, s.picks, elsewhere, "decided: the pool")
	require.Nil(t, s.picks[elsewhere])

	none := newScene(t, distribution.Input{})
	require.NoError(t, none.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: none.lead()}))
	require.Empty(t, none.events)
	require.Empty(t, none.picks, "a company with no rules decides nothing")
}

// The cap counts the members' open leads as the counter reads them.
func TestRouteLead_UsesTheOpenLeadCounts(t *testing.T) {
	t.Parallel()
	a, b := twoMembers()
	one := 1
	s := newScene(t, distribution.Input{CapOpenLeads: &one, Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}}})
	s.open[a] = 1
	require.NoError(t, s.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: s.lead()}))
	require.Equal(t, b, s.events[0].(integrationevents.CrmLeadRoutedV1).Member.String())
}

// assigner records what it was asked.
type assigner struct {
	got []command.AssignLeadCommand
	err error
}

func (a *assigner) Handle(_ context.Context, cmd command.AssignLeadCommand) (command.AssignLeadResult, error) {
	a.got = append(a.got, cmd)
	return command.AssignLeadResult{}, a.err
}

// The routed lead is assigned to the member chosen, by the rules' author, only if it is still nobody's; a member who has left or a lead
// that is gone is no failure to retry.
func TestAssignRoutedLead_OnlyIfStillUnassigned(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	as := &assigner{}
	h := command.NewAssignRoutedLeadHandler(as, s.rules, s.route())
	lead := crmlead.ID(ids.NewV7().String())
	require.NoError(t, h.Handle(t.Context(), command.AssignRoutedLeadCommand{TenantID: testTenantID, LeadID: lead, Member: a, RuleIndex: 0}))
	require.Len(t, as.got, 1)
	got := as.got[0]
	require.True(t, got.OnlyIfUnassigned)
	require.Equal(t, a, got.AssigneeMembershipID)
	require.Equal(t, s.author, got.AssignedByMembershipID)
	require.Equal(t, "distribution rule 1", got.Reason)
	require.True(t, got.Scope.Unrestricted())

	for _, gone := range []error{command.ErrAssigneeNotEligible, command.ErrLeadNotFound, command.ErrLeadTerminal} {
		as.err = gone
		require.NoError(t, h.Handle(t.Context(), command.AssignRoutedLeadCommand{TenantID: testTenantID, LeadID: lead, Member: a, RuleIndex: -1}), gone.Error())
	}
	as.err = errors.New("database away")
	require.Error(t, h.Handle(t.Context(), command.AssignRoutedLeadCommand{TenantID: testTenantID, LeadID: lead, Member: a}), "a real failure is retried")
}

// The assign command itself leaves a lead somebody holds alone: no move, no history, no event.
func TestAssignLead_OnlyIfUnassignedLeavesAnOwnedLeadAlone(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	by, first, second := "01923400-0000-7000-8000-cccccccc0006", "01923400-0000-7000-8000-cccccccc0004", "01923400-0000-7000-8000-cccccccc0005"
	_, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: first, AssignedByMembershipID: by, Scope: scopeAll, OnlyIfUnassigned: true})
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: second, AssignedByMembershipID: by, Scope: scopeAll, OnlyIfUnassigned: true})
	require.NoError(t, err)
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	require.Equal(t, first, got.AssigneeMembershipID(), "the first holder keeps the lead")
	require.Len(t, history.ForLead(testTenantID, id), 1)
}

type leaverMembers struct{ gone string }

func (l leaverMembers) IsCurrentMember(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return m != l.gone, nil
}

// A rule set names only members still with the company; the first write creates it, the next replaces it and starts every rotation again.
func TestSetDistributionRules_WritesAndChecksMembers(t *testing.T) {
	t.Parallel()
	a, b := twoMembers()
	repo := distributiontest.NewFakeRepository()
	h := command.NewSetDistributionRulesHandler(repo, leaverMembers{gone: b}, fixedTime)
	by := ids.NewV7().String()
	in := distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}}

	err := h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: in})
	require.ErrorIs(t, err, distribution.ErrInvalid, "a reason is required")

	require.NoError(t, h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: in, Reason: "first rules"}))
	got, err := repo.GetByTenant(t.Context(), testTenantID)
	require.NoError(t, err)
	require.EqualValues(t, 1, got.Version())

	gone := distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}}}
	err = h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: gone, Reason: "with b"})
	require.ErrorIs(t, err, distribution.ErrInvalid)
	err = h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: distribution.Input{FallbackMembershipID: b}, Reason: "fallback b"})
	require.ErrorIs(t, err, distribution.ErrInvalid)
	got, _ = repo.GetByTenant(t.Context(), testTenantID)
	require.EqualValues(t, 1, got.Version(), "a refused write changes nothing")

	require.NoError(t, h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: in, Reason: "again"}))
	got, _ = repo.GetByTenant(t.Context(), testTenantID)
	require.EqualValues(t, 2, got.Version())
}

// The first-call reminder is due the company's hours after the assignment, for the assignee: only when the hours are set, the lead was
// never called and holds no pending reminder; the id follows the assignment, so a redelivery meets its primary key.
func TestFirstCallReminder_OnlyForUncalledLeads(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	four := 4
	s := newScene(t, distribution.Input{FirstCallHours: &four, Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	h := command.NewCreateFirstCallReminderHandler(s.rules, s, s, s, command.FirstCallReminderID)
	lead, called := s.lead(), s.lead()
	s.facts[called] = command.RoutingFacts{Called: true}
	at := fixedTime()

	for _, id := range []crmlead.ID{lead, lead, called} {
		require.NoError(t, h.Handle(t.Context(), command.CreateFirstCallReminderCommand{TenantID: testTenantID, LeadID: id, Assignee: a, AssignmentVersion: 1, AssignedAt: at}))
	}
	require.Len(t, s.asked, 2, "the called lead has none; the other is asked twice with the same id")
	r := s.asked[0]
	require.Equal(t, reminder.TypeFirstCall, r.Type)
	require.Equal(t, a, r.AssignedToMembershipID)
	require.Equal(t, at.Add(4*time.Hour), r.DueAt)
	require.Equal(t, s.asked[0].ID, s.asked[1].ID)
	require.NotEmpty(t, r.ID)

	require.NoError(t, h.Handle(t.Context(), command.CreateFirstCallReminderCommand{TenantID: testTenantID, LeadID: lead, Assignee: a, AssignmentVersion: 2, AssignedAt: at}))
	require.NotEqual(t, s.asked[0].ID, s.asked[2].ID, "another assignment is another reminder")

	none := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	nh := command.NewCreateFirstCallReminderHandler(none.rules, none, none, none, command.FirstCallReminderID)
	require.NoError(t, nh.Handle(t.Context(), command.CreateFirstCallReminderCommand{TenantID: testTenantID, LeadID: none.lead(), Assignee: a, AssignedAt: at}))
	require.Empty(t, none.asked, "no hours, no reminder")
}

// A lead that holds a pending reminder of any type needs no second to-do.
func TestFirstCallReminder_NotWhenAReminderIsPending(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	four := 4
	s := newScene(t, distribution.Input{FirstCallHours: &four, Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	s.pending = true
	h := command.NewCreateFirstCallReminderHandler(s.rules, s, s, s, command.FirstCallReminderID)
	require.NoError(t, h.Handle(t.Context(), command.CreateFirstCallReminderCommand{TenantID: testTenantID, LeadID: s.lead(), Assignee: a, AssignedAt: fixedTime()}))
	require.Empty(t, s.asked)
}

// racingRules loses the race to a rival's first write: the company has none when the handler looks, and has the rival's when it adds.
type racingRules struct {
	*distributiontest.FakeRepository
	rival *distribution.Rules
	raced bool
}

func (r *racingRules) UpdateByID(ctx context.Context, tid tenancy.ID, fn func(*distribution.Rules) (bool, error)) error {
	if !r.raced {
		r.raced = true
		if err := r.Add(ctx, r.rival); err != nil {
			return err
		}
		return distribution.ErrNotFound
	}
	return r.FakeRepository.UpdateByID(ctx, tid, fn)
}

// Two first writes at once are no 500: the one that finds the rival's rules replaces them, and the company ends with the later set.
func TestSetDistributionRules_ARivalsFirstWriteIsReplacedNotAnError(t *testing.T) {
	t.Parallel()
	a, b := twoMembers()
	by := ids.NewV7().String()
	rival, err := distribution.NewRules(testTenantID, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}}, by, fixedTime())
	require.NoError(t, err)
	repo := &racingRules{FakeRepository: distributiontest.NewFakeRepository(), rival: rival}
	h := command.NewSetDistributionRulesHandler(repo, everyoneCurrent{}, fixedTime)

	mine := distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{b}}}}
	require.NoError(t, h.Handle(t.Context(), command.SetDistributionRulesCommand{TenantID: testTenantID, By: by, Input: mine, Reason: "second of two"}))
	got, err := repo.GetByTenant(t.Context(), testTenantID)
	require.NoError(t, err)
	require.Equal(t, []string{b}, got.Items()[0].Members)
	require.EqualValues(t, 2, got.Version())
}

type everyoneCurrent struct{}

func (everyoneCurrent) IsCurrentMember(context.Context, tenancy.ID, string) (bool, error) {
	return true, nil
}

// An imported customer that waits for the member its workbook named is not the rules' to route: no pick, no event.
func TestRouteLead_LeavesACustomerAwaitingItsOwner(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	waiting := s.lead()
	s.facts[waiting] = command.RoutingFacts{AwaitingOwner: true}
	require.NoError(t, s.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: waiting}))
	require.Empty(t, s.events)
	require.Empty(t, s.picks, "the wait for the named owner is not ended by a rule")
}

// A routed import rides its import id as the batch end to end, so the receiver is told once per batch (ADR 0077), not once per lead.
func TestRouteLead_AnImportRidesAsTheBatch(t *testing.T) {
	t.Parallel()
	a, _ := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a}}}})
	imp := ids.NewV7().String()
	require.NoError(t, s.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: s.lead(), ImportID: imp}))
	require.NoError(t, s.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: s.lead()}))
	require.Equal(t, imp, s.events[0].(integrationevents.CrmLeadRoutedV1).BatchID.String())
	require.Zero(t, s.events[1].(integrationevents.CrmLeadRoutedV1).BatchID, "a lead of no import is told on its own")

	as := &assigner{}
	h := command.NewAssignRoutedLeadHandler(as, s.rules, s.route())
	require.NoError(t, h.Handle(t.Context(), command.AssignRoutedLeadCommand{TenantID: testTenantID, LeadID: crmlead.ID(ids.NewV7().String()), Member: a, RuleIndex: 0, BatchID: imp}))
	require.Equal(t, imp, as.got[0].BatchID)
}

// A refused assignment releases the pick and routes the lead again without the refused member, until nobody is left and the lead
// stays in the pool; the replay of a refusal already handled changes nothing.
func TestAssignRoutedLead_ARefusalReleasesThePickAndRoutesAgain(t *testing.T) {
	t.Parallel()
	a, b := twoMembers()
	s := newScene(t, distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{a, b}}}})
	lead, imp := s.lead(), ids.NewV7().String()
	require.NoError(t, s.route().Handle(t.Context(), command.RouteLeadCommand{TenantID: testTenantID, LeadID: lead, ImportID: imp}))
	h := command.NewAssignRoutedLeadHandler(&assigner{err: command.ErrAssigneeNotEligible}, s.rules, s.route())
	refuse := func(member string) {
		t.Helper()
		require.NoError(t, h.Handle(t.Context(), command.AssignRoutedLeadCommand{TenantID: testTenantID, LeadID: lead, Member: member, BatchID: imp}))
	}

	refuse(a)
	require.Len(t, s.events, 2)
	next := s.events[1].(integrationevents.CrmLeadRoutedV1)
	require.Equal(t, b, next.Member.String())
	require.Equal(t, imp, next.BatchID.String(), "still the import's batch")
	require.Equal(t, b, s.picks[lead].Member)

	refuse(a)
	require.Len(t, s.events, 2, "a's refusal was handled")

	refuse(b)
	require.Len(t, s.events, 2)
	require.Nil(t, s.picks[lead], "nobody is left: the pool")
}
