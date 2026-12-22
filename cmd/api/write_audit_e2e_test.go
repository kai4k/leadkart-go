//go:build integration

// arch-test:raw-sql-reason — reads the audit row back where no route shows it (the stored action, user,
// tenant, failure reason); no typed query lists rows by the route in their payload.
// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

// ADR 0087 end to end: every write a route answers leaves exactly one row in common.audit_log_entry
// (a platform write, a module write, an Import inbox edit, a refusal), the Super Admin is flagged,
// and an operator's write into a foreign company is that one row, as platform.scope.write, which
// GET /platform/audit/access lists with its reason.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	importsdb "github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// writeAuditRow is one audit row as the edge write audit leaves it.
type writeAuditRow struct {
	Action        string
	UserID        string
	TenantID      string
	Succeeded     bool
	FailureReason string
	ActOperatorID string
	ActReason     string
	ActSessionID  string
	CorrelationID string
	Payload       struct {
		Method       string            `json:"method"`
		Route        string            `json:"route"`
		PathIDs      map[string]string `json:"path_ids"`
		Status       int               `json:"status"`
		Code         string            `json:"code"`
		CommandID    string            `json:"command_id"`
		MembershipID string            `json:"membership_id"`
		IsSuperUser  bool              `json:"is_super_user"`
		IsPlatform   bool              `json:"is_platform"`
		Reason       string            `json:"reason"`
		Targets      map[string]string `json:"targets"`
		Stage        string            `json:"stage"`
		Format       string            `json:"format"`
		Rows         *int              `json:"rows"`
		Params       map[string]string `json:"params"`
	}
}

// writeAuditRows reads, oldest first, every audit row naming route whose path value name is value:
// one request's rows, whatever their action.
func writeAuditRows(t *testing.T, pool *pgxpool.Pool, route, name, value string) []writeAuditRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT action, coalesce(user_id::text, ''), coalesce(tenant_id::text, ''), succeeded, coalesce(failure_reason, ''),
       coalesce(act_operator_id::text, ''), coalesce(act_reason, ''), coalesce(correlation_id::text, ''), payload, coalesce(act_session_id::text, '')
