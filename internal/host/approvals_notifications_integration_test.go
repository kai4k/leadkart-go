//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the polls are bounded by
// waitFor (15s).
//
// arch-test:no-synctest — the request travels command -> outbox -> forwarder -> router ->
// notifications subscriber across SQL and HTTP, which synctest cannot model.

// The approvals notices through the whole path (design 2026-11-29 §4 "Events and audit"): a rep's
// discount request reaches the NEAREST member above them who may decide it, and only them; a
// request above that member's limit passes them by; the decision reaches the requester.

package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// runApprovalNotices starts the forwarder and a router hosting the approvals notices, bound as
// cmd/worker binds them.
func runApprovalNotices(t *testing.T, f hosttest.HTTPFixture) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := hosttest.SilentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewApprovalSubscriber(create, bridges.NewApprovers(tx, identityadapters.NewReportingTreePG(tx, log, otel.Meter(identityadapters.ReportingTreeMeterName))), log)
	stack := hosttest.PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stack.RunRouter(t, notificationssubscribers.ApprovalHandlers(sub))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.Pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		if err := forwarder.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = forwarder.Close() })
}

func TestHTTP_Approvals_TheNearestApproverAndThenTheRequesterAreTold(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	runApprovalNotices(t, w.F)

	// 8% is within the rep's lead's 8%: the lead is told, and nobody else.
	q := w.Quote(t, 800)
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
		t.Fatalf("ask: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the lead is asked", func() bool { return len(hosttest.NoticesOf(t, w.F, w.LeadTok, "approval_requested")) == 1 })
	got := hosttest.NoticesOf(t, w.F, w.LeadTok, "approval_requested")[0]
	if !strings.HasPrefix(got.Title, "Approval needed: 8% discount on QT-") || got.DeepLink != "/approvals/queue/discounts/"+created.ID {
		t.Fatalf("the lead's notice %+v", got)
	}
	if n := hosttest.NoticesOf(t, w.F, w.OtherTok, "approval_requested"); len(n) != 0 {
		t.Fatalf("a lead of another team was told: %+v", n)
	}
	if n := hosttest.NoticesOf(t, w.F, w.Owner.AccessToken, "approval_requested"); len(n) != 0 {
		t.Fatalf("the owner was told of a request their lead may decide: %+v", n)
	}

	// The lead approves: the rep hears it.
	if ap := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.LeadTok, nil); ap.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	hosttest.WaitFor(t, "the rep hears the approval", func() bool { return len(hosttest.NoticesOf(t, w.F, w.RepTok, "approval_decided")) == 1 })
	if d := hosttest.NoticesOf(t, w.F, w.RepTok, "approval_decided")[0]; !strings.HasPrefix(d.Title, "Approved: 8% discount on QT-") || d.DeepLink != "/approvals/mine/discounts/"+created.ID {
		t.Fatalf("the rep's notice %+v", d)
	}

	// 10% is above the lead's 8%: the chain has nobody else, so the administrator tier (the owner).
	q2 := w.Quote(t, 1000)
	r = w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q2+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: "a large chain wants 10% off"})
	if r.Status != http.StatusCreated {
		t.Fatalf("ask 10%%: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the owner is asked", func() bool { return len(hosttest.NoticesOf(t, w.F, w.Owner.AccessToken, "approval_requested")) == 1 })
	if n := hosttest.NoticesOf(t, w.F, w.LeadTok, "approval_requested"); len(n) != 1 {
		t.Fatalf("the lead was told of a request above their limit: %+v", n)
	}
}

// TestHTTP_Approvals_TheNoticeFollowsEffectivePermissions (APR-I2): the approver is picked by the
// rule the decide route reads from the token, so the member told can always decide. A team lead
// whose orders.discounts.approve is revoked is passed by (the request goes on to the owner); an
// accounts manager who may decide discounts only through a per-member grant is told, and decides.
func TestHTTP_Approvals_TheNoticeFollowsEffectivePermissions(t *testing.T) {
	t.Parallel()
	w := hosttest.NewApprovalsWorld(t)
	runApprovalNotices(t, w.F)
	approve := permission.IdentityPermissions.Orders.Discounts.Approve
	ask := func(q, reason string) string {
		t.Helper()
		r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+q+"/discount-approvals", w.RepTok, ordersports.RequestDiscountApprovalRequest{Reason: reason})
		var created ordersports.CreatedIDResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &created) != nil {
			t.Fatalf("ask: %d %s", r.Status, r.Body)
		}
		return created.ID
	}

	// The lead's role grants the permission, but a revoke removes it: they cannot decide, so they
	// are not told; the owner is.
	w.F.GrantOverrides(t, w.Owner.AccessToken, w.Lead.MembershipID, []string{}, []string{approve})
	ask(w.Quote(t, 800), "matching the distributor's rate")
	hosttest.WaitFor(t, "the owner is asked", func() bool { return len(hosttest.NoticesOf(t, w.F, w.Owner.AccessToken, "approval_requested")) == 1 })
	leadTok := w.F.LoginToken(t, w.Lead.Email, w.Lead.Password)
	if n := hosttest.NoticesOf(t, w.F, leadTok, "approval_requested"); len(n) != 0 {
		t.Fatalf("a lead whose approving permission is revoked was told: %+v", n)
	}

	// An accounts manager (whose role does not approve discounts) granted the permission alone, now
	// the rep's manager: they are the nearest who may decide, so they are told, and they decide.
	acct := w.F.CreateMember(t, w.Owner, "acct")
	w.F.AssignRole(t, w.Owner.AccessToken, acct.MembershipID, w.F.RoleIDByName(t, w.Owner.AccessToken, role.SystemRoles.Tenant.AccountsManager))
	w.F.GrantOverrides(t, w.Owner.AccessToken, acct.MembershipID, []string{approve}, nil)
	w.F.SetManager(t, w.Owner.AccessToken, w.Rep.MembershipID, acct.MembershipID)
	acctTok := w.F.LoginToken(t, acct.Email, acct.Password)
	id := ask(w.Quote(t, 800), "a second store of the same chain")
	hosttest.WaitFor(t, "the grant-only approver is asked", func() bool { return len(hosttest.NoticesOf(t, w.F, acctTok, "approval_requested")) == 1 })
	if n := hosttest.NoticesOf(t, w.F, w.Owner.AccessToken, "approval_requested"); len(n) != 1 {
		t.Fatalf("the owner was told of a request the grant-only approver may decide: %+v", n)
	}
	if ap := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+id+"/approve", acctTok, nil); ap.Status != http.StatusOK {
		t.Fatalf("the approver told decides: %d %s", ap.Status, ap.Body)
	}
}
