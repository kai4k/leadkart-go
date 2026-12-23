//go:build integration

// arch-test:no-timeout-needed — newHTTPChainFixtureOf → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// Reschedule on the wired stack with the public chain: the answer is the reminder as its worklist row (the lead
// named), the same X-Command-Id replays that answer, the stored due time moved and the due notice re-armed; a past
// time is 422 due_in_past, a cancelled reminder 409 reminder_not_pending, an unknown one 404.
func TestHTTP_Reminder_RescheduleAnswersTheRowAndReplays(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return host.WireCrm(hosttest.DepsOf(pool, time.Now)), host.WireOrders(hosttest.DepsOf(pool, nil)), nil
	})
	owner := f.RegisterAndLogin(t, "reschedule")
	tok := owner.AccessToken
	lead := f.SeedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	id := uuid.NewString()
	due, notified := time.Now().Add(48*time.Hour).UTC(), time.Now().Add(-time.Hour).UTC()
	creator := f.CreateMember(t, owner, "creator")
	crmtest.SeedPendingReminderBy(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), id, lead, owner.MembershipID, creator.MembershipID, due, "call", &notified, time.Now())
	path := "/api/v1/crm/reminders/" + id + "/reschedule"
	send := func(path string, body any, commandID string) hosttest.HttpResp {
		t.Helper()
		return f.DoWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Command-Id": commandID, "X-Forwarded-For": "198.51.100.81"})
	}

	to := time.Now().Add(5 * 24 * time.Hour).UTC().Truncate(time.Second)
	cmd := uuid.NewString()
	first := send(path, map[string]any{"due_at": to}, cmd)
	var row map[string]any
	if first.Status != http.StatusOK || json.Unmarshal(first.Body, &row) != nil || row["id"] != id || row["lead_name"] != "Handover Lead" || row["notes"] != "call" {
		t.Fatalf("reschedule = %d %s, want 200 with the reminder's row", first.Status, first.Body)
	}
	if got, _ := time.Parse(time.RFC3339, row["due_at"].(string)); !got.Equal(to) {
		t.Fatalf("the answer's due_at = %v, want %v", row["due_at"], to)
	}
	again := send(path, map[string]any{"due_at": to}, cmd)
	if again.Status != http.StatusOK || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("replay = %d replay=%q %s, want the first answer", again.Status, again.Header.Get("X-Idempotent-Replay"), again.Body)
	}
	rem := crmtest.Reminder(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), id)
	stored, armed := pgconv.TimeFromPg(rem.DueAt), !rem.DueNotifiedAt.Valid
	if by := pgconv.UUIDFromPg(rem.CreatedByMembershipID).String(); by != creator.MembershipID {
		t.Fatalf("a reschedule changed the creator to %s, want %s", by, creator.MembershipID)
	}
	if !stored.Equal(to) || !armed {
		t.Fatalf("stored due_at %v (want %v), notice armed %v", stored, to, armed)
	}

	if past := send(path, map[string]any{"due_at": time.Now().Add(-time.Hour)}, uuid.NewString()); past.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(past) != "due_in_past" {
		t.Fatalf("a past time = %d %s, want 422 due_in_past", past.Status, past.Body)
	}
	if missing := send("/api/v1/crm/reminders/"+uuid.NewString()+"/reschedule", map[string]any{"due_at": to}, uuid.NewString()); missing.Status != http.StatusNotFound {
		t.Fatalf("an unknown reminder = %d %s, want 404", missing.Status, missing.Body)
	}
	if cancel := send("/api/v1/crm/reminders/"+id+"/cancel", map[string]any{"reason": "not needed"}, uuid.NewString()); cancel.Status != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", cancel.Status, cancel.Body)
	}
	if done := send(path, map[string]any{"due_at": to.Add(time.Hour)}, uuid.NewString()); done.Status != http.StatusConflict || hosttest.ErrCodeOf(done) != "reminder_not_pending" {
		t.Fatalf("a cancelled reminder = %d %s, want 409 reminder_not_pending", done.Status, done.Body)
	}
}
