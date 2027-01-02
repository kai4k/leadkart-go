package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type fixedReceivableRecipients struct {
	accounts []memberid.ID
	owner    memberid.ID
	hasOwner bool
}

func (f fixedReceivableRecipients) AccountsRecipients(context.Context, tenancy.ID) ([]memberid.ID, error) {
	return f.accounts, nil
}

func (f fixedReceivableRecipients) LeadOwner(context.Context, tenancy.ID, string) (memberid.ID, bool, error) {
	return f.owner, f.hasOwner, nil
}

func newReceivableSub(repo *notificationtest.FakeRepository, r command.ReceivableAlertRecipientResolver) *subscribers.ReceivableAlertSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewReceivableAlertSubscriber(create, r, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func inbox(t *testing.T, repo *notificationtest.FakeRepository, tid uuid.UUID, m memberid.ID) []*notification.Notification {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenancy.ID(tid.String()), m, notification.ListFilter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	return page.Items
}

func TestReceivableAlerts_OverdueReachesAccountsAndTheLeadOwnerOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct, owner := memberid.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct, owner}, owner: owner, hasOwner: true})

	err := sub.HandleOverdue(t.Context(), &ordersevents.InvoiceOverdueV1{
		InvoiceID: uuid.NewString(), TenantIDClaim: tid, CustomerLeadID: uuid.NewString(), InvoiceNumber: "INV/2026-27/00007",
		DueOn: time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC), DaysPastDue: 14, OutstandingPaise: 123456, ScannedAtUTC: alertNow,
	})
	require.NoError(t, err)
	for _, m := range []memberid.ID{acct, owner} {
		items := inbox(t, repo, tid, m)
		require.Len(t, items, 1, "one notification each; the owner who is also in accounts is told once")
		require.Equal(t, notification.CategoryInvoiceOverdue, items[0].Category())
		require.Contains(t, items[0].Title(), "14 days overdue")
		require.Contains(t, items[0].Body(), "Rs 1234.56")
	}
}

func TestReceivableAlerts_DueTodayAndDueSoonTitles(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct}})
	for _, days := range []int{0, 3} {
		require.NoError(t, sub.HandleDueSoon(t.Context(), &ordersevents.InvoiceDueSoonV1{
			InvoiceID: uuid.NewString(), TenantIDClaim: tid, CustomerLeadID: uuid.NewString(), InvoiceNumber: "INV/9",
			DueOn: alertNow, DaysToDue: days, OutstandingPaise: 100, ScannedAtUTC: alertNow,
		}))
	}
	titles := map[string]bool{}
	for _, n := range inbox(t, repo, tid, acct) {
		titles[n.Title()] = true
	}
	require.True(t, titles["Invoice INV/9 is due today"])
	require.True(t, titles["Invoice INV/9 is due in 3 days"])
}

func TestReceivableAlerts_ABouncedChequeGoesToTheOwnerOnly(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct, owner := memberid.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct}, owner: owner, hasOwner: true})
	require.NoError(t, sub.HandleChequeBounced(delivery(t, uuid.NewString()), &ordersevents.ChequeBouncedV1{
		ChequeID: uuid.NewString(), TenantIDClaim: tid, CustomerLeadID: uuid.NewString(), Reason: "insufficient_funds", AmountPaise: 500000, BouncedAtUTC: alertNow,
	}))
	require.Len(t, inbox(t, repo, tid, owner), 1)
	require.Empty(t, inbox(t, repo, tid, acct), "the rep who owns the customer is told; accounts see it in the register")
}

func TestReceivableAlerts_NobodyToTellIsAcknowledged(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newReceivableSub(repo, fixedReceivableRecipients{})
	require.NoError(t, sub.HandleChequeBounced(delivery(t, uuid.NewString()), &ordersevents.ChequeBouncedV1{
		ChequeID: uuid.NewString(), TenantIDClaim: uuid.New(), CustomerLeadID: uuid.NewString(), Reason: "technical", AmountPaise: 1, BouncedAtUTC: alertNow,
	}))
}

