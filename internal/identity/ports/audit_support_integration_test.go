//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the poll
// is bounded by its own deadline.
//
// arch-test:no-synctest — the audit row is written by the router after the forwarder
// publishes; synctest cannot model that path.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Review B5: an operator acts for a company under an impersonation session; the
// company owner reads the tenant audit feed and sees THAT support acted, never the
// operator person id.
func TestHTTP_Audit_TheTenantFeedNeverShowsAnOperatorPersonId(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureWithCascade(t, time.Now)
	owner := f.RegisterAndLogin(t, "auditsupport")
	member := f.CreateMember(t, owner, "auditsupport-m")
	operatorTok, sess := f.OpenImpersonation(t, owner.TenantID)
	claims, err := f.Issuer.Verify(operatorTok)
	if err != nil {
		t.Fatalf("verify the operator token: %v", err)
	}
	op := claims.Subject

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/departures", sess.AccessToken,
		ports.MarkUserLeftRequest{Reason: "support ticket 4711 deactivation"})
	if r.Status != http.StatusNoContent && r.Status != http.StatusOK {
		t.Fatalf("deactivate under the session: %d %s", r.Status, r.Body)
	}

	deadline := time.Now().Add(60 * time.Second) // as hosttest.WaitFor: seeding leaves a long outbox backlog
	var last []byte
	// arch-test:wait-justified — bounded poll for the async forwarder -> router -> audit write
	for time.Now().Before(deadline) {
		got := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID+"/audit/events?page_size=200", owner.AccessToken, nil)
		last = got.Body
		if got.Status != http.StatusOK {
			t.Fatalf("tenant feed: %d %s", got.Status, got.Body)
		}
		if strings.Contains(string(got.Body), op) {
			t.Fatalf("the operator person id %s is visible to the tenant: %s", op, got.Body)
		}
		var page ports.ListAuditEventsResponse
		if err := json.Unmarshal(got.Body, &page); err != nil {
			t.Fatal(err)
		}
		for _, ev := range page.Events {
			if strings.Contains(ev.Action, "membership_left") && ev.ChangedBySupport {
				if ev.ActorID != "" {
					t.Fatalf("an impersonated row carries an actor: %+v", ev)
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond) // arch-test:wait-justified — poll interval inside a deadline-bounded loop
	}
	t.Fatalf("no support-attributed deactivation row on the tenant feed: %s", last)
}
