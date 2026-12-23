package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

var emailChangeAt = time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

// fakeEmailChangeApprovers answers fixed approvers and records what it was asked.
type fakeEmailChangeApprovers struct {
	company       []memberid.ID
	staffTenant   tenancy.ID
	staff         []memberid.ID
	askedRank     int
	askedExcludes memberid.ID
	askedTenant   tenancy.ID
}

func (f *fakeEmailChangeApprovers) CompanyEmailChangeApprovers(_ context.Context, tenantID tenancy.ID, requester memberid.ID, rank int) ([]memberid.ID, error) {
	f.askedRank, f.askedExcludes, f.askedTenant = rank, requester, tenantID
	return f.company, nil
}

func (f *fakeEmailChangeApprovers) StaffEmailChangeApprovers(_ context.Context, tenantID tenancy.ID, requester memberid.ID) (tenancy.ID, []memberid.ID, error) {
	f.askedTenant, f.askedExcludes = tenantID, requester
	return f.staffTenant, f.staff, nil
}

func newEmailChangeSubWith(t *testing.T, approvers command.EmailChangeApproverResolver) (*subscribers.EmailChangeSubscriber, *notificationtest.FakeRepository) {
	t.Helper()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return emailChangeAt }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewEmailChangeSubscriber(create, approvers, slog.New(slog.NewTextHandler(io.Discard, nil))), repo
}

func newEmailChangeSub(t *testing.T) (*subscribers.EmailChangeSubscriber, *notificationtest.FakeRepository) {
	t.Helper()
	return newEmailChangeSubWith(t, &fakeEmailChangeApprovers{})
}

// A new request is announced to everyone who may decide it (review ACR-I4): the company's
// administrators who outrank the requester, or LeadKart staff for a request that is theirs;
// once each (a redelivery is the same notice), opening the request.
func TestEmailChange_NewRequestTellsTheApprovers(t *testing.T) {
	t.Parallel()
	tid, requester, reqID := uuid.New(), uuid.New(), uuid.New()
	a1, a2 := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	approvers := &fakeEmailChangeApprovers{company: []memberid.ID{a1, a2}}
	sub, repo := newEmailChangeSubWith(t, approvers)
	evt := &identityevents.EmailChangeRequestedV1{RequestID: reqID, TenantIDClaim: tid, RequesterMembershipID: requester,
		PersonID: uuid.New(), Approver: "company", RequesterRank: 50, OccurredAtUTC: emailChangeAt}
	require.NoError(t, sub.HandleRequested(t.Context(), evt))
	require.NoError(t, sub.HandleRequested(t.Context(), evt)) // redelivered
	require.Equal(t, 50, approvers.askedRank)
	require.Equal(t, memberid.ID(requester.String()), approvers.askedExcludes)
	for _, to := range []memberid.ID{a1, a2} {
		got := inbox(t, repo, tid, to)
		require.Len(t, got, 1)
		require.Equal(t, notification.CategoryApprovalRequested, got[0].Category())
		target, ok := got[0].Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetEmailChangeRequest, ID: reqID.String()}, target)
	}

	staffTenant := uuid.New()
	s1 := memberid.ID(uuid.NewString())
	staffApprovers := &fakeEmailChangeApprovers{staffTenant: tenancy.ID(staffTenant.String()), staff: []memberid.ID{s1}}
	staffSub, staffRepo := newEmailChangeSubWith(t, staffApprovers)
	require.NoError(t, staffSub.HandleRequested(t.Context(), &identityevents.EmailChangeRequestedV1{RequestID: reqID, TenantIDClaim: tid,
		RequesterMembershipID: requester, PersonID: uuid.New(), Approver: "platform", RequesterRank: 0, OccurredAtUTC: emailChangeAt}))
	// The resolver learns whose request it is (in LeadKart's own tenant only super users decide).
	require.Equal(t, tenancy.ID(tid.String()), staffApprovers.askedTenant)
	require.Equal(t, memberid.ID(requester.String()), staffApprovers.askedExcludes)
	got := inbox(t, staffRepo, staffTenant, s1)
	require.Len(t, got, 1)
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetStaffEmailChangeRequest, ID: reqID.String()}, target)
	require.Empty(t, inbox(t, staffRepo, tid, memberid.ID(requester.String())))

	// nobody to tell: acknowledged, nothing written
	none, noneRepo := newEmailChangeSubWith(t, &fakeEmailChangeApprovers{})
	require.NoError(t, none.HandleRequested(t.Context(), evt))
	require.Empty(t, noneRepo.Store)
}

