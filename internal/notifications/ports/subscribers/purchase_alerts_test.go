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

// A bill coming due opens the bill; an opening payable from the old books (preflight M4) has no page of
// its own, so its alert, in the same category, opens the payables list and names the old bill.
func TestPurchaseAlerts_ABillOpensItselfAndAnOpeningPayableThePayables(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	acct := membership.ID(ids.NewV7().String())
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewPurchaseAlertSubscriber(create, fixedPurchaseRecipients{people: []membership.ID{acct}}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	bill := uuid.New()
	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableBill, BillID: bill, TenantIDClaim: tid,
		SupplierName: "Carton Co", Number: "PB-0003", InvoiceNo: "CC-11", DueOn: alertNow, DaysPastDue: 2, OutstandingPaise: 5000, OccurredAtUTC: alertNow}))
	require.NoError(t, sub.HandleBillDue(t.Context(), &purchaseevents.BillDueV1{Kind: purchaseevents.PayableOpeningBill, OpeningPayableID: uuid.New(), TenantIDClaim: tid,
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
	require.Equal(t, notification.Target{Kind: notification.TargetPurchasePayables}, target)
}