// Preflight M4: an opening receivable's alert is the invoice alert's category, but it opens the opening
// (target opening_receivable, its id), and its title names the old bill.
func TestReceivableAlerts_AnOpeningReceivableOpensAsItself(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct}})
	opening := uuid.NewString()
	require.NoError(t, sub.HandleOverdue(t.Context(), &ordersevents.InvoiceOverdueV1{
		DocumentKind: "opening", OpeningReceivableID: opening, TenantIDClaim: tid, CustomerLeadID: uuid.NewString(),
		InvoiceNumber: "OLD-7", DueOn: alertNow, DaysPastDue: 40, OutstandingPaise: 40000, ScannedAtUTC: alertNow,
	}))
	require.NoError(t, sub.HandleDueSoon(t.Context(), &ordersevents.InvoiceDueSoonV1{
		DocumentKind: "opening", OpeningReceivableID: uuid.NewString(), TenantIDClaim: tid, CustomerLeadID: uuid.NewString(),
		DueOn: alertNow, DaysToDue: 0, OutstandingPaise: 100, ScannedAtUTC: alertNow,
	}))
	byTitle := map[string]*notification.Notification{}
	for _, n := range inbox(t, repo, tid, acct) {
		byTitle[n.Title()] = n
	}
	over := byTitle["Opening bill OLD-7 is 40 days overdue"]
	require.NotNil(t, over, "titles: %v", byTitle)
	require.Equal(t, notification.CategoryInvoiceOverdue, over.Category())
	target, ok := over.Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetOpeningReceivable, ID: opening}, target)
	require.Equal(t, "/payments/due/opening/"+opening, over.DeepLink(), "the web opens an opening receivable at /payments/due/opening/{id}, beside the Due list")
	soon := byTitle["Opening balance is due today"]
	require.NotNil(t, soon, "an opening without a number is the opening balance: %v", byTitle)
	require.Equal(t, notification.CategoryInvoiceDueSoon, soon.Category())
}

// Lane OA round 1 (concern 5): an opening bill imported without a number reads as a bill, named by its date,
// never as the opening balance (the ledger difference keeps that name).
func TestReceivableAlerts_AnOpeningBillWithoutANumberIsNamedByItsDate(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct}})
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	require.NoError(t, sub.HandleOverdue(t.Context(), &ordersevents.InvoiceOverdueV1{
		DocumentKind: "opening", OpeningReceivableID: uuid.NewString(), OpeningKind: "bill", BillDate: billDate, TenantIDClaim: tid,
		CustomerLeadID: uuid.NewString(), DueOn: alertNow, DaysPastDue: 40, OutstandingPaise: 40000, ScannedAtUTC: alertNow,
	}))
	require.NoError(t, sub.HandleDueSoon(t.Context(), &ordersevents.InvoiceDueSoonV1{
		DocumentKind: "opening", OpeningReceivableID: uuid.NewString(), OpeningKind: "bill", BillDate: billDate, TenantIDClaim: tid,
		CustomerLeadID: uuid.NewString(), DueOn: alertNow, DaysToDue: 3, OutstandingPaise: 100, ScannedAtUTC: alertNow,
	}))
	require.NoError(t, sub.HandleDueSoon(t.Context(), &ordersevents.InvoiceDueSoonV1{
		DocumentKind: "opening", OpeningReceivableID: uuid.NewString(), OpeningKind: "difference", TenantIDClaim: tid,
		CustomerLeadID: uuid.NewString(), DueOn: alertNow, DaysToDue: 0, OutstandingPaise: 100, ScannedAtUTC: alertNow,
	}))
	titles := map[string]bool{}
	for _, n := range inbox(t, repo, tid, acct) {
		titles[n.Title()] = true
	}
	require.Equal(t, map[string]bool{
		"Opening bill of 10 Apr 2026 (no number) is 40 days overdue": true,
		"Opening bill of 10 Apr 2026 (no number) is due in 3 days":   true,
		"Opening balance is due today":                               true,
	}, titles)
}

func TestReceivableAlerts_APaymentReceivedReachesAccountsAndTheOwnerButNotTheRecorder(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct, owner, recorder := memberid.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct, recorder}, owner: owner, hasOwner: true})
	receipt := uuid.NewString()

	require.NoError(t, sub.HandleReceiptRecorded(t.Context(), &ordersevents.ReceiptRecordedV2{
		TenantIDClaim: tid, ReceiptID: receipt, Number: "RCT/2026-27/00003", CustomerLeadID: uuid.NewString(),
		AmountPaise: 250000, RecordedByMembershipID: recorder.String(), OccurredAtUTC: alertNow,
	}))
	for _, m := range []memberid.ID{acct, owner} {
		items := inbox(t, repo, tid, m)
		require.Len(t, items, 1)
		require.Equal(t, notification.CategoryPaymentReceived, items[0].Category())
		require.Contains(t, items[0].Title(), "Rs 2500.00")
		target, ok := items[0].Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetReceipt, ID: receipt}, target)
	}
	require.Empty(t, inbox(t, repo, tid, recorder))
}

// Money moved over from a cancelled order was already received once.
func TestReceivableAlerts_ATransferredReceiptIsNotAPayment(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := memberid.ID(ids.NewV7().String())
	sub := newReceivableSub(repo, fixedReceivableRecipients{accounts: []memberid.ID{acct}})

	require.NoError(t, sub.HandleReceiptRecorded(t.Context(), &ordersevents.ReceiptRecordedV2{
		TenantIDClaim: tid, ReceiptID: uuid.NewString(), Number: "RCT/1", CustomerLeadID: uuid.NewString(),
		AmountPaise: 100, FromOrderID: uuid.NewString(), OccurredAtUTC: alertNow,
	}))
	require.Empty(t, inbox(t, repo, tid, acct))
}
