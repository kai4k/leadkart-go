//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

// ADR 0087 end to end: every write a route answers leaves exactly one row in common.audit_log_entry
// (a platform write, a module write, an Import inbox edit, a refusal), the Super Admin is flagged,
// and an operator's write into a foreign company is that one row, as platform.scope.write, which
// GET /platform/audit/access lists with its reason.

package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	importsdb "github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// A Super Admin's platform write (global suspend) leaves exactly one row: the operator, the platform
// route's act claim, the answer, and the Super Admin and platform flags.
func TestHTTP_WriteAudit_APlatformWriteLeavesOneFlaggedRow(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	company := f.RegisterAndLogin(t, "auditsuspend")
	member := f.CreateMember(t, company, "suspended")
	const operatorID = "0190a000-0000-7000-8000-0000000000e1"
	superAdmin := hosttest.MintOperatorJWT(t, f, operatorID, nil, true)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+member.PersonID+"/global-suspend", superAdmin,
		ports.GlobalSuspendPersonRequest{Reason: "audit http"})
	f.WantStatus(t, "global suspend", r, http.StatusOK)

	rows := hosttest.WriteAuditRows(t, f.Pool, "POST /api/v1/platform/persons/{personId}/global-suspend", "personId", member.PersonID)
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
func TestHTTP_WriteAudit_ALeadEditLeavesOneRow(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "auditlead")
	created := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Audit Lead", PhoneE164: "+919876500001", City: "Indore", Pincode: "452001", BusinessType: "PCD"})
	f.WantStatus(t, "create the lead", created, http.StatusCreated)
	lead := hosttest.DecodeInto[crmports.CreateLeadResponse](t, created.Body)
	route := "PATCH /api/v1/crm/leads/{leadId}"

	city := "Ujjain"
	f.WantStatus(t, "edit the lead", f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, owner.AccessToken,
		crmports.UpdateLeadRequest{City: &city}), http.StatusOK)
	rows := hosttest.WriteAuditRows(t, f.Pool, route, "leadId", lead.ID)
	if len(rows) != 1 {
		t.Fatalf("the lead edit left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionAPIWrite || !row.Succeeded || row.UserID != owner.PersonID || row.TenantID != owner.TenantID ||
		row.ActOperatorID != "" || row.Payload.MembershipID != owner.MembershipID || row.Payload.Status != http.StatusOK ||
		row.Payload.IsSuperUser || row.Payload.IsPlatform {
		t.Errorf("lead edit row = %+v, want one api.write by the owner in the company", row)
	}

	refused := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, owner.AccessToken, map[string]any{"colour": "red"})
	if refused.Status < http.StatusBadRequest {
		t.Fatalf("an edit with an unknown field: %d %s, want a refusal", refused.Status, refused.Body)
	}
	rows = hosttest.WriteAuditRows(t, f.Pool, route, "leadId", lead.ID)
	if len(rows) != 2 {
		t.Fatalf("after a refusal the lead has %d rows, want 2: %+v", len(rows), rows)
	}
	if row := rows[1]; row.Succeeded || row.Payload.Status != refused.Status || row.Payload.Code != hosttest.ErrCodeOf(refused) ||
		row.FailureReason != hosttest.ErrCodeOf(refused) || row.UserID != owner.PersonID {
		t.Errorf("refused edit row = %+v, want the refusal %d %s", row, refused.Status, hosttest.ErrCodeOf(refused))
	}
}

