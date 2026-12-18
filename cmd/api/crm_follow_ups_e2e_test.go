//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
// arch-test:raw-sql-justified — seeds pending reminders due in the past, which the create route refuses.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// The follow-ups worklist on the wired stack: overdue, today and upcoming on the company's day, each row naming
// its lead, found by the lead's phone, and the retired `assignee` filter refused.
func TestE2E_FollowUps_TodayOverdueUpcoming(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	owner := f.registerAndLogin(t, "followups")
	tok := owner.AccessToken
	seed := func(due time.Time) string {
		lead := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
		id := uuid.NewString()
		err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, created_at)
				VALUES ($1, $2, $3, $4, $4, 'manual', 'pending', $5, $6)`, id, owner.TenantID, lead, owner.MembershipID, due, now)
			return err
		})
		if err != nil {
			t.Fatalf("seed reminder: %v", err)
		}
		return id
	}
	late, soon, next := seed(now.Add(-2*time.Hour)), seed(now.Add(3*time.Hour)), seed(now.Add(30*time.Hour))

	list := func(query string) (int, []string, []map[string]any) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/reminders"+query, tok, nil)
		var page struct {
			Items []map[string]any `json:"items"`
			Sort  string           `json:"sort"`
		}
		if r.status == http.StatusOK {
			if err := json.Unmarshal(r.body, &page); err != nil || page.Sort == "" {
				t.Fatalf("list%s: %v %s", query, err, r.body)
			}
		}
		ids := []string{}
		for _, it := range page.Items {
			ids = append(ids, it["id"].(string))
		}
		return r.status, ids, page.Items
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
	for query, want := range map[string]int{"?assignee=" + owner.MembershipID: http.StatusBadRequest, "?owner=none": http.StatusBadRequest, "?due=tomorrow": http.StatusBadRequest, "?phone=98": http.StatusBadRequest} {
		if st, _, _ := list(query); st != want {
			t.Errorf("reminders%s: %d, want %d", query, st, want)
		}
	}
}
