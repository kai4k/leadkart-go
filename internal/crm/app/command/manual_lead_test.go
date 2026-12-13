package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
)

const (
	creatorM  = "01923400-0000-7000-8000-cccccccc00c1"
	teammateM = "01923400-0000-7000-8000-cccccccc00c2"
)

func manualProfile() crmlead.Profile {
	return crmlead.Profile{ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", City: "Indore", Pincode: "452001"}
}

// currentMembers is a command.CurrentMemberChecker over the ids of members still with the company
// (Active or Inactive; a member who left is simply not in the set).
type currentMembers map[string]bool

func (a currentMembers) IsCurrentMember(_ context.Context, _ tenancy.ID, m string) (bool, error) {
	return a[m], nil
}

type teamOf map[string][]string

func (t teamOf) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{}
	for _, id := range t[m] {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

func newCreateLead(leads *crmleadtest.FakeRepository, history *assignmenthistorytest.FakeRepository) command.CreateLeadHandler {
	return command.NewCreateLeadHandler(leads, leads, history, crmleadtest.InlineTenantUoW{}, currentMembers{creatorM: true, teammateM: true}, fixedTime, newTestLeadID, newTestHistoryID)
}

func TestNewCreateLeadHandler_NeedsTheMemberDirectory(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	require.Panics(t, func() {
		command.NewCreateLeadHandler(leads, leads, history, crmleadtest.InlineTenantUoW{}, nil, fixedTime, newTestLeadID, newTestHistoryID)
	}, "the W5 check is never optional: a missing directory is a wiring error, not an open door")
}

func TestCreateLead_StartsNewAndManualAndAssignedToTheCreator(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	id, err := newCreateLead(leads, history).Handle(t.Context(), command.CreateLeadCommand{
		TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: creatorM,
	})
	require.NoError(t, err)
	got, err := leads.GetByID(t.Context(), testTenantID, id)
	require.NoError(t, err)
	require.Equal(t, crmlead.StageNew, got.Stage())
	require.Equal(t, crmlead.SourceManual, got.Source())
	require.Equal(t, creatorM, got.AssigneeMembershipID())
	require.Equal(t, creatorM, got.CreatedByMembershipID())
	rows := history.ForLead(testTenantID, id)
	require.Len(t, rows, 1, "the first assignment has its history row, like any assignment")
	require.Equal(t, creatorM, rows[0].AssignedByMembershipID())
}

// RG2-M5: an explicit assignee is judged by the W5 rule inside the caller's scope, and the check fails
// closed: the zero scope (never resolved) hands a lead to nobody.
func TestCreateLead_AnExplicitAssigneeMustBeEligible(t *testing.T) {
	t.Parallel()
	resolve := func(in leadscope.Input) leadscope.Scope {
		nodes, err := teamOf{creatorM: {teammateM}}.Subtree(t.Context(), tenancy.ID(testTenantID), in.TeamRoot())
		require.NoError(t, err)
		s := leadscope.Resolve(in, nodes)
		return s
	}
	for _, tc := range []struct {
		name     string
		scope    leadscope.Scope
		assignee string
		wantErr  error
	}{
		{"team scope, a teammate", resolve(leadscope.Input{MembershipID: creatorM, Team: true}), teammateM, nil},
		{"all scope, a current member", leadscope.All(), teammateM, nil},
		{"all scope, not a current member", leadscope.All(), "01923400-0000-7000-8000-cccccccc00c9", command.ErrAssigneeNotEligible},
		{"own scope, someone else", resolve(leadscope.Input{MembershipID: creatorM}), teammateM, command.ErrAssigneeNotEligible},
		{"the zero scope", leadscope.Scope{}, teammateM, command.ErrAssigneeNotEligible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			leads, history := newFakeLeads(), newFakeHistory()
			id, err := newCreateLead(leads, history).Handle(t.Context(), command.CreateLeadCommand{
				TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: creatorM, AssigneeMembershipID: tc.assignee,
				Scope: tc.scope,
			})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.Empty(t, leads.ByID, "a refused create leaves no lead")
				return
			}
			require.NoError(t, err)
			got, _ := leads.GetByID(t.Context(), testTenantID, id)
			require.Equal(t, teammateM, got.AssigneeMembershipID())
		})
	}
}

