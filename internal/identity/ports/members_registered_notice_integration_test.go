//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the polls are bounded by
// waitFor (15s).
//
// arch-test:no-synctest — the request travels command -> outbox -> forwarder -> router ->
// notifications subscriber across SQL and HTTP, which synctest cannot model.

// The manager's notice for a new report through the whole path (owner decision D4): a manual add
// with a manager tells that manager, on the event every path publishes.

package ports_test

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
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func TestHTTP_Notifications_AManualAddTellsTheManager(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "newreport")
	manager := f.CreateMember(t, owner, "boss")
	f.AssignRole(t, owner.AccessToken, manager.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	managerTok := f.LoginToken(t, manager.Email, manager.Password)

	tx := pg.NewTransactor(f.Pool)
	log := hosttest.SilentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	stack := hosttest.PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stack.RunRouter(t, notificationssubscribers.MembersRegisteredHandlers(notificationssubscribers.NewMembersRegisteredSubscriber(create)))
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

	suffix := ids.NewV7().String()[24:]
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, identityports.CreateUserRequest{
		Email: "report-" + suffix + "@http.test", Password: "Member-Pass-2026!" + suffix, FirstName: "Report", LastName: "Member", ManagerID: manager.MembershipID,
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create report: %d %s", resp.Status, resp.Body)
	}
	hosttest.WaitFor(t, "the manager is told", func() bool { return len(hosttest.NoticesOf(t, f, managerTok, "members_added")) == 1 })
	got := hosttest.NoticesOf(t, f, managerTok, "members_added")[0]
	if got.Body != "1 person was added to report to you." || got.DeepLink != "/settings/users" {
		t.Fatalf("the manager's notice %+v", got)
	}
	if n := hosttest.NoticesOf(t, f, owner.AccessToken, "members_added"); len(n) != 0 {
		t.Fatalf("someone else was told: %+v", n)
	}
}