// An operator's write into a foreign company leaves ONE row (ADR 0087 decision 3): platform.scope.write
// with the company entered and the reason, and the platform-access trail lists it.
func TestHTTP_WriteAudit_AForeignScopeWriteLeavesOneRowInTheTrail(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.RegisterAndLogin(t, "auditforeign")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000e2"
		auditorID  = "0190a000-0000-7000-8000-0000000000e3"
	)
	operator := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{p.TenantsView, p.TenantsManage}, false)
	auditor := hosttest.MintOperatorJWTExact(t, f, auditorID, []string{p.TenantsView, p.AuditView}, false)

	r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/tenants/"+company.TenantID+"/profile", operator,
		ports.UpdateTenantProfileRequest{LegalName: "Audited Renamed Pvt Ltd", DisplayName: "Audited R"},
		map[string]string{"X-Tenant-Scope-Reason": "support ticket 8701"})
	f.WantStatus(t, "operator edits the profile with a reason", r, http.StatusOK)

	rows := hosttest.WriteAuditRows(t, f.Pool, "PATCH /api/v1/tenants/{tenantId}/profile", "tenantId", company.TenantID)
	if len(rows) != 1 {
		t.Fatalf("the foreign-scope write left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionPlatformScopeWrite || row.TenantID != company.TenantID || row.UserID != operatorID ||
		row.ActOperatorID != operatorID || row.Payload.Reason != "support ticket 8701" || !row.Succeeded || row.Payload.IsSuperUser {
		t.Errorf("foreign-scope row = %+v, want one platform.scope.write into the company with the reason", row)
	}

	f.WantStatus(t, "the trail without platform.audit.view", f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/audit/access", operator, nil), http.StatusForbidden)
	trail := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
	f.WantStatus(t, "read the trail", trail, http.StatusOK)
	got := hosttest.DecodeInto[ports.ListPlatformAccessResponse](t, trail.Body)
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
func TestHTTP_WriteAudit_AnInboxEditLeavesOneRowAndItsEditor(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		apps := host.WireImporting(hosttest.DepsOf(pool, time.Now))
		return crmapp.Application{}, apps.Orders, []host.ServerOption{host.WithPurchase(apps.Purchase), host.WithImports(apps.Imports),
			host.WithAudit(audit.NewWriter(pool, hosttest.SilentLogger(), time.Now), hosttest.SilentLogger(), otel.GetMeterProvider(), time.Now)}
	})
	owner := f.RegisterAndLogin(t, "auditinbox")
	hosttest.RunImportLog(t, f)
	imp := uuid.New()
	hosttest.WantCatalogStates(t, "products", hosttest.CatalogClient{F: f, Owner: owner}.Products(t, imp,
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateToFix)
	var held importsports.InboxRowSummaryDto
	hosttest.WaitFor(t, "the held row", func() bool {
		r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), owner.AccessToken, nil)
		if r.Status != http.StatusOK {
			return false
		}
		page := hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body)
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
	r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+held.ID, owner.AccessToken,
		map[string]any{"version": held.Version, "payload": payload}, map[string]string{"X-Command-Id": commandID})
	f.WantStatus(t, "edit the held row", r, http.StatusOK)
	if edited := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body); edited.EditedByMembershipID != owner.MembershipID || edited.EditedAt.IsZero() ||
		edited.EditedBySupport {
		t.Errorf("edit answer = %+v, want the owner as its editor", edited.InboxRowSummaryDto)
	}

	rows := hosttest.WriteAuditRows(t, f.Pool, "PATCH /api/v1/imports/inbox/{rowId}", "rowId", held.ID)
	if len(rows) != 1 {
		t.Fatalf("the inbox edit left %d rows, want exactly 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Action != audit.ActionAPIWrite || !row.Succeeded || row.UserID != owner.PersonID || row.TenantID != owner.TenantID ||
		row.Payload.CommandID != commandID || row.CorrelationID == "" || row.Payload.MembershipID != owner.MembershipID {
		t.Errorf("inbox edit row = %+v, want one api.write with the command and correlation ids", row)
	}

	var inbox importsdb.ImportsInboxRow
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(owner.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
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
func writeAuditRowsByTarget(t *testing.T, pool *pgxpool.Pool, route, key, value string) []hosttest.WriteAuditRow {
	t.Helper()
	var out []hosttest.WriteAuditRow
	for _, r := range hosttest.WriteAuditRows(t, pool, route, "", "") {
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
func TestHTTP_WriteAudit_AnImpersonationSessionLeavesItsEventsAndTargets(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	company := f.RegisterAndLogin(t, "auditimpersonated")
	const operatorID = "0190a000-0000-7000-8000-0000000000e4"
	op := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "audit http ticket 9001", DurationMinutes: 30})
	f.WantStatus(t, "open the session", r, http.StatusCreated)
	session := hosttest.DecodeInto[ports.CreateImpersonationSessionResponse](t, r.Body)

	// a write inside the session flags the Super Admin through the act claim (review AUD M-3)
	city := "Ujjain"
	created := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", session.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Impersonated Lead", PhoneE164: "+919876500002", City: "Indore", Pincode: "452001", BusinessType: "PCD"})
	f.WantStatus(t, "create a lead inside the session", created, http.StatusCreated)
	lead := hosttest.DecodeInto[crmports.CreateLeadResponse](t, created.Body)
	f.WantStatus(t, "edit it inside the session", f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead.ID, session.AccessToken,
		crmports.UpdateLeadRequest{City: &city}), http.StatusOK)
	if rows := hosttest.WriteAuditRows(t, f.Pool, "PATCH /api/v1/crm/leads/{leadId}", "leadId", lead.ID); len(rows) != 1 ||
		!rows[0].Payload.IsSuperUser || rows[0].ActOperatorID != operatorID || rows[0].ActReason != "audit http ticket 9001" || rows[0].TenantID != company.TenantID {
		t.Errorf("in-session write rows = %+v, want one flagged row by the operator in the company", rows)
	}

	f.WantStatus(t, "end the session", f.AuthedJSON(t, http.MethodDelete, "/api/v1/platform/impersonation/sessions/"+session.SessionID, op, nil), http.StatusNoContent)

	started := writeAuditRowsByTarget(t, f.Pool, "POST /api/v1/platform/impersonation/sessions", "session_id", session.SessionID)
	if len(started) != 1 || started[0].Payload.Targets["target_tenant_id"] != company.TenantID || started[0].UserID != operatorID ||
		!started[0].Payload.IsSuperUser || started[0].Payload.Status != http.StatusCreated {
		t.Errorf("start rows = %+v, want one row naming the session and the company", started)
	}
	ended := hosttest.WriteAuditRows(t, f.Pool, "DELETE /api/v1/platform/impersonation/sessions/{sessionId}", "sessionId", session.SessionID)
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
			p["reason"] != "audit http ticket 9001" || p["operator_is_super_user"] != true {
			t.Errorf("%s = %+v, want the operator, the company, the reason and the Super Admin flag", kind, p)
		}
	}
	if got := events["identity.impersonation_ended.v1"]["end_reason"]; got != string(impersonation.EndedByOperator) {
		t.Errorf("end_reason = %v, want %s (review AUD N-2)", got, impersonation.EndedByOperator)
	}
}