// ADR 0079: an inactive member is still with the company, so a lead may be created for them.
func TestCreateLead_InactiveAssigneeAccepted(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	id, err := newCreateLead(leads, history).Handle(t.Context(), command.CreateLeadCommand{
		TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: creatorM, AssigneeMembershipID: teammateM,
		Scope: leadscope.All(),
	})
	require.NoError(t, err)
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	require.Equal(t, teammateM, got.AssigneeMembershipID())
}

func TestCreateLead_ThePhoneOfAnotherLeadIsRefusedWithItsHolder(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	h := newCreateLead(leads, history)
	first, err := h.Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: creatorM})
	require.NoError(t, err)

	_, err = h.Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: teammateM})
	dup, ok := errors.AsType[command.DuplicatePhoneError](err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, first, dup.ExistingLeadID)
	require.Equal(t, creatorM, dup.ExistingAssigneeMembershipID)
	require.ErrorIs(t, err, command.ErrDuplicatePhone)
	require.Len(t, leads.ByID, 1)
}

func TestCreateLead_InvalidProfileIsTheDomainsRefusal(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	p := manualProfile()
	p.Pincode = ""
	_, err := newCreateLead(leads, newFakeHistory()).Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: p, CreatedByMembershipID: creatorM})
	require.ErrorIs(t, err, crmlead.ErrPincodeInvalid)
}

func newUpdateProfile(leads *crmleadtest.FakeRepository) command.UpdateLeadProfileHandler {
	return command.NewUpdateLeadProfileHandler(leads, leads, crmleadtest.InlineTenantUoW{}, fixedTime)
}

func ptr[T any](v T) *T { return &v }

func TestUpdateLeadProfile_EditsAndStamps(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	id := assignedLead(t, leads, memberA)
	err := newUpdateProfile(leads).Handle(t.Context(), command.UpdateLeadProfileCommand{
		TenantID: testTenantID, LeadID: id, Patch: crmlead.ProfilePatch{City: ptr("Ujjain")}, ChangedByMembershipID: memberA, OnlyAssignedTo: []string{memberA},
	})
	require.NoError(t, err)
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	require.Equal(t, "Ujjain", got.Profile().City)
	require.Equal(t, memberA, got.ProfileUpdatedByMembershipID())
}

func TestUpdateLeadProfile_AnotherMembersLeadIsNotFoundBeforeAnythingElse(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	id := assignedLead(t, leads, memberB)
	// the patch is invalid AND the lead is out of scope: the scope answers first
	err := newUpdateProfile(leads).Handle(t.Context(), command.UpdateLeadProfileCommand{
		TenantID: testTenantID, LeadID: id, Patch: crmlead.ProfilePatch{PhoneE164: ptr("bad")}, ChangedByMembershipID: memberA, OnlyAssignedTo: []string{memberA},
	})
	require.ErrorIs(t, err, command.ErrLeadNotFound)
}

func TestUpdateLeadProfile_APhoneHeldByAnotherLeadIsRefusedButItsOwnIsNot(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	mine := assignedLead(t, leads, memberA) // seedLead phone +919812345678
	other, err := newCreateLead(leads, newFakeHistory()).Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: manualProfile(), CreatedByMembershipID: memberB})
	require.NoError(t, err)

	h := newUpdateProfile(leads)
	err = h.Handle(t.Context(), command.UpdateLeadProfileCommand{
		TenantID: testTenantID, LeadID: mine, Patch: crmlead.ProfilePatch{PhoneE164: ptr("+919876543210")}, ChangedByMembershipID: memberA,
	})
	dup, ok := errors.AsType[command.DuplicatePhoneError](err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, other, dup.ExistingLeadID)

	require.NoError(t, h.Handle(t.Context(), command.UpdateLeadProfileCommand{
		TenantID: testTenantID, LeadID: mine, Patch: crmlead.ProfilePatch{PhoneE164: ptr("+919812345678")}, ChangedByMembershipID: memberA,
	}), "sending the phone the lead already has is not a duplicate of itself")
}
