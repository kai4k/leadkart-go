//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; every request carries t.Context(), and the polls are
// bounded by waitFor (15s).
//
// arch-test:no-synctest — HTTP round trips and Postgres; the notices travel command -> outbox ->
// forwarder -> router -> subscriber.

package ports_test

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

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// runSignedInElsewhereNotices starts the forwarder and a router hosting the sign-in-elsewhere
// notice bound as cmd/worker binds it.
func runSignedInElsewhereNotices(t *testing.T, f hosttest.HTTPFixture) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := hosttest.SilentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewSignedInElsewhereSubscriber(create, bridges.NewSignedInElsewhere(tx), log)
	stack := hosttest.PolicyStack{Pool: f.Pool, Tx: tx, Pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.Pubsub.Close() })
	stack.RunRouter(t, notificationssubscribers.SignedInElsewhereHandlers(sub))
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

// elsewhereNotice is one member_signed_in_elsewhere notice of the inbox, with its target.
type elsewhereNotice struct {
	Body   string `json:"body"`
	Target struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"target"`
}

func elsewhereNotices(t *testing.T, f hosttest.HTTPFixture, tok string) []elsewhereNotice {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/notifications?page_size=100&category=member_signed_in_elsewhere", tok, nil)
	f.WantStatus(t, "inbox", r, http.StatusOK)
	var page struct {
		Items []elsewhereNotice `json:"items"`
	}
	if err := json.Unmarshal(r.Body, &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// One device per login (ADR 0079 amendment fix round 1, I1): a person Active in A and B signs in
// to A, then to B, then to B again on another device. Only the second B sign-in ends a session (B's
// earlier one) and only B is told, its notice opening the member in Team; A's session stays. A switch
// of the new B session onto A then ends A's earlier session and tells A alone.
func TestHTTP_SignedInElsewhere_OnlyTheLoginsCompanyIsTold(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	runSignedInElsewhereNotices(t, f)
	w := f.ActiveInTwo(t) // one password proves both: the choice, then a switch
	identitytest.ClearMustChangePassword(t, f.Pool, w.Person.Email)

	inA := f.ChooseCompany(t, w, w.Person.MembershipID)
	firstB := f.ChooseCompany(t, w, w.MembershipB)
	secondB := f.ChooseCompany(t, w, w.MembershipB)
	hosttest.WaitFor(t, "B is told", func() bool { return len(elsewhereNotices(t, f, w.B.AccessToken)) == 1 })
	got := elsewhereNotices(t, f, w.B.AccessToken)[0]
	if !strings.HasSuffix(got.Body, " signed in on another device, and the earlier session ended.") ||
		strings.Contains(got.Body, "zeta") || got.Target.Kind != notification.TargetTeamMember || got.Target.ID != w.MembershipB {
		t.Fatalf("B's notice %+v, want the member %s in Team and no company named", got, w.MembershipB)
	}
	if s := f.RefreshStatus(t, firstB.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("B's earlier session refreshes %d, want 401 (replaced)", s)
	}
	if s := f.RefreshStatus(t, inA.RefreshToken); s != http.StatusOK {
		t.Fatalf("A's session after two B sign-ins refreshes %d, want 200 (untouched)", s)
	}

	f.WantStatus(t, "switch to A", f.SwitchCompany(t, secondB.AccessToken, w.Person.MembershipID), http.StatusOK)
	hosttest.WaitFor(t, "A is told", func() bool { return len(elsewhereNotices(t, f, w.A.AccessToken)) == 1 })
	if n := elsewhereNotices(t, f, w.A.AccessToken)[0]; n.Target.ID != w.Person.MembershipID {
		t.Fatalf("A's notice opens %+v, want A's member %s", n.Target, w.Person.MembershipID)
	}
	if n := elsewhereNotices(t, f, w.B.AccessToken); len(n) != 1 {
		t.Fatalf("B has %d notices after the switch away, want still 1", len(n))
	}
}
