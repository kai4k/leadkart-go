//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const documentSettingsPath = "/api/v1/company/document-settings"

// ADR 0091 end to end: a company saves its letterhead, signature, print bank and copy labels; a
// replayed save writes once, the account number is never read back, and a member without the
// permission neither reads nor writes them.
func TestE2E_DocumentSettings_SaveReadReplay(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t)
	owner := f.registerAndLogin(t, "docsettings")

	read := func(token string) companysettingsports.DocumentSettingsDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, documentSettingsPath, token, nil)
		f.wantStatus(t, "read document settings", r, http.StatusOK)
		return decodeInto[companysettingsports.DocumentSettingsDto](t, r.body)
	}
	if got := read(owner.AccessToken); got.Version != 0 || got.SignatoryTitle == "" || len(got.CopyLabels["invoice"]) != 3 {
		t.Fatalf("defaults: %+v", got)
	}

	upload := func(purpose string) string {
		t.Helper()
		r := f.upload(t, owner.AccessToken, uuid.NewString(), newUploadForm(t, purpose, smallPNG(t)))
		f.wantStatus(t, "upload "+purpose, r, http.StatusCreated)
		return decodeInto[documentsports.CreatedDto](t, r.body).ID
	}
	logo, signature := upload("letterhead_logo"), upload("signature")

	r := f.authedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, companysettingsports.BankAccountRequest{
		Name: "HDFC current", Bank: "HDFC Bank", IFSC: "HDFC0000123", AccountNumber: "50100012345678",
	})
	f.wantStatus(t, "add the bank account", r, http.StatusCreated)
	account := decodeInto[companysettingsports.BankAccountDto](t, r.body)

	body := map[string]any{
		"logo_file_id": logo, "signature_file_id": signature, "print_bank_account_id": account.ID,
		"phone": "9876500002", "upi_id": "acme@hdfc", "show_upi_qr": true, "expected_version": 0,
		"copy_labels": map[string][]string{"invoice": {"Original"}},
	}
	command := map[string]string{"X-Command-Id": uuid.NewString()}
	first := f.doWithHeaders(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body, command)
	f.wantStatus(t, "save", first, http.StatusOK)
	replay := f.doWithHeaders(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body, command)
	f.wantStatus(t, "replayed save", replay, http.StatusOK)

	got := read(owner.AccessToken)
	if got.Version != 1 || got.LogoFileID != logo || got.SignatureFileID != signature || got.Phone != "+919876500002" || !got.ShowUPIQR {
		t.Errorf("saved settings: %+v", got)
	}
	if b := got.PrintBankAccount; b == nil || b.ID != account.ID || b.AccountNumberMasked != "****5678" {
		t.Errorf("print bank: %+v", got.PrintBankAccount)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(replay.body, &raw); err != nil || string(raw["version"]) != "1" {
		t.Errorf("replay body: %s", replay.body)
	}
	// read before any other write: one audit row for the save and its replay
	if audited := writeAuditRows(t, f.Pool, "PUT "+documentSettingsPath, "", ""); len(audited) != 1 {
		t.Errorf("audit rows = %d, want 1: %+v", len(audited), audited)
	}

	stale := f.authedJSON(t, http.MethodPut, documentSettingsPath, owner.AccessToken, body)
	f.wantStatus(t, "stale save", stale, http.StatusConflict)

	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)
	f.wantStatus(t, "rep reads", f.authedJSON(t, http.MethodGet, documentSettingsPath, repTok, nil), http.StatusForbidden)
	f.wantStatus(t, "rep saves", f.authedJSON(t, http.MethodPut, documentSettingsPath, repTok, body), http.StatusForbidden)
}

// A LeadKart operator inside a company reads its document settings; writing them takes an
// impersonation session, as for the commerce policy.
func TestE2E_DocumentSettings_OperatorInScope(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "docscope")
	operator := mintOperatorJWTExact(t, f, "", []string{p.TenantsView, p.ImpersonationManage}, false)
	inside := map[string]string{"X-Tenant-Id": company.TenantID, "X-Tenant-Scope-Reason": "support ticket 7401"}
	body := map[string]any{"jurisdiction": "Indore", "expected_version": 0}

	f.wantStatus(t, "operator reads", f.doWithHeaders(t, http.MethodGet, documentSettingsPath, operator, nil, inside), http.StatusOK)
	f.wantStatus(t, "operator writes in scope", f.doWithHeaders(t, http.MethodPut, documentSettingsPath, operator, body, inside), http.StatusForbidden)

	session := f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operator,
		ports.CreateImpersonationSessionRequest{TargetTenantID: company.TenantID, Reason: "document settings", DurationMinutes: 30})
	f.wantStatus(t, "start impersonation", session, http.StatusCreated)
	acting := decodeInto[ports.CreateImpersonationSessionResponse](t, session.body).AccessToken

	saved := f.authedJSON(t, http.MethodPut, documentSettingsPath, acting, body)
	f.wantStatus(t, "operator saves while impersonating", saved, http.StatusOK)
	if got := decodeInto[companysettingsports.DocumentSettingsDto](t, saved.body); got.Version != 1 || got.Jurisdiction != "Indore" {
		t.Errorf("saved: %+v", got)
	}
}
