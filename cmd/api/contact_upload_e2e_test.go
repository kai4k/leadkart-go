//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real Postgres.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

const (
	bulkContactsPath = "/api/v1/platform/unverified-contacts/bulk"
	uploadsPath      = "/api/v1/platform/contact-uploads"
)

func uploadRow(name string) command.ImportContactRow {
	return command.ImportContactRow{
		ContactName: name, MobileE164: fmt.Sprintf("+9198764%05d", supplyMobileSeq.Add(1)), Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

// sendChunk posts one chunk of an upload as token; commandID is sent as X-Command-Id when not empty.
func (f platformE2E) sendChunk(t *testing.T, token string, importID uuid.UUID, dry bool, commandID string, rows ...command.ImportContactRow) httpResp {
	t.Helper()
	var hdr map[string]string
	if commandID != "" {
		hdr = map[string]string{"X-Command-Id": commandID}
	}
	return f.id.doWithHeaders(t, http.MethodPost, bulkContactsPath, token,
		bulkimport.Request[command.ImportContactRow]{DryRun: dry, ImportID: importID, FileName: "april.xlsx", LastChunk: true, Rows: rows}, hdr)
}

func (f platformE2E) uploadOf(t *testing.T, token string, id uuid.UUID) platformports.ContactUploadDto {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodGet, uploadsPath+"/"+id.String(), token, nil)
	var d platformports.ContactUploadDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &d) != nil {
		t.Fatalf("get upload: %d %s", r.status, r.body)
	}
	return d
}

type chunkAnswer struct {
	Results []bulkimport.RowResult `json:"results"`
}

func decodeChunk(t *testing.T, r httpResp) []bulkimport.RowResult {
	t.Helper()
	var a chunkAnswer
	if err := json.Unmarshal(r.body, &a); err != nil {
		t.Fatalf("decode chunk answer: %v: %s", err, r.body)
	}
	return a.Results
}

