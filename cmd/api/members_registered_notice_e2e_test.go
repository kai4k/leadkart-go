//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the polls are bounded by
// waitFor (15s).
//
// arch-test:no-synctest — the request travels command -> outbox -> forwarder -> router ->
// notifications subscriber across SQL and HTTP, which synctest cannot model.

// The manager's notice for a new report through the whole path (owner decision D4): a manual add
// with a manager tells that manager, on the event every path publishes.

package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func TestE2E_Notifications_AManualAddTellsTheManager(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "newreport")
	manager := f.createMember(t, owner, "boss")
	f.assignRole(t, owner.AccessToken, manager.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	managerTok := f.loginToken(t, manager.email, manager.password)

	tx := pg.NewTransactor(f.Pool)
	log := silentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stack.runRouter(t, notificationssubscribers.MembersRegisteredHandlers(notificationssubscribers.NewMembersRegisteredSubscriber(create)))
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

	suffix := ids.NewV7().String()[24:]
	resp := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, identityports.CreateUserRequest{
		Email: "report-" + suffix + "@e2e.test", Password: "Member-Pass-2026!" + suffix, FirstName: "Report", LastName: "Member", ManagerID: manager.membershipID,
	})
	if resp.status != http.StatusCreated {
		t.Fatalf("create report: %d %s", resp.status, resp.body)
	}
	waitFor(t, "the manager is told", func() bool { return len(noticesOf(t, f, managerTok, "members_added")) == 1 })
	got := noticesOf(t, f, managerTok, "members_added")[0]
	if got.Body != "1 person was added to report to you." || got.DeepLink != "/settings/users" {
		t.Fatalf("the manager's notice %+v", got)
	}
	if n := noticesOf(t, f, owner.AccessToken, "members_added"); len(n) != 0 {
		t.Fatalf("someone else was told: %+v", n)
	}
}