// Review AUD N-2, N2-4, review prodB sec1 I3: a session the process ends itself leaves its end event
// with the reason, in the same transaction that ends it. The operator changes their password (the
// stamp rotates); the session's token is refused at its next use, and that refusal ends the session
// at once: one identity.impersonation_ended.v1, end_reason stamp_rotated, with the operator's Super
// Admin flag the session kept, no janitor tick needed. Using the token again ends nothing more.
func TestHTTP_Impersonation_AStampRotationEndsTheSessionWithItsReason(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	company := f.RegisterAndLogin(t, "auditimplicitend")
	const operatorID = "0190a000-0000-7000-8000-0000000000e5"
	op := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "implicit end ticket 9002", DurationMinutes: 30})
	f.WantStatus(t, "open the session", r, http.StatusCreated)
	session := hosttest.DecodeInto[ports.CreateImpersonationSessionResponse](t, r.Body)

	f.WantStatus(t, "the operator changes their password", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", op,
		ports.ChangePasswordRequest{CurrentPassword: "Correct-Horse-Battery-9!" + operatorID[len(operatorID)-12:], NewPassword: "Another-Horse-Battery-7!e5"}), http.StatusNoContent)
	for use := range 2 {
		f.WantStatus(t, "the session's token after the rotation", f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads", session.AccessToken, nil), http.StatusUnauthorized)
		ended := hosttest.ImpersonationEndEvents(t, f.Pool, session.SessionID)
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
func TestHTTP_WriteAudit_AVerifiedRefusalBeforeRoutingLeavesOneRow(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return host.WireCrm(hosttest.DepsOf(pool, time.Now)), host.WireOrders(hosttest.DepsOf(pool, nil)), nil
	})
	owner := f.RegisterAndLogin(t, "auditprerouting")
	command := map[string]string{"X-Command-Id": uuid.Must(uuid.NewV7()).String(), "X-Forwarded-For": "198.51.100.71"}
	lead := func(name string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
			crmports.CreateLeadRequest{ContactName: name, PhoneE164: "+919876500071", City: "Indore", Pincode: "452001", BusinessType: "PCD"}, command)
	}
	f.WantStatus(t, "create the lead", lead("Before Routing"), http.StatusCreated)
	reused := lead("Another Body")
	f.WantStatus(t, "the same command id with another body", reused, http.StatusUnprocessableEntity)
	if hosttest.ErrCodeOf(reused) != "idempotency.key_reuse" {
		t.Fatalf("the reused id answered %s, want idempotency.key_reuse", reused.Body)
	}

	var before []hosttest.WriteAuditRow
	for _, row := range hosttest.WriteAuditRows(t, f.Pool, "POST /api/v1/crm/leads", "", "") {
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
func TestHTTP_WriteAudit_ARefusedImpersonationStartNamesTheCompanyItTried(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	const operatorID = "0190a000-0000-7000-8000-0000000000e6"
	op := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, false)
	const route = "POST /api/v1/platform/impersonation/sessions"
	missing := uuid.Must(uuid.NewV7()).String()
	f.WantStatus(t, "open a session into a company that does not exist", f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: missing, Reason: "refused start ticket 9003", DurationMinutes: 30}), http.StatusNotFound)
	if rows := writeAuditRowsByTarget(t, f.Pool, route, "target_tenant_id", missing); len(rows) != 1 || rows[0].Payload.Status != http.StatusNotFound ||
		rows[0].UserID != operatorID || rows[0].Payload.Targets["session_id"] != "" {
		t.Errorf("refused start rows = %+v, want one 404 row naming the company tried and no session", rows)
	}
	f.WantStatus(t, "open a session into a target that is not a UUID", f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: "not-a-company", Reason: "refused start ticket 9004", DurationMinutes: 30}), http.StatusBadRequest)
	for _, r := range hosttest.WriteAuditRows(t, f.Pool, route, "", "") {
		if r.UserID == operatorID && r.Payload.Status == http.StatusBadRequest && len(r.Payload.Targets) != 0 {
			t.Errorf("a target that is not a UUID was named: %+v", r.Payload.Targets)
		}
	}
}