// A dry run writes nothing; a commit creates the contacts unverified under one upload; the approval verifies the upload's open
// contacts as a batch, one by one, and each lead is published by the step a call-verified contact's is.
func TestE2E_Supply_UploadThenApprovePublishesBatch(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	f.startPublishStep(t)
	importID := uuid.New()
	rows := []command.ImportContactRow{uploadRow("Upload One Traders"), uploadRow("Upload Two Traders"), uploadRow("Upload Three Traders")}

	if r := f.sendChunk(t, op, importID, true, "", rows...); r.status != http.StatusOK {
		t.Fatalf("dry run: %d %s", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodGet, uploadsPath, op, nil); r.status != http.StatusOK || strings.Contains(string(r.body), importID.String()) {
		t.Fatalf("a dry run left an upload: %d %s", r.status, r.body)
	}

	commit := f.sendChunk(t, op, importID, false, uuid.NewString(), rows...)
	if commit.status != http.StatusOK {
		t.Fatalf("commit: %d %s", commit.status, commit.body)
	}
	res := decodeChunk(t, commit)
	if len(res) != 3 || res[0].ID == "" || !res[2].OK {
		t.Fatalf("commit results = %+v, want three created", res)
	}
	up := f.uploadOf(t, op, importID)
	if up.State != "open" || up.Rows != 3 || up.Created != 3 || up.StateCounts == nil || up.StateCounts.New != 3 || up.Approval != nil || up.FileName != "april.xlsx" {
		t.Fatalf("upload after the commit = %+v, want open, 3 rows, 3 new, no approval", up)
	}
	if d := f.contactDetail(t, op, res[0].ID); d.State != "new" || d.PlatformLeadID != nil {
		t.Fatalf("an uploaded contact = %+v, want new and without a lead", d)
	}

	// one of them is rejected by staff before the approval: it is not verified by it
	if r := f.id.authedJSON(t, http.MethodPost, contactsPath+"/"+res[2].ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "no"}); r.status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.status, r.body)
	}
	// the same numbers again are duplicates now
	if r := f.sendChunk(t, op, uuid.New(), true, "", rows[0]); r.status != http.StatusOK || decodeChunk(t, r)[0].Errors["mobile_e164"][0] != "contact_duplicate" {
		t.Fatalf("a repeated number: %d %s, want the row refused as contact_duplicate", r.status, r.body)
	}

	limit := 4
	if r := f.id.authedJSON(t, http.MethodPost, uploadsPath+"/"+importID.String()+"/approvals", op, platformports.ApproveUploadRequest{Tier: "standard", Reason: " "}); r.status != http.StatusUnprocessableEntity || !jsonHasField(r.body, "reason") {
		t.Fatalf("approval without a reason: %d %s, want 422 naming reason", r.status, r.body)
	}
	r := f.id.authedJSON(t, http.MethodPost, uploadsPath+"/"+importID.String()+"/approvals", op,
		platformports.ApproveUploadRequest{Tier: "priority", SaleLimit: &limit, Reason: "called the whole list"})
	var approved platformports.ContactUploadDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &approved) != nil || approved.Approval == nil || approved.Approval.Tier != "priority" {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	for _, id := range []string{res[0].ID, res[1].ID} {
		lead := f.awaitLead(t, op, id)
		if d := f.contactDetail(t, op, id); d.State != "verified" || lead == "" {
			t.Fatalf("contact %s after the approval = %+v", id, d)
		}
	}
	final := f.uploadOf(t, op, importID)
	if final.State != "approved" || final.StateCounts == nil || final.StateCounts.Verified != 2 || final.StateCounts.Rejected != 1 || final.Approval.ApprovedCount == nil || *final.Approval.ApprovedCount != 2 {
		t.Fatalf("upload after the approval = %+v, want approved with 2 verified and 1 rejected", final)
	}
	if again := f.id.authedJSON(t, http.MethodPost, uploadsPath+"/"+importID.String()+"/approvals", op, platformports.ApproveUploadRequest{Tier: "standard", Reason: "again"}); again.status != http.StatusConflict || !jsonHasCode(again.body, "already_approved") {
		t.Fatalf("a second approval: %d %s, want 409 already_approved", again.status, again.body)
	}
	// an approved upload takes no more chunks
	if late := f.sendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Late Traders")); late.status != http.StatusConflict || !jsonHasCode(late.body, "already_approved") {
		t.Fatalf("a chunk after the approval: %d %s, want 409 already_approved", late.status, late.body)
	}
	list := f.id.authedJSON(t, http.MethodGet, uploadsPath+"?sort=uploaded_at:asc", op, nil)
	var page platformports.ListContactUploadsResponse
	if list.status != http.StatusOK || json.Unmarshal(list.body, &page) != nil || len(page.Items) != 1 || page.Sort != "uploaded_at:asc" {
		t.Fatalf("list uploads: %d %s", list.status, list.body)
	}
	if strings.Contains(string(list.body), "state_counts") || strings.Contains(string(list.body), "approved_count") || page.Items[0].State != "approved" {
		t.Fatalf("the list counts an upload's contacts or misreads its state: %s", list.body)
	}
}

// A commit without X-Command-Id is refused before anything is read, and writes nothing.
func TestE2E_Supply_UploadCommitNeedsCommandID(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	importID := uuid.New()
	r := f.sendChunk(t, op, importID, false, "", uploadRow("No Command Id Traders"))
	if r.status != http.StatusBadRequest || !jsonHasCode(r.body, "command_id_required") {
		t.Fatalf("commit without X-Command-Id: %d %s, want 400 command_id_required", r.status, r.body)
	}
	if g := f.id.authedJSON(t, http.MethodGet, uploadsPath+"/"+importID.String(), op, nil); g.status != http.StatusNotFound {
		t.Fatalf("the refused commit left an upload: %d %s", g.status, g.body)
	}
	bad := uploadRow("Half Valid")
	bad.City = ""
	if r := f.sendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Valid One"), bad); r.status != http.StatusUnprocessableEntity || !jsonHasCode(r.body, "import_chunk_refused") {
		t.Fatalf("a commit with a failing row: %d %s, want 422 import_chunk_refused", r.status, r.body)
	}
	if g := f.id.authedJSON(t, http.MethodGet, uploadsPath+"/"+importID.String(), op, nil); g.status != http.StatusNotFound {
		t.Fatalf("the refused commit left an upload: %d %s", g.status, g.body)
	}
}