FROM   common.audit_log_entry
WHERE  payload->>'route' = $1 AND ($2 = '' OR payload->'path_ids'->>$2 = $3)
ORDER  BY occurred_at_utc, id`, route, name, value)
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	defer rows.Close()
	var out []writeAuditRow
	for rows.Next() {
		var (
			r       writeAuditRow
			payload []byte
		)
		if err := rows.Scan(&r.Action, &r.UserID, &r.TenantID, &r.Succeeded, &r.FailureReason, &r.ActOperatorID, &r.ActReason,
			&r.CorrelationID, &payload, &r.ActSessionID); err != nil {
			t.Fatalf("scan audit row: %v", err)
		}
		if err := json.Unmarshal(payload, &r.Payload); err != nil {
			t.Fatalf("audit payload %s: %v", payload, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("audit rows: %v", err)
	}
	return out
}

// A Super Admin's platform write (global suspend) leaves exactly one row: the operator, the platform
// route's act claim, the answer, and the Super Admin and platform flags.
func TestE2E_WriteAudit_APlatformWriteLeavesOneFlaggedRow(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	company := f.registerAndLogin(t, "auditsuspend")
	member := f.createMember(t, company, "suspended")
	const operatorID = "0190a000-0000-7000-8000-0000000000e1"
	superAdmin := mintOperatorJWT(t, f, operatorID, nil, true)

	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+member.personID+"/global-suspend", superAdmin,
		ports.GlobalSuspendPersonRequest{Reason: "audit e2e"})
	f.wantStatus(t, "global suspend", r, http.StatusOK)

	rows := writeAuditRows(t, f.Pool, "POST /api/v1/platform/persons/{personId}/global-suspend", "personId", member.personID)
	if len(rows) != 1 {
		t.Fatalf("global suspend left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.Action != audit.ActionAPIWrite || !row.Succeeded || row.FailureReason != "" || row.UserID != operatorID ||
		row.ActOperatorID != operatorID || row.ActReason != authn.ScopeActReasonPlatform ||
		row.Payload.Method != http.MethodPost || row.Payload.Status != http.StatusOK || !row.Payload.IsSuperUser || !row.Payload.IsPlatform {
		t.Errorf("global suspend row = %+v, want one flagged api.write by the operator", row)
	}
}

// A module write (a CRM lead edit) leaves exactly one row naming the member, the company and the
// answer; a refused edit of the same lead leaves its own one row with the refusal's code.
func TestE2E_WriteAudit_ALeadEditLeavesOneRow(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "auditlead")
	created := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Audit Lead", PhoneE164: "+919876500001", City: "Indore", Pincode: "452001", BusinessType: "PCD"})
	f.wantStatus(t, "create the lead", created, http.StatusCreated)
	lead := decodeInto[crmports.CreateLeadResponse](t, created.body)
	route := "PATCH /api/v1/crm/leads/{leadId}"

	city := "Ujjain"
	f.wantStatus(t, "edit the lead", f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, owner.AccessToken,
		crmports.UpdateLeadRequest{City: &city}), http.StatusOK)
	rows := writeAuditRows(t, f.Pool, route, "leadId", lead.ID)
	if len(rows) != 1 {
		t.Fatalf("the lead edit left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionAPIWrite || !row.Succeeded || row.UserID != owner.PersonID || row.TenantID != owner.TenantID ||
		row.ActOperatorID != "" || row.Payload.MembershipID != owner.MembershipID || row.Payload.Status != http.StatusOK ||
		row.Payload.IsSuperUser || row.Payload.IsPlatform {
		t.Errorf("lead edit row = %+v, want one api.write by the owner in the company", row)
	}

	refused := f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, owner.AccessToken, map[string]any{"colour": "red"})
	if refused.status < http.StatusBadRequest {
		t.Fatalf("an edit with an unknown field: %d %s, want a refusal", refused.status, refused.body)
	}
	rows = writeAuditRows(t, f.Pool, route, "leadId", lead.ID)
	if len(rows) != 2 {
		t.Fatalf("after a refusal the lead has %d rows, want 2: %+v", len(rows), rows)
	}
	if row := rows[1]; row.Succeeded || row.Payload.Status != refused.status || row.Payload.Code != errCodeOf(refused) ||
		row.FailureReason != errCodeOf(refused) || row.UserID != owner.PersonID {
		t.Errorf("refused edit row = %+v, want the refusal %d %s", row, refused.status, errCodeOf(refused))
	}
}

// An operator's write into a foreign company leaves ONE row (ADR 0087 decision 3): platform.scope.write
// with the company entered and the reason, and the platform-access trail lists it.
func TestE2E_WriteAudit_AForeignScopeWriteLeavesOneRowInTheTrail(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "auditforeign")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000e2"
		auditorID  = "0190a000-0000-7000-8000-0000000000e3"
	)
	operator := mintOperatorJWTExact(t, f, operatorID, []string{p.TenantsView, p.TenantsManage}, false)
	auditor := mintOperatorJWTExact(t, f, auditorID, []string{p.TenantsView, p.AuditView}, false)

	r := f.doWithHeaders(t, http.MethodPatch, "/api/v1/tenants/"+company.TenantID+"/profile", operator,
		ports.UpdateTenantProfileRequest{LegalName: "Audited Renamed Pvt Ltd", DisplayName: "Audited R"},
		map[string]string{"X-Tenant-Scope-Reason": "support ticket 8701"})
	f.wantStatus(t, "operator edits the profile with a reason", r, http.StatusOK)

	rows := writeAuditRows(t, f.Pool, "PATCH /api/v1/tenants/{tenantId}/profile", "tenantId", company.TenantID)
	if len(rows) != 1 {
		t.Fatalf("the foreign-scope write left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionPlatformScopeWrite || row.TenantID != company.TenantID || row.UserID != operatorID ||
		row.ActOperatorID != operatorID || row.Payload.Reason != "support ticket 8701" || !row.Succeeded || row.Payload.IsSuperUser {
		t.Errorf("foreign-scope row = %+v, want one platform.scope.write into the company with the reason", row)
	}

	trail := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
	f.wantStatus(t, "read the trail", trail, http.StatusOK)
	got := decodeInto[ports.ListPlatformAccessResponse](t, trail.body)
	if len(got.Entries) != 1 {
		t.Fatalf("trail = %+v, want the one write", got.Entries)
	}
	if e := got.Entries[0]; e.Kind != "write" || e.TenantID != company.TenantID || e.Method != http.MethodPatch ||
		e.Route != "PATCH /api/v1/tenants/{tenantId}/profile" || e.Reason != "support ticket 8701" || e.Status != http.StatusOK {
		t.Errorf("trail entry = %+v", e)
	}
}

// An Import inbox edit through the public chain leaves exactly one row (with its X-Command-Id and the
// request's correlation id), and the inbox row itself records its editor.
func TestE2E_WriteAudit_AnInboxEditLeavesOneRowAndItsEditor(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		apps := wireImporting(depsOf(pool, time.Now))
		return crmapp.Application{}, apps.Orders, []serverOption{withPurchase(apps.Purchase), withImports(apps.Imports),
			withAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider(), time.Now)}
	})
	owner := f.registerAndLogin(t, "auditinbox")
	runImportLog(t, f)
	imp := uuid.New()
	wantCatalogStates(t, "products", catalogClient{f: f, owner: owner}.products(t, imp,
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateToFix)
	var held importsports.InboxRowSummaryDto
	waitFor(t, "the held row", func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), owner.AccessToken, nil)
		if r.status != http.StatusOK {
			return false
		}
		page := decodeInto[importsports.ListInboxResponse](t, r.body)
		if len(page.Items) != 1 {
			return false
		}
		held = page.Items[0]
		return true
	})
	if !held.EditedAt.IsZero() || held.EditedByMembershipID != "" {
		t.Fatalf("held row = %+v, want no editor", held)
	}

	var payload map[string]any
	if err := json.Unmarshal(held.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	payload["name"] = "NEMOCIN 500"
	commandID := uuid.NewString()
	r := f.doWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+held.ID, owner.AccessToken,
		map[string]any{"version": held.Version, "payload": payload}, map[string]string{"X-Command-Id": commandID})
	f.wantStatus(t, "edit the held row", r, http.StatusOK)
	if edited := decodeInto[importsports.InboxRowDto](t, r.body); edited.EditedByMembershipID != owner.MembershipID || edited.EditedAt.IsZero() ||
		edited.EditedBySupport {
		t.Errorf("edit answer = %+v, want the owner as its editor", edited.InboxRowSummaryDto)
	}

	rows := writeAuditRows(t, f.Pool, "PATCH /api/v1/imports/inbox/{rowId}", "rowId", held.ID)
	if len(rows) != 1 {
		t.Fatalf("the inbox edit left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionAPIWrite || !row.Succeeded || row.UserID != owner.PersonID || row.TenantID != owner.TenantID ||
		row.Payload.CommandID != commandID || row.CorrelationID == "" || row.Payload.MembershipID != owner.MembershipID {
		t.Errorf("inbox edit row = %+v, want one api.write with the command and correlation ids", row)
	}

	var inbox importsdb.ImportsInboxRow
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
		inbox, err = importsdb.New(tx).GetInboxRow(ctx, importsdb.GetInboxRowParams{TenantID: identitytest.UUID(t, owner.TenantID), ID: identitytest.UUID(t, held.ID)})
		return err
	})
	if err != nil {
		t.Fatalf("read the inbox row: %v", err)
	}
	editor, operator, editedAt := inbox.EditedByMembershipID, inbox.EditedByOperatorPersonID, inbox.EditedAt
	if !editor.Valid || pgconv.UUIDFromPg(editor).String() != owner.MembershipID || operator.Valid || !editedAt.Valid {
		t.Errorf("inbox row editor columns = %v %v %v, want the owner's membership and a time", editor, operator, editedAt)
	}
}

// writeAuditRowsByTarget reads, oldest first, every audit row of route whose targets name key = value.
func writeAuditRowsByTarget(t *testing.T, pool *pgxpool.Pool, route, key, value string) []writeAuditRow {
	t.Helper()
	var out []writeAuditRow
	for _, r := range writeAuditRows(t, pool, route, "", "") {
		if r.Payload.Targets[key] == value {
			out = append(out, r)
		}
	}
	return out
}

// Review AUD C-1: opening and ending an impersonation session leave a durable record in the session
// command's own transaction (identity.impersonation_started.v1 and .._ended.v1 in the outbox, naming
// the operator, the session, the company, the reason and the Super Admin flag), and each edge row
// names the session and the company.
func TestE2E_WriteAudit_AnImpersonationSessionLeavesItsEventsAndTargets(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	company := f.registerAndLogin(t, "auditimpersonated")
	const operatorID = "0190a000-0000-7000-8000-0000000000e4"
	op := mintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)

	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "audit e2e ticket 9001", DurationMinutes: 30})
	f.wantStatus(t, "open the session", r, http.StatusCreated)
	session := decodeInto[ports.CreateImpersonationSessionResponse](t, r.body)

	// a write inside the session flags the Super Admin through the act claim (review AUD M-3)
	city := "Ujjain"
	created := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", session.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Impersonated Lead", PhoneE164: "+919876500002", City: "Indore", Pincode: "452001", BusinessType: "PCD"})
	f.wantStatus(t, "create a lead inside the session", created, http.StatusCreated)
	lead := decodeInto[crmports.CreateLeadResponse](t, created.body)
	f.wantStatus(t, "edit it inside the session", f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, session.AccessToken,
		crmports.UpdateLeadRequest{City: &city}), http.StatusOK)
	if rows := writeAuditRows(t, f.Pool, "PATCH /api/v1/crm/leads/{leadId}", "leadId", lead.ID); len(rows) != 1 ||
		!rows[0].Payload.IsSuperUser || rows[0].ActOperatorID != operatorID || rows[0].ActReason != "audit e2e ticket 9001" || rows[0].TenantID != company.TenantID {
		t.Errorf("in-session write rows = %+v, want one flagged row by the operator in the company", rows)
	}

	f.wantStatus(t, "end the session", f.authedJSON(t, http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+session.SessionID, op, nil), http.StatusNoContent)

	started := writeAuditRowsByTarget(t, f.Pool, "POST /api/v1/platform/impersonation/sessions", "session_id", session.SessionID)
	if len(started) != 1 || started[0].Payload.Targets["target_tenant_id"] != company.TenantID || started[0].UserID != operatorID ||
		!started[0].Payload.IsSuperUser || started[0].Payload.Status != http.StatusCreated {
		t.Errorf("start rows = %+v, want one row naming the session and the company", started)
	}
	ended := writeAuditRows(t, f.Pool, "DELETE /api/v1/platform/impersonation/sessions/{sessionId}", "sessionId", session.SessionID)
	if len(ended) != 1 || ended[0].Payload.Targets["target_tenant_id"] != company.TenantID || ended[0].Payload.Status != http.StatusNoContent {
		t.Errorf("end rows = %+v, want one row naming the session (path) and the company", ended)
	}

	events := map[string]map[string]any{} // arch-test:bare-any-generic — a free-form event payload in a test
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		kind := row.Message.Metadata.Get(messaging.HeaderEventType)
		if kind != "identity.impersonation_started.v1" && kind != "identity.impersonation_ended.v1" {
			continue
		}
		var p map[string]any // arch-test:bare-any-generic — a free-form event payload in a test
		if err := json.Unmarshal(row.Message.Payload, &p); err != nil {
			t.Fatalf("event payload: %v", err)
		}
		if p["session_id"] == session.SessionID {
			events[kind] = p
		}
	}
	for _, kind := range []string{"identity.impersonation_started.v1", "identity.impersonation_ended.v1"} {
		p, ok := events[kind]
		if !ok || p["operator_person_id"] != operatorID || p["target_tenant_id"] != company.TenantID ||
			p["reason"] != "audit e2e ticket 9001" || p["operator_is_super_user"] != true {
			t.Errorf("%s = %+v, want the operator, the company, the reason and the Super Admin flag", kind, p)
		}
	}
	if got := events["identity.impersonation_ended.v1"]["end_reason"]; got != string(impersonation.EndedByOperator) {
		t.Errorf("end_reason = %v, want %s (review AUD N-2)", got, impersonation.EndedByOperator)
	}
}

// impersonationEndEvents reads the end events of one session from the outbox, oldest first (read-only:
// every call sees them all).
func impersonationEndEvents(t *testing.T, pool *pgxpool.Pool, sessionID string) []map[string]any { // arch-test:bare-any-generic — a free-form event payload in a test
	t.Helper()
	var out []map[string]any // arch-test:bare-any-generic — a free-form event payload in a test
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != "identity.impersonation_ended.v1" {
			continue
		}
		var p map[string]any // arch-test:bare-any-generic — a free-form event payload in a test
		if err := json.Unmarshal(row.Message.Payload, &p); err != nil {
			t.Fatalf("event payload: %v", err)
		}
		if p["session_id"] == sessionID {
			out = append(out, p)
		}
	}
	return out
}

// Review AUD N-2, N2-4, review prodB sec1 I3: a session the process ends itself leaves its end event
// with the reason, in the same transaction that ends it. The operator changes their password (the
// stamp rotates); the session's token is refused at its next use, and that refusal ends the session
// at once: one identity.impersonation_ended.v1, end_reason stamp_rotated, with the operator's Super
// Admin flag the session kept, no janitor tick needed. Using the token again ends nothing more.
func TestE2E_Impersonation_AStampRotationEndsTheSessionWithItsReason(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	company := f.registerAndLogin(t, "auditimplicitend")
	const operatorID = "0190a000-0000-7000-8000-0000000000e5"
	op := mintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "implicit end ticket 9002", DurationMinutes: 30})
	f.wantStatus(t, "open the session", r, http.StatusCreated)
	session := decodeInto[ports.CreateImpersonationSessionResponse](t, r.body)

	f.wantStatus(t, "the operator changes their password", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password", op,
		ports.ChangePasswordRequest{CurrentPassword: "Correct-Horse-Battery-9!" + operatorID[len(operatorID)-12:], NewPassword: "Another-Horse-Battery-7!e5"}), http.StatusNoContent)
	for use := range 2 {
		f.wantStatus(t, "the session's token after the rotation", f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads", session.AccessToken, nil), http.StatusUnauthorized)
		ended := impersonationEndEvents(t, f.Pool, session.SessionID)
		if len(ended) != 1 || ended[0]["end_reason"] != string(impersonation.EndStampRotated) || ended[0]["operator_is_super_user"] != true ||
			ended[0]["target_tenant_id"] != company.TenantID {
			t.Fatalf("after refused use %d end events = %+v, want one, stamp_rotated, flagged", use+1, ended)
		}
	}
}

// Review AUD I-2, ADR 0087 decision 5: a write the public chain refuses before routing is still one
// row when its caller is verified. A lead created under an X-Command-Id, then the same id sent with
// another body, is refused by idempotency (422 idempotency.key_reuse) before the mux: that refusal is
// one api.write row (stage before_routing) naming the owner, the company and the route; the first,
// routed create is its own row.
func TestE2E_WriteAudit_AVerifiedRefusalBeforeRoutingLeavesOneRow(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "auditprerouting")
	command := map[string]string{"X-Command-Id": uuid.Must(uuid.NewV7()).String(), "X-Forwarded-For": "198.51.100.71"}
	lead := func(name string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
			crmports.CreateLeadRequest{ContactName: name, PhoneE164: "+919876500071", City: "Indore", Pincode: "452001", BusinessType: "PCD"}, command)
	}
	f.wantStatus(t, "create the lead", lead("Before Routing"), http.StatusCreated)
	reused := lead("Another Body")
	f.wantStatus(t, "the same command id with another body", reused, http.StatusUnprocessableEntity)
	if errCodeOf(reused) != "idempotency.key_reuse" {
		t.Fatalf("the reused id answered %s, want idempotency.key_reuse", reused.body)
	}

	var before []writeAuditRow
	for _, row := range writeAuditRows(t, f.Pool, "POST /api/v1/crm/leads", "", "") {
		if row.UserID == owner.PersonID && row.Payload.Stage == "before_routing" {
			before = append(before, row)
		}
	}
	if len(before) != 1 {
		t.Fatalf("the refused write left %d before-routing rows, want exactly 1: %+v", len(before), before)
	}
	if row := before[0]; row.Action != audit.ActionAPIWrite || row.Succeeded || row.TenantID != owner.TenantID ||
		row.Payload.MembershipID != owner.MembershipID || row.Payload.Status != http.StatusUnprocessableEntity ||
		row.Payload.Code != "idempotency.key_reuse" || row.FailureReason != "idempotency.key_reuse" || row.Payload.CommandID != command["X-Command-Id"] {
		t.Errorf("before-routing row = %+v, want the owner's 422 idempotency.key_reuse", row)
	}
}

// Review AUD N-3: a refused impersonation start names the company it tried, vetted (a canonical
// UUID); a target that is not one names nothing.
func TestE2E_WriteAudit_ARefusedImpersonationStartNamesTheCompanyItTried(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	const operatorID = "0190a000-0000-7000-8000-0000000000e6"
	op := mintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, false)
	const route = "POST /api/v1/platform/impersonation/sessions"
	missing := uuid.Must(uuid.NewV7()).String()
	f.wantStatus(t, "open a session into a company that does not exist", f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: missing, Reason: "refused start ticket 9003", DurationMinutes: 30}), http.StatusNotFound)
	if rows := writeAuditRowsByTarget(t, f.Pool, route, "target_tenant_id", missing); len(rows) != 1 || rows[0].Payload.Status != http.StatusNotFound ||
		rows[0].UserID != operatorID || rows[0].Payload.Targets["session_id"] != "" {
		t.Errorf("refused start rows = %+v, want one 404 row naming the company tried and no session", rows)
	}
	f.wantStatus(t, "open a session into a target that is not a UUID", f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: "not-a-company", Reason: "refused start ticket 9004", DurationMinutes: 30}), http.StatusBadRequest)
	for _, r := range writeAuditRows(t, f.Pool, route, "", "") {
		if r.UserID == operatorID && r.Payload.Status == http.StatusBadRequest && len(r.Payload.Targets) != 0 {
			t.Errorf("a target that is not a UUID was named: %+v", r.Payload.Targets)
		}
	}
}

// e2eClock is a wall clock a test moves forward.
type e2eClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *e2eClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset) // arch-test:wall-clock — the e2e server runs on wall time, moved forward
}

func (c *e2eClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// Review AUD N2-4: an expired session is gone to every lookup, and a lookup writes nothing: the
// operator's session list after the expiry is empty and leaves the outbox unchanged. The janitor's
// tick writes its one end event, reason expired; a second tick writes nothing more.
func TestE2E_Impersonation_AnExpiredSessionEndsAtTheJanitorOnly(t *testing.T) {
	t.Parallel()
	clock := &e2eClock{}
	f := newE2EFixtureAt(t, clock.now)
	company := f.registerAndLogin(t, "auditexpiredend")
	const operatorID = "0190a000-0000-7000-8000-0000000000e9"
	op := mintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "expiry ticket 9005", DurationMinutes: 30})
	f.wantStatus(t, "open the session", r, http.StatusCreated)
	session := decodeInto[ports.CreateImpersonationSessionResponse](t, r.body)
	claims, err := f.Issuer.Verify(op)
	if err != nil {
		t.Fatal(err)
	}

	clock.advance(31 * time.Minute)
	op, err = f.Issuer.Issue(jwt.IssueArgs{ // the operator's own token, minted again on the moved clock
		PersonID: claims.Subject, TenantID: claims.TenantID, TenantSlug: claims.TenantSlug, MembershipID: claims.MembershipID,
		SecurityStamp: claims.SecurityStamp, FamilyID: claims.FamilyID, IsPlatform: claims.IsPlatform, IsSuperUser: claims.IsSuperUser,
		Permissions: claims.Permissions,
	})
	if err != nil {
		t.Fatal(err)
	}
	list := f.authedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", op, nil)
	f.wantStatus(t, "list the operator's sessions after the expiry", list, http.StatusOK)
	if listed := decodeInto[ports.ListImpersonationSessionsResponse](t, list.body); len(listed.Sessions) != 0 {
		t.Fatalf("listed %+v, want the expired session gone", listed.Sessions)
	}
	if ended := impersonationEndEvents(t, f.Pool, session.SessionID); len(ended) != 0 {
		t.Fatalf("the list read wrote %+v, want the outbox unchanged", ended)
	}
	f.janitor.tick(t.Context())
	ended := impersonationEndEvents(t, f.Pool, session.SessionID)
	if len(ended) != 1 || ended[0]["end_reason"] != string(impersonation.EndExpired) || ended[0]["operator_is_super_user"] != true {
		t.Fatalf("end events = %+v, want one, expired, flagged", ended)
	}
	f.janitor.tick(t.Context())
	if again := impersonationEndEvents(t, f.Pool, session.SessionID); len(again) != 1 {
		t.Fatalf("after a second tick: %+v, want still the one end event", again)
	}
}
