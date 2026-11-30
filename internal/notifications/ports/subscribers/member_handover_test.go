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

// ADR 0077: a finished handover is one notice to the admin (what moved, what is left), one to each
// receiver of the work per kind with its count (LVR-M9), one to the team lead (work that went to
// someone else), one to each new approver with their own count (LVR-I8: the reports' new manager for the
// requests of the reports that moved, the team lead for the rest), and one to each moved report; each
// once even when the event is delivered twice.
func TestMemberHandover_OneNoticePerRecipientAndDigest(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newHandoverSub(repo)
	tid, admin, lead, priya, receiver, tasker, reportA, reportB := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	evt := &identityevents.MemberHandoverCompletedV1{
		HandoverID: uuid.New(), TenantIDClaim: tid, MembershipID: uuid.New(), MemberName: "Ravi Sharma",
		RequestedBy: admin, LeadMembershipID: lead, ReportsTo: priya, MovedReports: []uuid.UUID{reportA, reportB},
		RequestsWaiting: 5, RequestsToNewManager: 3,
		Work: []identityevents.MemberHandoverWork{
			{Kind: "leads", TargetMembershipID: receiver, Chosen: "auto", Assigned: 143},
			{Kind: "tasks", TargetMembershipID: tasker, Chosen: "auto", Assigned: 1, Remaining: 4},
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
	}{
		"the admin": {admin, 1}, "the leads' receiver": {receiver, 1}, "the tasks' receiver": {tasker, 1},
		"the team lead (work elsewhere, approver of the kept reports' requests)": {lead, 2},
		"the reports' new manager (approver of the moved reports' requests)":     {priya, 1},
		"a moved report": {reportA, 1}, "another moved report": {reportB, 1},
	} {
		if got := countFor(t, repo, tid, tc.who); got != tc.want {
			t.Errorf("%s got %d notices, want %d", name, got, tc.want)
		}
	}
	for who, want := range map[uuid.UUID]string{
		receiver: "You now hold 143 leads that were Ravi Sharma's",
		tasker:   "You now hold 1 task that was Ravi Sharma's",
		priya:    "3 permission requests that waited on Ravi Sharma now wait for you.",
	} {
		if !hasNotice(repo, who, want) {
			t.Errorf("%s was not told %q", who, want)
		}
	}
	if !hasNotice(repo, lead, "2 permission requests that waited on Ravi Sharma now wait for you.") {
		t.Error("the team lead was not told the kept reports' 2 requests")
	}
}

// Nothing waited on the leaver and everything went to the team lead: the team lead is told once, as the
// receiver, with the count; the admin is told what moved.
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
	if got := countFor(t, repo, tid, lead); got != 1 || !hasNotice(repo, lead, "You now hold 9 leads that were A team member's") {
		t.Errorf("the team lead who took everything got %d notices, want only the receiver's", got)
	}
	if got := countFor(t, repo, tid, admin); got != 1 {
		t.Errorf("the admin got %d notices, want 1", got)
	}
}
