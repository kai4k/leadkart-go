//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the polls are bounded by
// waitFor (15s).
//
// arch-test:no-synctest — the request travels command -> outbox -> forwarder -> router ->
// notifications subscriber across SQL and HTTP, which synctest cannot model.

// The approvals notices through the whole path (design 2026-11-29 §4 "Events and audit"): a rep's
// discount request reaches the NEAREST member above them who may decide it, and only them; a
// request above that member's limit passes them by; the decision reaches the requester.

package main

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

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy/hierarchypg"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// runApprovalNotices starts the forwarder and a router hosting the approvals notices, bound as
// cmd/worker binds them.
func runApprovalNotices(t *testing.T, f e2eFixture) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := silentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewApprovalSubscriber(create, bridges.Approvers{
		Tree:    hierarchypg.New(tx, log, otel.Meter(hierarchypg.MeterName)),
		Holders: identityadapters.NewPermissionHolderReader(f.Pool, tx),
		Policy:  ordersadapters.NewPolicyReplicaRepository(f.Pool, tx),
	}, log)
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stack.runRouter(t, notificationssubscribers.ApprovalHandlers(sub))
	forwarder, err := messaging.NewOutboxForwarder(f.Pool, stack.pubsub, watermill.NewSlogLogger(log))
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

func noticesOf(t *testing.T, f e2eFixture, tok, category string) []struct{ Category, Title, Body, DeepLink string } {
	t.Helper()
	var out []struct{ Category, Title, Body, DeepLink string }
	for _, it := range inbox(t, f, tok) {
		if it.Category == category {
			out = append(out, it)
		}
	}
	return out
}

func TestE2E_Approvals_TheNearestApproverAndThenTheRequesterAreTold(t *testing.T) {
	w := newApprovalsWorld(t)
	runApprovalNotices(t, w.f)

	// 8% is within the rep's lead's 8%: the lead is told, and nobody else.
	q := w.quote(t, 800)
	r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "matching the distributor's rate"})
	var created ordersports.CreatedIDResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("ask: %d %s", r.status, r.body)
	}
	waitFor(t, "the lead is asked", func() bool { return len(noticesOf(t, w.f, w.leadTok, "approval_requested")) == 1 })
	got := noticesOf(t, w.f, w.leadTok, "approval_requested")[0]
	if !strings.HasPrefix(got.Title, "Approval needed: 8% discount on QT-") || got.DeepLink != "/approvals/queue/discounts/"+created.ID {
		t.Fatalf("the lead's notice %+v", got)
	}
	if n := noticesOf(t, w.f, w.otherTok, "approval_requested"); len(n) != 0 {
		t.Fatalf("a lead of another team was told: %+v", n)
	}
	if n := noticesOf(t, w.f, w.owner.AccessToken, "approval_requested"); len(n) != 0 {
		t.Fatalf("the owner was told of a request their lead may decide: %+v", n)
	}

	// The lead approves: the rep hears it.
	if ap := w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+created.ID+"/approve", w.leadTok, nil); ap.status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.status, ap.body)
	}
	waitFor(t, "the rep hears the approval", func() bool { return len(noticesOf(t, w.f, w.repTok, "approval_decided")) == 1 })
	if d := noticesOf(t, w.f, w.repTok, "approval_decided")[0]; !strings.HasPrefix(d.Title, "Approved: 8% discount on QT-") || d.DeepLink != "/approvals/mine/discounts/"+created.ID {
		t.Fatalf("the rep's notice %+v", d)
	}

	// 10% is above the lead's 8%: the chain has nobody else, so the administrator tier (the owner).
	q2 := w.quote(t, 1000)
	r = w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q2+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: "a large chain wants 10% off"})
	if r.status != http.StatusCreated {
		t.Fatalf("ask 10%%: %d %s", r.status, r.body)
	}
	waitFor(t, "the owner is asked", func() bool { return len(noticesOf(t, w.f, w.owner.AccessToken, "approval_requested")) == 1 })
	if n := noticesOf(t, w.f, w.leadTok, "approval_requested"); len(n) != 1 {
		t.Fatalf("the lead was told of a request above their limit: %+v", n)
	}
}

// TestE2E_Approvals_TheNoticeFollowsEffectivePermissions (APR-I2): the approver is picked by the
// rule the decide route reads from the token, so the member told can always decide. A team lead
// whose orders.discounts.approve is revoked is passed by (the request goes on to the owner); an
// accounts manager who may decide discounts only through a per-member grant is told, and decides.
func TestE2E_Approvals_TheNoticeFollowsEffectivePermissions(t *testing.T) {
	w := newApprovalsWorld(t)
	runApprovalNotices(t, w.f)
	approve := permission.IdentityPermissions.Orders.Discounts.Approve
	ask := func(q, reason string) string {
		t.Helper()
		r := w.f.authedJSON(t, http.MethodPost, w.quotes+"/"+q+"/discount-approvals", w.repTok, ordersports.RequestDiscountApprovalRequest{Reason: reason})
		var created ordersports.CreatedIDResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
			t.Fatalf("ask: %d %s", r.status, r.body)
		}
		return created.ID
	}

	// The lead's role grants the permission, but a revoke removes it: they cannot decide, so they
	// are not told; the owner is.
	w.f.grantOverrides(t, w.owner.AccessToken, w.lead.membershipID, []string{}, []string{approve})
	ask(w.quote(t, 800), "matching the distributor's rate")
	waitFor(t, "the owner is asked", func() bool { return len(noticesOf(t, w.f, w.owner.AccessToken, "approval_requested")) == 1 })
	leadTok := w.f.loginToken(t, w.lead.email, w.lead.password)
	if n := noticesOf(t, w.f, leadTok, "approval_requested"); len(n) != 0 {
		t.Fatalf("a lead whose approving permission is revoked was told: %+v", n)
	}

	// An accounts manager (whose role does not approve discounts) granted the permission alone, now
	// the rep's manager: they are the nearest who may decide, so they are told, and they decide.
	acct := w.f.createMember(t, w.owner, "acct")
	w.f.assignRole(t, w.owner.AccessToken, acct.membershipID, w.f.roleIDByName(t, w.owner.AccessToken, role.SystemRoles.Tenant.AccountsManager))
	w.f.grantOverrides(t, w.owner.AccessToken, acct.membershipID, []string{approve}, nil)
	w.f.setManager(t, w.owner.AccessToken, w.rep.membershipID, acct.membershipID)
	acctTok := w.f.loginToken(t, acct.email, acct.password)
	id := ask(w.quote(t, 800), "a second store of the same chain")
	waitFor(t, "the grant-only approver is asked", func() bool { return len(noticesOf(t, w.f, acctTok, "approval_requested")) == 1 })
	if n := noticesOf(t, w.f, w.owner.AccessToken, "approval_requested"); len(n) != 1 {
		t.Fatalf("the owner was told of a request the grant-only approver may decide: %+v", n)
	}
	if ap := w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/approvals/"+id+"/approve", acctTok, nil); ap.status != http.StatusOK {
		t.Fatalf("the approver told decides: %d %s", ap.status, ap.body)
	}
}
