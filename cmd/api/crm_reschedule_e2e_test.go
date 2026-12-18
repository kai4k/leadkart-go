//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixtureOf → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
// arch-test:raw-sql-justified — seeds a pending reminder directly and reads its stored columns back.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// Reschedule on the wired stack with the public chain: the answer is the reminder as its worklist row (the lead
// named), the same X-Command-Id replays that answer, the stored due time moved and the due notice re-armed; a past
// time is 422 due_in_past, a cancelled reminder 409 reminder_not_pending, an unknown one 404.
func TestE2E_Reminder_RescheduleAnswersTheRowAndReplays(t *testing.T) {
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "reschedule")
	tok := owner.AccessToken
	lead := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	id := uuid.NewString()
	due, notified := time.Now().Add(48*time.Hour).UTC(), time.Now().Add(-time.Hour).UTC()
	tx := pg.NewTransactor(f.Pool)
	if err := tx.WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, notes, due_notified_at, created_at)
			VALUES ($1, $2, $3, $4, $4, 'manual', 'pending', $5, 'call', $6, now())`, id, owner.TenantID, lead, owner.MembershipID, due, notified)
		return err
	}); err != nil {
		t.Fatalf("seed reminder: %v", err)
	}
	path := "/api/v1/crm/reminders/" + id + "/reschedule"
	send := func(path string, body any, commandID string) httpResp {
		t.Helper()
		return f.doWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Command-Id": commandID, "X-Forwarded-For": "198.51.100.81"})
	}

	to := time.Now().Add(5 * 24 * time.Hour).UTC().Truncate(time.Second)
	cmd := uuid.NewString()
	first := send(path, map[string]any{"due_at": to}, cmd)
	var row map[string]any
	if first.status != http.StatusOK || json.Unmarshal(first.body, &row) != nil || row["id"] != id || row["lead_name"] != "Handover Lead" || row["notes"] != "call" {
		t.Fatalf("reschedule = %d %s, want 200 with the reminder's row", first.status, first.body)
	}
	if got, _ := time.Parse(time.RFC3339, row["due_at"].(string)); !got.Equal(to) {
		t.Fatalf("the answer's due_at = %v, want %v", row["due_at"], to)
	}
	again := send(path, map[string]any{"due_at": to}, cmd)
	if again.status != http.StatusOK || again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay = %d replay=%q %s, want the first answer", again.status, again.header.Get("X-Idempotent-Replay"), again.body)
	}
	var stored time.Time
	var armed bool
	if err := tx.WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT due_at, due_notified_at IS NULL FROM crm.reminders WHERE id = $1`, id).Scan(&stored, &armed)
	}); err != nil || !stored.Equal(to) || !armed {
		t.Fatalf("stored due_at %v (want %v), notice armed %v: %v", stored, to, armed, err)
	}

	if past := send(path, map[string]any{"due_at": time.Now().Add(-time.Hour)}, uuid.NewString()); past.status != http.StatusUnprocessableEntity || errCodeOf(past) != "due_in_past" {
		t.Fatalf("a past time = %d %s, want 422 due_in_past", past.status, past.body)
	}
	if missing := send("/api/v1/crm/reminders/"+uuid.NewString()+"/reschedule", map[string]any{"due_at": to}, uuid.NewString()); missing.status != http.StatusNotFound {
		t.Fatalf("an unknown reminder = %d %s, want 404", missing.status, missing.body)
	}
	if cancel := send("/api/v1/crm/reminders/"+id+"/cancel", map[string]any{"reason": "not needed"}, uuid.NewString()); cancel.status != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", cancel.status, cancel.body)
	}
	if done := send(path, map[string]any{"due_at": to.Add(time.Hour)}, uuid.NewString()); done.status != http.StatusConflict || errCodeOf(done) != "reminder_not_pending" {
		t.Fatalf("a cancelled reminder = %d %s, want 409 reminder_not_pending", done.status, done.body)
	}
}
