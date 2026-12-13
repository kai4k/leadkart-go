package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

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

func TestTargetSetTitle_NamesTheMonthAndTheAmountInRupees(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Your December 2026 target: ₹6,50,000.00", subscribers.TargetSetTitle("2026-12", 65_000_000))
	require.Equal(t, "Your December 2026 target: ₹950.00", subscribers.TargetSetTitle("2026-12", 95_000))
	require.Equal(t, "Your January 2027 target: ₹1,20,00,000.00", subscribers.TargetSetTitle("2027-01", 1_200_000_000))
}

// Review TGR-M4: only a new money target for a member still with the company is told; a clearing,
// a change of the product lines alone and a leaver's corrected month say nothing.
func TestTargetSet_TellsOnlyANewAmountToAnActiveMember(t *testing.T) {
	t.Parallel()
	v := func(n int64) *int64 { return &n }
	tests := []struct {
		name string
		evt  ordersevents.TargetPlanSetV1
		told bool
	}{
		{"a first target", ordersevents.TargetPlanSetV1{ValuePaise: v(65_000_000), MemberActive: true}, true},
		{"a new amount", ordersevents.TargetPlanSetV1{ValuePaise: v(70_000_000), PreviousValuePaise: v(65_000_000), MemberActive: true}, true},
		{"the product lines alone", ordersevents.TargetPlanSetV1{ValuePaise: v(65_000_000), PreviousValuePaise: v(65_000_000), MemberActive: true}, false},
		{"a clearing", ordersevents.TargetPlanSetV1{PreviousValuePaise: v(65_000_000), MemberActive: true}, false},
		{"a leaver", ordersevents.TargetPlanSetV1{ValuePaise: v(65_000_000)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := notificationtest.NewFakeRepository()
			create := command.NewCreateNotificationHandler(repo, time.Now, func() notification.ID { return notification.ID(ids.NewV7().String()) })
			sub := subscribers.NewTargetSetSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
			tid, member := uuid.NewString(), membership.ID(ids.NewV7().String())
			evt := tc.evt
			evt.TenantIDClaim, evt.MembershipID, evt.PlanID, evt.Period, evt.Version = uuid.MustParse(tid), member.String(), uuid.NewString(), "2026-12", 1
			require.NoError(t, sub.Handle(t.Context(), &evt))
			page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid), member, notification.ListFilter{}, pagination.Cursor{}, 10)
			require.NoError(t, err)
			require.Equal(t, tc.told, len(page.Items) == 1, "%d notifications", len(page.Items))
		})
	}
}
