package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// Fix wave 2 F4: an order sent back to quotation and confirmed again emits the same order id with a new confirm time:
// the second confirm is a second notice; the same confirm delivered again is not.
func TestOrderConfirmed_AReconfirmIsASecondNoticeARedeliveryIsNot(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewOrderConfirmedSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tid := uuid.New()
	by := membership.ID(ids.NewV7().String())
	evt := ordersevents.OrderConfirmedV1{OrderID: uuid.NewString(), TenantIDClaim: tid, ConfirmedByMembershipID: by.String(), ConfirmedAtUTC: alertNow}
	count := func() int {
		page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid.String()), by, notification.ListFilter{}, pagination.Cursor{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Items)
	}
	for range 2 {
		e := evt
		if err := sub.Handle(t.Context(), &e); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 1 {
		t.Fatalf("the same confirm twice: %d notices, want 1", count())
	}
	again := evt
	again.ConfirmedAtUTC = alertNow.Add(48 * time.Hour)
	if err := sub.Handle(t.Context(), &again); err != nil || count() != 2 {
		t.Fatalf("a reconfirm: %d notices, err %v, want 2", count(), err)
	}
}
