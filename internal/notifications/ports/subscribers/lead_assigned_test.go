package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func newLeadSub(repo *notificationtest.FakeRepository) *subscribers.LeadAssignedSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewLeadAssignedSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func countFor(t *testing.T, repo *notificationtest.FakeRepository, tid uuid.UUID, who uuid.UUID) int {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid.String()), membership.ID(who.String()), notification.ListFilter{}, pagination.Cursor{}, 50)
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
		if err := sub.Handle(t.Context(), evt); err != nil {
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
	if err := sub.Handle(t.Context(), evt); err != nil {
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
