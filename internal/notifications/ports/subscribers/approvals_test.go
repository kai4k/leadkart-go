package subscribers_test

import (
	"context"
	"errors"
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

// fixedApprover answers one approver and records what it was asked.
type fixedApprover struct {
	to    membership.ID
	err   error
	asked *[]command.ApprovalAsk
}

func (f fixedApprover) NearestApprover(_ context.Context, ask command.ApprovalAsk) (membership.ID, error) {
	if f.asked != nil {
		*f.asked = append(*f.asked, ask)
	}
	return f.to, f.err
}

func newApprovalSub(repo *notificationtest.FakeRepository, r command.ApproverResolver) *subscribers.ApprovalSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewApprovalSubscriber(create, r, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func inboxOf(t *testing.T, repo *notificationtest.FakeRepository, tid string, m membership.ID) []*notification.Notification {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid), m, notification.ListFilter{}, pagination.Cursor{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// A new request goes to ONE person, the approver the resolver names, asked with the requester, their
// rank and the value; one notice, even when the event is delivered twice.
func TestApprovals_ARequestReachesTheNearestApproverOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, rep, lead := uuid.NewString(), membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	var asked []command.ApprovalAsk
	sub := newApprovalSub(repo, fixedApprover{to: lead, asked: &asked})
	evt := &ordersevents.ApprovalRequestedV1{
		RequestID: uuid.NewString(), TenantIDClaim: uuid.MustParse(tid), Kind: "discount", RequestedValue: 850, LimitAtRequest: 500,
		Requester: rep.String(), RequesterRank: 50, Ref: "QT-0935", RequestedAtUTC: alertNow,
	}
	for range 2 {
		if err := sub.HandleRequested(t.Context(), evt); err != nil {
			t.Fatal(err)
		}
	}
	got := inboxOf(t, repo, tid, lead)
	if len(got) != 1 {
		t.Fatalf("the approver has %d notices, want exactly one", len(got))
	}
	n := got[0]
	if n.Category() != notification.CategoryApprovalRequested || n.Title() != "Approval needed: 8.5% discount on QT-0935" ||
		n.Body() != "Above the requester's own limit of 5%. Open it to approve or reject." ||
		n.DeepLink() != "/approvals/queue/discounts/"+evt.RequestID {
		t.Fatalf("notice %q %q %q %q", n.Category(), n.Title(), n.Body(), n.DeepLink())
	}
	if len(inboxOf(t, repo, tid, rep)) != 0 {
		t.Fatal("the requester is not told of their own request")
	}
	if a := asked[0]; a.Requester != rep || a.RequesterRank != 50 || a.Value != 850 || a.Kind != "discount" || a.TenantID != tenant.ID(tid) {
		t.Fatalf("the resolver was asked %+v", a)
	}
}

// A write-off reads in rupees and opens the Write-offs box; nobody to tell is acknowledged, a
// resolver failure is retried.
func TestApprovals_AWriteOffRequestAndTheRefusals(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, mgr := uuid.NewString(), membership.ID(ids.NewV7().String())
	evt := &ordersevents.ApprovalRequestedV1{
		RequestID: uuid.NewString(), TenantIDClaim: uuid.MustParse(tid), Kind: "write_off", RequestedValue: 4550, LimitAtRequest: 0,
		Requester: ids.NewV7().String(), RequesterRank: 50, Ref: "SO-1042", RequestedAtUTC: alertNow,
	}
	if err := newApprovalSub(repo, fixedApprover{to: mgr}).HandleRequested(t.Context(), evt); err != nil {
		t.Fatal(err)
	}
	got := inboxOf(t, repo, tid, mgr)
	if len(got) != 1 || got[0].Title() != "Approval needed: ₹45.50 write-off on SO-1042" || got[0].DeepLink() != "/approvals/queue/write-offs/"+evt.RequestID {
		t.Fatalf("write-off notice %+v", got)
	}
	// rupees in the Indian grouping, whole rupees without paise (APR-M4)
	big := *evt
	big.RequestID, big.RequestedValue, big.Ref = uuid.NewString(), 12500000, "SO-1043"
	other := membership.ID(ids.NewV7().String())
	if err := newApprovalSub(repo, fixedApprover{to: other}).HandleRequested(t.Context(), &big); err != nil {
		t.Fatal(err)
	}
	if got := inboxOf(t, repo, tid, other); len(got) != 1 || got[0].Title() != "Approval needed: ₹1,25,000 write-off on SO-1043" {
		t.Fatalf("a lakh-sized write-off notice %+v", got)
	}
	if err := newApprovalSub(repo, fixedApprover{}).HandleRequested(t.Context(), evt); err != nil {
		t.Fatalf("a request nobody may decide must not retry forever: %v", err)
	}
	if err := newApprovalSub(repo, fixedApprover{err: errors.New("identity down")}).HandleRequested(t.Context(), evt); err == nil {
		t.Fatal("a resolver failure must be retried")
	}
}

// A decision goes back to the requester: approved or rejected (with the reason), one notice each;
// withdrawn and superseded are the requester's own doing and tell nobody.
func TestApprovals_TheRequesterHearsTheDecision(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, rep, lead := uuid.NewString(), membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	sub := newApprovalSub(repo, fixedApprover{})
	decided := func(id, state, reason string) *ordersevents.ApprovalDecidedV1 {
		return &ordersevents.ApprovalDecidedV1{
			RequestID: id, TenantIDClaim: uuid.MustParse(tid), Kind: "discount", State: state, RequestedValue: 800, Ref: "QT-0935",
			Requester: rep.String(), DecidedBy: lead.String(), DecisionReason: reason, DecidedAtUTC: alertNow,
		}
	}
	approved, rejected := uuid.NewString(), uuid.NewString()
	for _, evt := range []*ordersevents.ApprovalDecidedV1{
		decided(approved, "approved", ""), decided(approved, "approved", ""),
		decided(rejected, "rejected", "margin too thin"),
		decided(uuid.NewString(), "withdrawn", ""), decided(uuid.NewString(), "superseded", ""),
	} {
		if err := sub.HandleDecided(t.Context(), evt); err != nil {
			t.Fatal(err)
		}
	}
	got := inboxOf(t, repo, tid, rep)
	if len(got) != 2 {
		t.Fatalf("the requester has %d notices, want two (approved once, rejected once)", len(got))
	}
	byTitle := map[string]*notification.Notification{}
	for _, n := range got {
		byTitle[n.Title()] = n
	}
	if n := byTitle["Approved: 8% discount on QT-0935"]; n == nil || n.Category() != notification.CategoryApprovalDecided || n.DeepLink() != "/approvals/mine/discounts/"+approved {
		t.Fatalf("approved notice %+v", byTitle)
	}
	if n := byTitle["Rejected: 8% discount on QT-0935"]; n == nil || n.Body() != "Reason: margin too thin" {
		t.Fatalf("rejected notice %+v", byTitle)
	}
	if len(inboxOf(t, repo, tid, lead)) != 0 {
		t.Fatal("the decider is not told of their own decision")
	}
}

func TestHandlers_RegistersTheApprovalHandlersUnderStableNames(t *testing.T) {
	t.Parallel()
	hs := subscribers.ApprovalHandlers(newApprovalSub(notificationtest.NewFakeRepository(), fixedApprover{}))
	got := map[string]bool{}
	for _, h := range hs {
		got[h.HandlerName()] = true
	}
	for _, want := range []string{"notifications.subscribers.ApprovalRequested", "notifications.subscribers.ApprovalDecided"} {
		if !got[want] {
			t.Fatalf("handlers %v: missing %s", got, want)
		}
	}
}
