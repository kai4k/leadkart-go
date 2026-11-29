package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
	"github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

func newChequeSub(repo *workitemtest.FakeRepository, now time.Time) *subscribers.ChequeSubscriber {
	clock := func() time.Time { return now }
	newID := func() workitem.ID { return workitem.ID(uuid.NewString()) }
	return subscribers.NewChequeSubscriber(
		command.NewAutoCreateChequeFollowUpHandler(repo, clock, newID),
		command.NewAutoCompleteBySourceHandler(repo, clock),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func openOf(repo *workitemtest.FakeRepository, entityType, chequeID string) *workitem.WorkItem {
	for _, w := range repo.ByID {
		if w.Source().EntityType == entityType && w.Source().EntityID == chequeID && !w.State().IsTerminal() {
			return w
		}
	}
	return nil
}

func TestChequeBounced_AsksTheRecorderForTheDemandNoticeWithinThirtyDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	sub := newChequeSub(repo, now)
	tid, recorder, cheque, lead := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	evt := &ordersevents.ChequeBouncedV1{
		ChequeID: cheque, TenantID: tid, CustomerLeadID: lead, Reason: "insufficient_funds", S138Eligible: true,
		MemoReceivedOn: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), RecordedByMembershipID: recorder,
	}
	require.NoError(t, sub.HandleBounced(t.Context(), evt))
	require.NoError(t, sub.HandleBounced(t.Context(), evt), "a redelivery is a no-op")

	w := openOf(repo, "cheque_demand_notice", cheque)
	require.NotNil(t, w)
	require.Equal(t, recorder, w.AssignedToMembershipID())
	require.Equal(t, time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC), w.DueAt(), "30 days after the memo")
	require.Equal(t, lead, w.LeadID(), "the task follows the customer lead on reassignment")
	require.Equal(t, tenant.ID(tid), w.TenantID())
	require.Len(t, repo.ByID, 1)
}

func TestChequeBounced_ATechnicalReturnNeedsNoTask(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	sub := newChequeSub(repo, at)
	require.NoError(t, sub.HandleBounced(t.Context(), &ordersevents.ChequeBouncedV1{
		ChequeID: uuid.NewString(), TenantID: uuid.NewString(), CustomerLeadID: uuid.NewString(), Reason: "technical",
		S138Eligible: false, MemoReceivedOn: at, RecordedByMembershipID: uuid.NewString(),
	}))
	require.Empty(t, repo.ByID)
}

func TestChequeNoticeSent_CompletesTheNoticeTaskAndOpensThePaymentWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	sub := newChequeSub(repo, now)
	tid, recorder, cheque, lead := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	require.NoError(t, sub.HandleBounced(t.Context(), &ordersevents.ChequeBouncedV1{
		ChequeID: cheque, TenantID: tid, CustomerLeadID: lead, Reason: "payment_stopped", S138Eligible: true,
		MemoReceivedOn: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), RecordedByMembershipID: recorder,
	}))
	served := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	notice := &ordersevents.ChequeNoticeSentV1{
		ChequeID: cheque, TenantID: tid, CustomerLeadID: lead, SentOn: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		ServedOn: &served, RecordedByMembershipID: recorder,
	}
	require.NoError(t, sub.HandleNoticeSent(t.Context(), notice))
	require.NoError(t, sub.HandleNoticeSent(t.Context(), notice), "a redelivery is a no-op")

	require.Nil(t, openOf(repo, "cheque_demand_notice", cheque), "the notice was sent: that task is done")
	w := openOf(repo, "cheque_payment_window", cheque)
	require.NotNil(t, w)
	require.Equal(t, time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), w.DueAt(), "15 days after service")
	require.Contains(t, w.Title(), "2 Jan 2027")
	require.Contains(t, w.Title(), "3 Jan 2027", "the complaint window opens the day after")
}

func TestChequeNoticeSent_WithoutAServiceDateOpensNoWindow(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	sub := newChequeSub(repo, at)
	require.NoError(t, sub.HandleNoticeSent(t.Context(), &ordersevents.ChequeNoticeSentV1{
		ChequeID: uuid.NewString(), TenantID: uuid.NewString(), CustomerLeadID: uuid.NewString(), SentOn: at, RecordedByMembershipID: uuid.NewString(),
	}))
	require.Empty(t, repo.ByID)
}
