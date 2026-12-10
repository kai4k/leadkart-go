//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; every request carries t.Context(), and the polls are
// bounded by waitFor (15s).
//
// arch-test:no-synctest — HTTP round trips and Postgres; the notices travel command -> outbox ->
// forwarder -> router -> subscriber.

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

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// runSignedInElsewhereNotices starts the forwarder and a router hosting the sign-in-elsewhere
// notice bound as cmd/worker binds it.
func runSignedInElsewhereNotices(t *testing.T, f e2eFixture) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	log := silentLogger()
	create := notificationscommand.NewCreateNotificationHandler(notificationsadapters.NewNotificationRepository(f.Pool, tx), time.Now,
		func() notification.ID { return notification.ID(uuid.NewString()) })
	sub := notificationssubscribers.NewSignedInElsewhereSubscriber(create, bridges.SignedInElsewhere{
		Memberships: identityadapters.NewMembershipRepository(f.Pool, tx),
		Persons:     identityadapters.NewPersonRepository(f.Pool, tx),
		Holders:     identityadapters.NewPermissionHolderReader(f.Pool, tx),
	}, log)
	stack := policyStack{pool: f.Pool, tx: tx, pubsub: messaging.NewPubSub(watermill.NewSlogLogger(log))}
	t.Cleanup(func() { _ = stack.pubsub.Close() })
	stack.runRouter(t, notificationssubscribers.SignedInElsewhereHandlers(sub))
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

// elsewhereNotice is one member_signed_in_elsewhere notice of the inbox, with its target.
type elsewhereNotice struct {
	Body   string `json:"body"`
	Target struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"target"`
}

func elsewhereNotices(t *testing.T, f e2eFixture, tok string) []elsewhereNotice {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/notifications?page_size=100&category=member_signed_in_elsewhere", tok, nil)
	f.wantStatus(t, "inbox", r, http.StatusOK)
	var page struct {
		Items []elsewhereNotice `json:"items"`
	}
	if err := json.Unmarshal(r.body, &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// One device per login (ADR 0079 amendment fix round 1, I1): a person Active in A and B signs in
// to A, then to B, then to B again on another device. Only the second B sign-in ends a session (B's
// earlier one) and only B is told, its notice opening the member in Team; A's session stays. A switch
// of the new B session onto A then ends A's earlier session and tells A alone.
func TestE2E_SignedInElsewhere_OnlyTheLoginsCompanyIsTold(t *testing.T) {
	f := newE2EFixture(t)
	runSignedInElsewhereNotices(t, f)
	w := f.activeInTwo(t) // one password proves both: the choice, then a switch
	identitytest.ClearMustChangePassword(t, f.Pool, w.person.email)

	inA := f.chooseCompany(t, w, w.person.membershipID)
	firstB := f.chooseCompany(t, w, w.membershipB)
	secondB := f.chooseCompany(t, w, w.membershipB)
	waitFor(t, "B is told", func() bool { return len(elsewhereNotices(t, f, w.b.AccessToken)) == 1 })
	got := elsewhereNotices(t, f, w.b.AccessToken)[0]
	if !strings.HasSuffix(got.Body, " signed in on another device, and the earlier session ended.") ||
		strings.Contains(got.Body, "zeta") || got.Target.Kind != notification.TargetTeamMember || got.Target.ID != w.membershipB {
		t.Fatalf("B's notice %+v, want the member %s in Team and no company named", got, w.membershipB)
	}
	if s := f.refreshStatus(t, firstB.RefreshToken); s != http.StatusUnauthorized {
		t.Fatalf("B's earlier session refreshes %d, want 401 (replaced)", s)
	}
	if s := f.refreshStatus(t, inA.RefreshToken); s != http.StatusOK {
		t.Fatalf("A's session after two B sign-ins refreshes %d, want 200 (untouched)", s)
	}

	f.wantStatus(t, "switch to A", f.switchCompany(t, secondB.AccessToken, w.person.membershipID), http.StatusOK)
	waitFor(t, "A is told", func() bool { return len(elsewhereNotices(t, f, w.a.AccessToken)) == 1 })
	if n := elsewhereNotices(t, f, w.a.AccessToken)[0]; n.Target.ID != w.person.membershipID {
		t.Fatalf("A's notice opens %+v, want A's member %s", n.Target, w.person.membershipID)
	}
	if n := elsewhereNotices(t, f, w.b.AccessToken); len(n) != 1 {
		t.Fatalf("B has %d notices after the switch away, want still 1", len(n))
	}
}