// The same X-Command-Id answers the first answer and writes nothing again: a commit creates its contacts once, and an approval
// sends one event.
func TestE2E_Supply_ApprovalReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	importID := uuid.New()
	rows := []command.ImportContactRow{uploadRow("Replay One Traders"), uploadRow("Replay Two Traders")}
	chunkID := "0190f1e2-0000-7000-8000-0000000d0021"
	first := f.sendChunk(t, op, importID, false, chunkID, rows...)
	second := f.sendChunk(t, op, importID, false, chunkID, rows...)
	if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("commit: first %d %s, replay %d %s", first.status, first.body, second.status, second.body)
	}
	if up := f.uploadOf(t, op, importID); up.Rows != 2 || up.Created != 2 {
		t.Fatalf("upload after a replayed commit = %+v, want 2 rows", up)
	}
	approval := platformports.ApproveUploadRequest{Tier: "standard", Reason: "all good"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0022"}
	a1 := f.id.doWithHeaders(t, http.MethodPost, uploadsPath+"/"+importID.String()+"/approvals", op, approval, hdr)
	a2 := f.id.doWithHeaders(t, http.MethodPost, uploadsPath+"/"+importID.String()+"/approvals", op, approval, hdr)
	if a1.status != http.StatusOK || a2.status != http.StatusOK || a2.header.Get("X-Idempotent-Replay") != "true" || string(a1.body) != string(a2.body) {
		t.Fatalf("approval: first %d %s, replay %d %s", a1.status, a1.body, a2.status, a2.body)
	}
	if got := countEvents(t, f, "platform.contact_upload_approved.v1"); got != 1 {
		t.Fatalf("approval events = %d, want 1", got)
	}
}

// Only platform staff holding the supply permission reach the upload routes: a company, even with the permission in its token, a
// platform token without it, and an operator inside a company's scope are refused.
func TestE2E_Supply_OnlyPlatformStaffReachTheUploads(t *testing.T) {
	t.Parallel()
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	company := f.id.registerAndLogin(t, "uploadco")
	company.AccessToken = f.mintBuyerTokenWith(t, company, permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	noPerm := f.mintPlatformTokenNoSupply(t)
	importID := uuid.New()
	if r := f.sendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Guarded Upload Traders")); r.status != http.StatusOK {
		t.Fatalf("seed upload: %d %s", r.status, r.body)
	}
	chunk := bulkimport.Request[command.ImportContactRow]{DryRun: true, ImportID: uuid.New(), FileName: "x.xlsx", Rows: []command.ImportContactRow{uploadRow("Guarded Dry Traders")}}
	routes := map[string]any{
		"POST " + bulkContactsPath:                                     chunk,
		"GET " + uploadsPath:                                           nil,
		"GET " + uploadsPath + "/" + importID.String():                 nil,
		"POST " + uploadsPath + "/" + importID.String() + "/approvals": platformports.ApproveUploadRequest{Tier: "standard", Reason: "x"},
	}
	for route, body := range routes {
		method, path, _ := strings.Cut(route, " ")
		if r := f.id.doWithHeaders(t, method, path, company.AccessToken, body, nil); r.status != http.StatusForbidden {
			t.Errorf("company token, %s = %d %s, want 403", route, r.status, r.body)
		}
		if r := f.id.doWithHeaders(t, method, path, noPerm, body, nil); r.status != http.StatusForbidden {
			t.Errorf("platform token without the permission, %s = %d %s, want 403", route, r.status, r.body)
		}
		if r := f.id.doWithHeaders(t, method, path, op, body, scopeHdr(company.TenantID)); r.status != http.StatusForbidden || !jsonHasCode(r.body, "tenant_scope_not_supported") {
			t.Errorf("operator inside a company's scope, %s = %d %s, want 403 tenant_scope_not_supported", route, r.status, r.body)
		}
		if r := f.id.doWithHeaders(t, method, path, "", body, nil); r.status != http.StatusUnauthorized {
			t.Errorf("no token, %s = %d %s, want 401", route, r.status, r.body)
		}
	}
	if up := f.uploadOf(t, op, importID); up.State != "open" || up.Approval != nil {
		t.Errorf("the upload changed through a refused route: %+v", up)
	}
}
