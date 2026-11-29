package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func newHandoverSub(repo *notificationtest.FakeRepository) *subscribers.MemberHandoverSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewMemberHandoverSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// ADR 0077: a finished handover is one notice to the admin (what moved, what is left), to the team
// lead (work that went to someone else) and again as the new approver, and one to each moved report:
// four recipients, five notices, each once even when the event is delivered twice.
func TestMemberHandover_OneNoticePerRecipientAndDigest(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newHandoverSub(repo)
	tid, admin, lead, receiver, reportA, reportB := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	evt := &identityevents.MemberHandoverCompletedV1{
		HandoverID: uuid.New(), TenantIDClaim: tid, MembershipID: uuid.New(), MemberName: "Ravi Sharma",
		RequestedBy: admin, LeadMembershipID: lead, ReportsTo: lead, MovedReports: []uuid.UUID{reportA, reportB}, RequestsWaiting: 2,
		Work: []identityevents.MemberHandoverWork{
			{Kind: "leads", TargetMembershipID: receiver, Chosen: "auto", Assigned: 143},
			{Kind: "tasks", Chosen: "fallback", Remaining: 4},
		},
		OccurredAtUTC: alertNow,
	}
	for range 2 { // a redelivery changes nothing
		if err := sub.Handle(t.Context(), evt); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		who  uuid.UUID
		want int
	}{"the admin": {admin, 1}, "the team lead (work elsewhere, new approver)": {lead, 2}, "a moved report": {reportA, 1}, "another moved report": {reportB, 1}, "the receiver (told by the lead batch notice)": {receiver, 0}} {
		if got := countFor(t, repo, tid, tc.who); got != tc.want {
			t.Errorf("%s got %d notices, want %d", name, got, tc.want)
		}
	}
}

// Nothing waited on the leaver and everything went to the team lead: only the admin and the reports hear.
func TestMemberHandover_NoApproverNoticeAndNoLeadNoticeWhenThereIsNothingToTell(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newHandoverSub(repo)
	tid, admin, lead := uuid.New(), uuid.New(), uuid.New()
	evt := &identityevents.MemberHandoverCompletedV1{
		HandoverID: uuid.New(), TenantIDClaim: tid, MembershipID: uuid.New(), RequestedBy: admin, LeadMembershipID: lead,
		Work:          []identityevents.MemberHandoverWork{{Kind: "leads", TargetMembershipID: lead, Chosen: "manager", Assigned: 9}},
		OccurredAtUTC: alertNow,
	}
	if err := sub.Handle(t.Context(), evt); err != nil {
		t.Fatal(err)
	}
	if got := countFor(t, repo, tid, lead); got != 0 {
		t.Errorf("the team lead who took everything got %d notices, want 0", got)
	}
	if got := countFor(t, repo, tid, admin); got != 1 {
		t.Errorf("the admin got %d notices, want 1", got)
	}
}
