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
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

type fixedPurchaseRecipients struct{ people []membership.ID }

func (f fixedPurchaseRecipients) OrderAlertRecipients(context.Context, tenant.ID) ([]membership.ID, error) {
	return f.people, nil
}

func (f fixedPurchaseRecipients) PaymentAlertRecipients(context.Context, tenant.ID) ([]membership.ID, error) {
	return f.people, nil
}

func (f fixedPurchaseRecipients) JobWorkAlertRecipients(context.Context, tenant.ID) ([]membership.ID, error) {
	return f.people, nil
}

// A bill coming due opens the bill; an opening payable from the old books (preflight M4) opens
// its own page, /purchase/payables/opening/{id}; its alert, in the same category, names the old bill.
func TestPurchaseAlerts_ABillOpensItselfAndAnOpeningPayableItself(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := membership.ID(ids.NewV7().String())
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewPurchaseAlertSubscriber(create, fixedPurchaseRecipients{people: []membership.ID{acct}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	bill := uuid.New()
	opening := uuid.New()
	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableBill, BillID: bill, TenantIDClaim: tid,
		SupplierName: "Carton Co", Number: "PB-0003", InvoiceNo: "CC-11", DueOn: alertNow, DaysPastDue: 2, OutstandingPaise: 5000, OccurredAtUTC: alertNow}))
	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableOpeningBill, OpeningPayableID: opening, TenantIDClaim: tid,
		SupplierName: "Carton Co", InvoiceNo: "OLD-7", DueOn: alertNow, DaysPastDue: 40, OutstandingPaise: 8000, OccurredAtUTC: alertNow}))

	byTitle := map[string]*notification.Notification{}
	for _, n := range inbox(t, repo, tid, acct) {
		byTitle[n.Title()] = n
	}
	b := byTitle["PB-0003 (Carton Co, CC-11) is 2 days overdue"]
	require.NotNil(t, b, "titles: %v", byTitle)
	target, ok := b.Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetPurchaseBill, ID: bill.String()}, target)

	o := byTitle["Opening bill OLD-7 (Carton Co) is 40 days overdue"]
	require.NotNil(t, o, "titles: %v", byTitle)
	require.Equal(t, notification.CategoryPurchaseBillDue, o.Category())
	target, ok = o.Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetOpeningPayable, ID: opening.String()}, target)
	require.Equal(t, "/purchase/payables/opening/"+opening.String(), o.DeepLink(), "the web opens an opening payable at /purchase/payables/opening/{id}")
}

// Lane OA round 1: an opening bill owed to a supplier, imported without a number, reads as a bill named by
// its date (concern 5); and the due alert of a supplier who holds an on-account payment from the company
// says so, the alert still raised (applying it to the bill is a later feature).
func TestPurchaseAlerts_AnOpeningBillWithoutANumberAndMoneyPaidOnAccount(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := membership.ID(ids.NewV7().String())
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewPurchaseAlertSubscriber(create, fixedPurchaseRecipients{people: []membership.ID{acct}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableOpeningBill, OpeningPayableID: uuid.New(),
		OpeningKind: "bill", BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TenantIDClaim: tid, SupplierName: "Carton Co",
		DueOn: alertNow, DaysPastDue: 40, OutstandingPaise: 8000, SupplierOnAccountPaise: 2500, OccurredAtUTC: alertNow}))
	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableBill, BillID: uuid.New(), TenantIDClaim: tid,
		SupplierName: "Box Co", Number: "PB-0004", InvoiceNo: "BC-1", DueOn: alertNow, DaysPastDue: 2, OutstandingPaise: 5000, OccurredAtUTC: alertNow}))

	bodies := map[string]string{}
	for _, n := range inbox(t, repo, tid, acct) {
		bodies[n.Title()] = n.Body()
	}
	require.Equal(t, map[string]string{
		"Opening bill of 10 Apr 2026 (no number, Carton Co) is 40 days overdue": "Rs 80.00 is still owed. Rs 25.00 credit with this supplier (advances, on-account payments, debit notes) is not yet applied.",
		"PB-0004 (Box Co, BC-1) is 2 days overdue":                              "Rs 50.00 is still owed.",
	}, bodies)
}

// Job-work inputs due back: the alert opens the challan and says whether the date is coming or has come.
func TestPurchaseAlerts_JobWorkReachesJobWorkReaders(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := membership.ID(ids.NewV7().String())
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewPurchaseAlertSubscriber(create, fixedPurchaseRecipients{people: []membership.ID{acct}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	soon, late := uuid.New(), uuid.New()
	due := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	require.NoError(t, sub.HandleJobWorkReturnDue(t.Context(), &purchaseevents.JobWorkReturnDueV1{ChallanID: soon, TenantIDClaim: tid,
		Number: "JW-0004", JobWorkerName: "Sai Labs", ReturnDueOn: due, OccurredAtUTC: alertNow}))
	require.NoError(t, sub.HandleJobWorkReturnDue(t.Context(), &purchaseevents.JobWorkReturnDueV1{ChallanID: late, TenantIDClaim: tid,
		Number: "JW-0005", JobWorkerName: "Sai Labs", ReturnDueOn: due, Overdue: true, OccurredAtUTC: alertNow}))

	byTitle := map[string]*notification.Notification{}
	for _, n := range inbox(t, repo, tid, acct) {
		byTitle[n.Title()] = n
	}
	for title, id := range map[string]uuid.UUID{"Job work due back: JW-0004": soon, "Job work overdue: JW-0005": late} {
		n := byTitle[title]
		require.NotNil(t, n, "titles: %v", byTitle)
		require.Equal(t, notification.CategoryPurchaseJobWorkReturnDue, n.Category())
		target, ok := n.Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetJobWorkChallan, ID: id.String()}, target)
		require.Equal(t, "/purchase/job-work/"+id.String(), n.DeepLink())
		require.Contains(t, n.Body(), "Sai Labs")
	}
}
