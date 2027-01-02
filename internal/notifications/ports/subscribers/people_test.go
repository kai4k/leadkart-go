package subscribers_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	peopleevents "github.com/leadkart/leadkart-go/internal/people/integrationevents"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

type fakePeopleApprovers []memberid.ID

func (f fakePeopleApprovers) PeopleApprovers(context.Context, tenancy.ID, string, memberid.ID) ([]memberid.ID, error) {
	return f, nil
}

func newPeopleCreate(repo *notificationtest.FakeRepository) command.CreateNotificationHandler {
	return command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow },
		func() notification.ID { return notification.ID(ids.NewV7().String()) })
}

func requireOneNotice(t *testing.T, repo *notificationtest.FakeRepository, tenantID, member uuid.UUID, category notification.Category, target notification.Target) {
	t.Helper()
	got := noticesFor(t, repo, tenantID, member)
	require.Len(t, got, 1)
	require.Equal(t, category, got[0].Category())
	have, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, target, have)
}

func leaveFact(manager *uuid.UUID) peopleevents.LeaveFact {
	return peopleevents.LeaveFact{
		TenantIDClaim: uuid.New(), LeaveRequestID: uuid.New(), MembershipID: uuid.New(),
		FromDate: "2026-12-03", ToDate: "2026-12-04", ManagerMembershipID: manager, OccurredAtUTC: alertNow,
	}
}

func TestLeaveRequested_NotifiesTheManagerOrTheApprovers(t *testing.T) {
	t.Parallel()
	manager, approver := uuid.New(), uuid.New()
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewPeopleSubscriber(newPeopleCreate(repo), fakePeopleApprovers{memberid.ID(approver.String())}, slog.New(slog.DiscardHandler))

	with := &peopleevents.LeaveRequestedV1{LeaveFact: leaveFact(&manager)}
	require.NoError(t, sub.HandleLeaveRequested(t.Context(), with))
	requireOneNotice(t, repo, with.TenantIDClaim, manager, notification.CategoryLeaveRequest,
		notification.Target{Kind: notification.TargetLeaveRequest, ID: with.LeaveRequestID.String()})
	require.Empty(t, noticesFor(t, repo, with.TenantIDClaim, approver))

	without := &peopleevents.LeaveRequestedV1{LeaveFact: leaveFact(nil)}
	require.NoError(t, sub.HandleLeaveRequested(t.Context(), without))
	requireOneNotice(t, repo, without.TenantIDClaim, approver, notification.CategoryLeaveRequest,
		notification.Target{Kind: notification.TargetLeaveRequest, ID: without.LeaveRequestID.String()})
}

func TestLeaveDecided_NotifiesTheMember(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewPeopleSubscriber(newPeopleCreate(repo), fakePeopleApprovers{}, slog.New(slog.DiscardHandler))
	evt := &peopleevents.LeaveApprovedV1{LeaveFact: leaveFact(nil)}
	require.NoError(t, sub.HandleLeaveApproved(t.Context(), evt))
	requireOneNotice(t, repo, evt.TenantIDClaim, evt.MembershipID, notification.CategoryLeaveDecided,
		notification.Target{Kind: notification.TargetLeaveRequest, ID: evt.LeaveRequestID.String()})
}

func TestPeopleNotices_RedeliveryIsOneNotice(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewPeopleSubscriber(newPeopleCreate(repo), fakePeopleApprovers{}, slog.New(slog.DiscardHandler))
	evt := &peopleevents.DailyReportDueV1{TenantIDClaim: uuid.New(), MembershipID: uuid.New(), BusinessDate: "2026-12-03", OccurredAtUTC: alertNow}
	for range 2 {
		require.NoError(t, sub.HandleReportDue(t.Context(), evt))
	}
	requireOneNotice(t, repo, evt.TenantIDClaim, evt.MembershipID, notification.CategoryDailyReportDue,
		notification.Target{Kind: notification.TargetMyDay})
}

func TestTaskSubmitted_NotifiesTheReviewer(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewTaskReviewSubscriber(newPeopleCreate(repo))
	evt := &tasksevents.WorkItemSubmittedV1{
		WorkItemID: uuid.New(), TenantIDClaim: uuid.New(), AssignedToMembershipID: uuid.New(), ReviewerMembershipID: uuid.New(), OccurredAtUTC: alertNow,
	}
	require.NoError(t, sub.HandleSubmitted(delivery(t, uuid.NewString()), evt))
	requireOneNotice(t, repo, evt.TenantIDClaim, evt.ReviewerMembershipID, notification.CategoryWorkItemReview,
		notification.Target{Kind: notification.TargetWorkItem, ID: evt.WorkItemID.String()})
}
