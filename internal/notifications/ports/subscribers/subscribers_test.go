package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func newLeadSub(repo *notificationtest.FakeRepository) *subscribers.LeadAssignedSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewLeadAssignedSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func countFor(t *testing.T, repo *notificationtest.FakeRepository, tid uuid.UUID, who uuid.UUID) int {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenancy.ID(tid.String()), memberid.ID(who.String()), notification.ListFilter{}, pagination.Cursor{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return len(page.Items)
}

// ADR 0077: a bulk move (a leaver's handover) is one notice per batch and recipient, never one per lead.
func TestLeadAssigned_ABatchIsOneNoticePerRecipient(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newLeadSub(repo)
	tid, to, by, batch := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for range 3 {
		evt := &crmevents.CrmLeadAssignedV1{LeadID: uuid.New(), TenantIDClaim: tid, AssigneeMembershipID: to, AssignedByMembershipID: by, BatchID: batch, OccurredAtUTC: alertNow}
		if err := sub.Handle(t.Context(), evt); err != nil {
			t.Fatal(err)
		}
	}
	if n := countFor(t, repo, tid, to); n != 1 {
		t.Fatalf("a batch of three leads sent %d notices, want 1", n)
	}
}

// hasNotice reports whether who got a notice whose title or body is text.
func hasNotice(repo *notificationtest.FakeRepository, who uuid.UUID, text string) bool {
	for _, n := range repo.Store {
		if n.RecipientMembershipID().String() == who.String() && (n.Title() == text || n.Body() == text) {
			return true
		}
	}
	return false
}

// LVR-M9: an ordinary bulk call is the plain batch notice; a leaver's hand-over is none (its receiver
// is told once, with the count, by the hand-over's own digest).
func TestLeadAssigned_AHandoverBatchIsToldByTheHandoverDigestNotHere(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newLeadSub(repo)
	tid, to, by := uuid.New(), uuid.New(), uuid.New()
	for _, handover := range []bool{false, true} {
		evt := &crmevents.CrmLeadAssignedV1{LeadID: uuid.New(), TenantIDClaim: tid, AssigneeMembershipID: to, AssignedByMembershipID: by, BatchID: uuid.New(), Handover: handover, OccurredAtUTC: alertNow}
		if err := sub.Handle(t.Context(), evt); err != nil {
			t.Fatal(err)
		}
	}
	if n := countFor(t, repo, tid, to); n != 1 || !hasNotice(repo, to, "Leads were assigned to you") {
		t.Fatalf("got %d notices, want only the ordinary batch's plain notice", n)
	}
}

// A single assignment still notifies per lead.
func TestLeadAssigned_ASingleAssignmentStillNotifiesPerLead(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newLeadSub(repo)
	tid, to, by := uuid.New(), uuid.New(), uuid.New()
	for range 2 {
		evt := &crmevents.CrmLeadAssignedV1{LeadID: uuid.New(), TenantIDClaim: tid, AssigneeMembershipID: to, AssignedByMembershipID: by, OccurredAtUTC: alertNow}
		if err := sub.Handle(delivery(t, uuid.NewString()), evt); err != nil {
			t.Fatal(err)
		}
	}
	if n := countFor(t, repo, tid, to); n != 2 {
		t.Fatalf("two single assignments sent %d notices, want 2", n)
	}
}

// A move platform staff made carries no AssignedBy: the assignee is still told, and the notice names
// no acting member (the zero id reads as staff, never as a member).
func TestLeadAssigned_StaffMoveHasNoActor(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newLeadSub(repo)
	tid, to := uuid.New(), uuid.New()
	evt := &crmevents.CrmLeadAssignedV1{LeadID: uuid.New(), TenantIDClaim: tid, AssigneeMembershipID: to, OccurredAtUTC: alertNow}
	if err := sub.Handle(delivery(t, uuid.NewString()), evt); err != nil {
		t.Fatal(err)
	}
	if n := countFor(t, repo, tid, to); n != 1 {
		t.Fatalf("the assignee got %d notices, want 1", n)
	}
	for _, n := range repo.Store {
		if !n.CreatedByMembershipID().IsZero() {
			t.Fatalf("notice names actor %q, want none", n.CreatedByMembershipID())
		}
	}
}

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
			tid, member := uuid.NewString(), memberid.ID(ids.NewV7().String())
			evt := tc.evt
			evt.TenantIDClaim, evt.MembershipID, evt.PlanID, evt.Period, evt.Version = uuid.MustParse(tid), member.String(), uuid.NewString(), "2026-12", 1
			require.NoError(t, sub.Handle(t.Context(), &evt))
			page, err := repo.ListPageForRecipient(t.Context(), tenancy.ID(tid), member, notification.ListFilter{}, pagination.Cursor{}, 10)
			require.NoError(t, err)
			require.Equal(t, tc.told, len(page.Items) == 1, "%d notifications", len(page.Items))
		})
	}
}

// delivery is the context the router hands a handler: eventID is the message's id, the same on every redelivery.
func delivery(t *testing.T, eventID string) context.Context {
	t.Helper()
	return cqrs.CtxWithOriginalMessage(t.Context(), message.NewMessage(eventID, nil))
}

// A notice that may repeat is one per event: a redelivery a day later writes nothing, and the same lead
// assigned to the same member again a second later is a new notice.
func TestLeadAssigned_OneNoticePerEventNotPerTimeWindow(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	now := alertNow
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return now }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewLeadAssignedSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
	evt := &crmevents.CrmLeadAssignedV1{LeadID: uuid.New(), TenantIDClaim: uuid.New(), AssigneeMembershipID: uuid.New(), OccurredAtUTC: alertNow}

	require.NoError(t, sub.Handle(delivery(t, "event-1"), evt))
	now = now.Add(24 * time.Hour)
	require.NoError(t, sub.Handle(delivery(t, "event-1"), evt))
	require.Equal(t, 1, countFor(t, repo, evt.TenantIDClaim, evt.AssigneeMembershipID), "a late redelivery is the same notice")

	require.NoError(t, sub.Handle(delivery(t, "event-2"), evt))
	require.NoError(t, sub.Handle(delivery(t, "event-3"), evt))
	require.Equal(t, 3, countFor(t, repo, evt.TenantIDClaim, evt.AssigneeMembershipID), "each new assignment is told, however soon")
}