// Re-review 2 RR2-M5: a company request that became staff's (its requester was made an owner or
// a super-admin member) is announced to staff exactly as a request that was staff's from the
// start: once, opening the staff view of the request.
func TestEmailChange_ARequestMovedToStaffTellsStaff(t *testing.T) {
	t.Parallel()
	tid, requester, reqID, staffTenant := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	s1 := memberid.ID(uuid.NewString())
	approvers := &fakeEmailChangeApprovers{staffTenant: tenancy.ID(staffTenant.String()), staff: []memberid.ID{s1}}
	sub, repo := newEmailChangeSubWith(t, approvers)
	evt := &identityevents.EmailChangeRequestReroutedV1{RequestID: reqID, TenantIDClaim: tid, RequesterMembershipID: requester,
		PersonID: uuid.New(), OccurredAtUTC: emailChangeAt}
	require.NoError(t, sub.HandleRerouted(t.Context(), evt))
	require.NoError(t, sub.HandleRerouted(t.Context(), evt)) // redelivered
	require.Equal(t, tenancy.ID(tid.String()), approvers.askedTenant)
	require.Equal(t, memberid.ID(requester.String()), approvers.askedExcludes)
	got := inbox(t, repo, staffTenant, s1)
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryApprovalRequested, got[0].Category())
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetStaffEmailChangeRequest, ID: reqID.String()}, target)
}

// ADR 0078: the member whose sign-in email changed is told in their inbox, once per change
// (a redelivery is the same notice), with the page the web opens; a change with no inbox
// named (nobody to tell) writes nothing.
func TestEmailChange_TellsTheMemberWhoseEmailChanged(t *testing.T) {
	t.Parallel()
	sub, repo := newEmailChangeSub(t)
	tid, member := uuid.New(), uuid.New()
	evt := &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), OldEmail: faketest.New(t).Email("old"), NewEmail: "new@e.test", ChangedBy: uuid.New(),
		NotifyTenantID: tid.String(), NotifyMembershipID: member.String(), OccurredAtUTC: emailChangeAt,
	}
	require.NoError(t, sub.HandleEmailChanged(t.Context(), evt))
	require.NoError(t, sub.HandleEmailChanged(t.Context(), evt)) // redelivered

	got := inbox(t, repo, tid, memberid.ID(member.String()))
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryEmailChange, got[0].Category())
	require.Contains(t, got[0].Body(), "new@e.test")
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetAccount}, target)

	silent, silentRepo := newEmailChangeSub(t)
	require.NoError(t, silent.HandleEmailChanged(t.Context(), &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), NewEmail: faketest.New(t).Email("x"), OccurredAtUTC: emailChangeAt,
	}))
	require.Empty(t, silentRepo.Store)
}

// ADR 0079 amendment, goal 5: a company's email change moves only that company's membership, so
// the member is told they now sign in to this company with the new address and were signed out
// here; never that every device was (their other companies keep their sessions). The staff
// re-address of a person (no move) still says every device.
func TestEmailChange_ACompanysChangeSaysThisCompanyOnly(t *testing.T) {
	t.Parallel()
	sub, repo := newEmailChangeSub(t)
	tid, member := uuid.New(), uuid.New()
	require.NoError(t, sub.HandleEmailChanged(t.Context(), &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), MovedToPersonID: uuid.New(), TenantID: tid, OldEmail: "old@e.test", NewEmail: "new@e.test",
		ChangedBy: uuid.New(), NotifyTenantID: tid.String(), NotifyMembershipID: member.String(), OccurredAtUTC: emailChangeAt,
	}))
	got := inbox(t, repo, tid, memberid.ID(member.String()))
	require.Len(t, got, 1)
	require.Equal(t, "You now sign in to this company with new@e.test. You were signed out of this company.", got[0].Body())

	staff, staffRepo := newEmailChangeSub(t)
	require.NoError(t, staff.HandleEmailChanged(t.Context(), &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), OldEmail: "old@e.test", NewEmail: "new@e.test", ChangedBy: uuid.New(),
		NotifyTenantID: tid.String(), NotifyMembershipID: member.String(), OccurredAtUTC: emailChangeAt,
	}))
	require.Equal(t, "You now sign in with new@e.test. Every device was signed out.", inbox(t, staffRepo, tid, memberid.ID(member.String()))[0].Body())
}

// A denied request tells the requester, with the reason.
func TestEmailChange_TellsTheRequesterTheirRequestWasDenied(t *testing.T) {
	t.Parallel()
	sub, repo := newEmailChangeSub(t)
	tid, requester := uuid.New(), uuid.New()
	require.NoError(t, sub.HandleDenied(t.Context(), &identityevents.EmailChangeRequestDeniedV1{
		RequestID: uuid.New(), TenantIDClaim: tid, RequesterMembershipID: requester, PersonID: uuid.New(),
		DecidedByMembership: uuid.New(), Reason: "Use your work address", OccurredAtUTC: emailChangeAt,
	}))
	got := inbox(t, repo, tid, memberid.ID(requester.String()))
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryEmailChange, got[0].Category())
	require.Contains(t, got[0].Body(), "Use your work address")
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.TargetAccount, target.Kind)
}