// httpClock is a wall clock a test moves forward.
type httpClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *httpClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset) // arch-test:wall-clock — the http server runs on wall time, moved forward
}

func (c *httpClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// Review AUD N2-4: an expired session is gone to every lookup, and a lookup writes nothing: the
// operator's session list after the expiry is empty and leaves the outbox unchanged. The janitor's
// tick writes its one end event, reason expired; a second tick writes nothing more.
func TestHTTP_Impersonation_AnExpiredSessionEndsAtTheJanitorOnly(t *testing.T) {
	t.Parallel()
	clock := &httpClock{}
	f := hosttest.NewHTTPFixtureAt(t, clock.now)
	company := f.RegisterAndLogin(t, "auditexpiredend")
	const operatorID = "0190a000-0000-7000-8000-0000000000e9"
	op := hosttest.MintOperatorJWTExact(t, f, operatorID, []string{permission.IdentityPermissions.Platform.ImpersonationManage,
		permission.IdentityPermissions.Platform.TenantsView}, true)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", op,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "expiry ticket 9005", DurationMinutes: 30})
	f.WantStatus(t, "open the session", r, http.StatusCreated)
	session := hosttest.DecodeInto[ports.CreateImpersonationSessionResponse](t, r.Body)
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
	list := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", op, nil)
	f.WantStatus(t, "list the operator's sessions after the expiry", list, http.StatusOK)
	if listed := hosttest.DecodeInto[ports.ListImpersonationSessionsResponse](t, list.Body); len(listed.Sessions) != 0 {
		t.Fatalf("listed %+v, want the expired session gone", listed.Sessions)
	}
	if ended := hosttest.ImpersonationEndEvents(t, f.Pool, session.SessionID); len(ended) != 0 {
		t.Fatalf("the list read wrote %+v, want the outbox unchanged", ended)
	}
	host.TickJanitor(t.Context(), f.Janitor)
	ended := hosttest.ImpersonationEndEvents(t, f.Pool, session.SessionID)
	if len(ended) != 1 || ended[0]["end_reason"] != string(impersonation.EndExpired) || ended[0]["operator_is_super_user"] != true {
		t.Fatalf("end events = %+v, want one, expired, flagged", ended)
	}
	host.TickJanitor(t.Context(), f.Janitor)
	if again := hosttest.ImpersonationEndEvents(t, f.Pool, session.SessionID); len(again) != 1 {
		t.Fatalf("after a second tick: %+v, want still the one end event", again)
	}
}

// A lead's history is every audited write that named it, newest first, read with crm.leads.read; a
// lead the caller cannot see is 404.
func TestHTTP_LeadHistory_ListsTheLeadsWrites(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "leadhistory")
	created := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "History", PhoneE164: "+919876500072", City: "Indore", Pincode: "452001", BusinessType: "PCD"})
	f.WantStatus(t, "create the lead", created, http.StatusCreated)
	id := hosttest.DecodeInto[crmports.CreateLeadResponse](t, created.Body).ID
	f.WantStatus(t, "move its stage", f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+id+"/stage", owner.AccessToken,
		crmports.ChangeStageRequest{NewStage: "contacted"}), http.StatusOK)

	got := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+id+"/history", owner.AccessToken, nil)
	f.WantStatus(t, "read the history", got, http.StatusOK)
	history := hosttest.DecodeInto[crmports.ListLeadHistoryResponse](t, got.Body)
	routes := make([]string, 0, len(history.Events))
	for _, e := range history.Events {
		var payload map[string]any
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatalf("payload %s: %v", e.Payload, err)
		}
		if _, leaked := payload["record_ids"]; leaked {
			t.Errorf("a history row names other records: %s", e.Payload)
		}
		routes = append(routes, fmt.Sprint(payload["route"]))
	}
	want := []string{"POST /api/v1/crm/leads/{leadId}/stage"} // the create names no lead in its path
	if !slices.Equal(routes, want) {
		t.Errorf("history routes = %v, want %v", routes, want)
	}
	f.WantStatus(t, "a lead that does not exist", f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+uuid.Must(uuid.NewV7()).String()+"/history", owner.AccessToken, nil), http.StatusNotFound)
}
