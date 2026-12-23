//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// The follow-ups worklist on the wired stack: overdue, today and upcoming on the company's day, each row naming
// its lead, found by the lead's phone, and the retired `assignee` filter refused.
func TestHTTP_FollowUps_TodayOverdueUpcoming(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	f := hosttest.NewHTTPFixtureAt(t, func() time.Time { return now })
	owner := f.RegisterAndLogin(t, "followups")
	tok := owner.AccessToken
	creator := f.CreateMember(t, owner, "creator")
	seed := func(due time.Time) string {
		lead := f.SeedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
		id := uuid.NewString()
		crmtest.SeedPendingReminderBy(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), id, lead, owner.MembershipID, creator.MembershipID, due, "", nil, now)
		return id
	}
	late, soon, next := seed(now.Add(-2*time.Hour)), seed(now.Add(3*time.Hour)), seed(now.Add(30*time.Hour))

	list := func(query string) (int, []string, []map[string]any) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/reminders"+query, tok, nil)
		var page struct {
			Items []map[string]any `json:"items"`
			Sort  string           `json:"sort"`
		}
		if r.Status == http.StatusOK {
			if err := json.Unmarshal(r.Body, &page); err != nil || page.Sort == "" {
				t.Fatalf("list%s: %v %s", query, err, r.Body)
			}
		}
		ids := []string{}
		for _, it := range page.Items {
			ids = append(ids, it["id"].(string))
		}
		return r.Status, ids, page.Items
	}
	for query, want := range map[string][]string{
		"":                             {late, soon, next},
		"?sort=due:desc":               {next, soon, late},
		"?due=overdue":                 {late},
		"?due=today":                   {soon},
		"?due=upcoming":                {next},
		"?due_from=2026-12-19":         {next},
		"?owner=" + owner.MembershipID: {late, soon, next},
		"?owner=" + uuid.NewString():   {},
	} {
		if st, got, _ := list(query); st != http.StatusOK || !slices.Equal(got, want) {
			t.Errorf("reminders%s = %d %v, want %v", query, st, got, want)
		}
	}
	if _, _, items := list("?due=today"); len(items) != 1 || items[0]["lead_name"] != "Handover Lead" || items[0]["lead_phone_e164"] == nil {
		t.Errorf("a row does not name its lead: %v", items)
	}
	if _, _, items := list("?due=today"); len(items) != 1 || items[0]["created_by_membership_id"] != creator.MembershipID {
		t.Errorf("a row does not carry its creator %s: %v", creator.MembershipID, items)
	}
	for query, want := range map[string]int{"?assignee=" + owner.MembershipID: http.StatusBadRequest, "?owner=none": http.StatusBadRequest, "?due=tomorrow": http.StatusBadRequest, "?phone=98": http.StatusBadRequest} {
		if st, _, _ := list(query); st != want {
			t.Errorf("reminders%s: %d, want %d", query, st, want)
		}
	}
}
