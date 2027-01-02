package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
		command.NewAutoCompleteBySourceHandler(repo, clock))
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
		ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 1, Reason: "insufficient_funds", S138Eligible: true,
		MemoReceivedOn: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), RecordedByMembershipID: recorder,
	}
	require.NoError(t, sub.HandleBounced(t.Context(), evt))
	require.NoError(t, sub.HandleBounced(t.Context(), evt), "a redelivery is a no-op")

	w := openOf(repo, "cheque_demand_notice", cheque+":1")
	require.NotNil(t, w)
	require.Equal(t, recorder, w.AssignedToMembershipID())
	require.Equal(t, time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC), w.DueAt(), "30 days after the memo")
	require.Equal(t, lead, w.LeadID(), "the task follows the customer lead on reassignment")
	require.Equal(t, tenancy.ID(tid), w.TenantID())
	require.Len(t, repo.ByID, 1)
}

func TestChequeBounced_ATechnicalReturnNeedsNoTask(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	sub := newChequeSub(repo, at)
	require.NoError(t, sub.HandleBounced(t.Context(), &ordersevents.ChequeBouncedV1{
		ChequeID: uuid.NewString(), TenantIDClaim: uuid.New(), CustomerLeadID: uuid.NewString(), Reason: "technical",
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
		ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 1, Reason: "payment_stopped", S138Eligible: true,
		MemoReceivedOn: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), RecordedByMembershipID: recorder,
	}))
	served := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	notice := &ordersevents.ChequeNoticeSentV1{
		ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 1, SentOn: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		ServedOn: &served, RecordedByMembershipID: recorder,
	}
	require.NoError(t, sub.HandleNoticeSent(t.Context(), notice))
	require.NoError(t, sub.HandleNoticeSent(t.Context(), notice), "a redelivery is a no-op")

	require.Nil(t, openOf(repo, "cheque_demand_notice", cheque+":1"), "the notice was sent: that task is done")
	w := openOf(repo, "cheque_payment_window", cheque+":1")
	require.NotNil(t, w)
	require.Equal(t, time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), w.DueAt(), "15 days after service")
	require.Contains(t, w.Title(), "2 Jan 2027")
	require.Contains(t, w.Title(), "3 Jan 2027", "the complaint window opens the day after")
	require.Len(t, repo.ByID, 2)

	// the notice is re-recorded with the corrected service date: the deadline moves (RCV-M14)
	corrected := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	fixed := *notice
	fixed.ServedOn = &corrected
	require.NoError(t, sub.HandleNoticeSent(t.Context(), &fixed))
	require.NoError(t, sub.HandleNoticeSent(t.Context(), &fixed), "a redelivery of the correction is a no-op")
	w = openOf(repo, "cheque_payment_window", cheque+":1")
	require.NotNil(t, w)
	require.Equal(t, time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC), w.DueAt(), "15 days after the corrected service")
	require.Len(t, repo.ByID, 3, "the task with the old deadline was cancelled, not left open")
}

// A settlement or a re-presentation closes the bounce's legal follow-ups; a second bounce of the same
// cheque gets its own demand-notice task instead of being swallowed by the first (RCV-I9).
func TestChequeSettledOrRepresented_ClosesTheBounceFollowUps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	sub := newChequeSub(repo, now)
	tid, recorder, cheque, lead := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	bounce := func(presentation int) *ordersevents.ChequeBouncedV1 {
		return &ordersevents.ChequeBouncedV1{
			ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: presentation, Reason: "insufficient_funds", S138Eligible: true,
			MemoReceivedOn: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), RecordedByMembershipID: recorder,
		}
	}
	served := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	require.NoError(t, sub.HandleBounced(t.Context(), bounce(1)))
	require.NoError(t, sub.HandleNoticeSent(t.Context(), &ordersevents.ChequeNoticeSentV1{
		ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 1, SentOn: served, ServedOn: &served, RecordedByMembershipID: recorder,
	}))
	require.NotNil(t, openOf(repo, "cheque_payment_window", cheque+":1"))

	// re-presented: the first bounce's follow-ups end
	represented := &ordersevents.ChequeRepresentedV1{ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 2, BouncedPresentation: 1, RecordedByMembershipID: recorder}
	require.NoError(t, sub.HandleRepresented(t.Context(), represented))
	require.NoError(t, sub.HandleRepresented(t.Context(), represented), "a redelivery is a no-op")
	require.Nil(t, openOf(repo, "cheque_payment_window", cheque+":1"))

	// it bounces again: a new demand-notice task with its own deadline
	require.NoError(t, sub.HandleBounced(t.Context(), bounce(2)))
	require.NotNil(t, openOf(repo, "cheque_demand_notice", cheque+":2"), "the second bounce has its own task")

	// the drawer pays: the second bounce's task is done
	require.NoError(t, sub.HandleSettled(t.Context(), &ordersevents.ChequeSettledV1{ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 2, SettledOn: now, RecordedByMembershipID: recorder}))
	require.Nil(t, openOf(repo, "cheque_demand_notice", cheque+":2"))
	for _, w := range repo.ByID {
		require.True(t, w.State().IsTerminal(), "no legal follow-up of a settled cheque stays open: %s %s", w.Source().EntityType, w.State())
	}
}

func TestChequeNoticeSent_WithoutAServiceDateOpensNoWindow(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	sub := newChequeSub(repo, at)
	require.NoError(t, sub.HandleNoticeSent(t.Context(), &ordersevents.ChequeNoticeSentV1{
		ChequeID: uuid.NewString(), TenantIDClaim: uuid.New(), CustomerLeadID: uuid.NewString(), SentOn: at, RecordedByMembershipID: uuid.NewString(),
	}))
	require.Empty(t, repo.ByID)
}

// A settlement recorded by mistake and undone brings the legal follow-up back: the demand notice while none was sent,
// else the payment window of the sent notice.
func TestChequeSettlementUndone_ReopensTheFollowUpThatIsDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	repo := workitemtest.NewFakeRepository()
	sub := newChequeSub(repo, now)
	tid, recorder, cheque, lead := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	memo := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	undone := ordersevents.ChequeSettlementUndoneV1{
		ChequeID: cheque, TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, Presentation: 1, Reason: "payment_stopped",
		S138Eligible: true, MemoReceivedOn: memo, RecordedByMembershipID: recorder,
	}
	require.NoError(t, sub.HandleSettlementUndone(t.Context(), &undone))
	require.NoError(t, sub.HandleSettlementUndone(t.Context(), &undone), "a redelivery is a no-op")
	require.NotNil(t, openOf(repo, "cheque_demand_notice", cheque+":1"))
	require.Len(t, repo.ByID, 1)

	sent, served := memo.AddDate(0, 0, 2), memo.AddDate(0, 0, 5)
	other := undone
	other.ChequeID, other.NoticeSentOn, other.NoticeServedOn = uuid.NewString(), &sent, &served
	require.NoError(t, sub.HandleSettlementUndone(t.Context(), &other))
	require.Nil(t, openOf(repo, "cheque_demand_notice", other.ChequeID+":1"))
	require.NotNil(t, openOf(repo, "cheque_payment_window", other.ChequeID+":1"))

	filed := undone
	filed.ChequeID, filed.ComplaintFiled = uuid.NewString(), true
	require.NoError(t, sub.HandleSettlementUndone(t.Context(), &filed))
	require.Nil(t, openOf(repo, "cheque_demand_notice", filed.ChequeID+":1"), "the complaint is filed: nothing is due")
}
