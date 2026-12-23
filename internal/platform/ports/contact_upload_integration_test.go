//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real Postgres.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package ports_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

func uploadRow(name string) command.ImportContactRow {
	return command.ImportContactRow{
		ContactName: name, MobileE164: fmt.Sprintf("+9198764%05d", hosttest.SupplyMobileSeq.Add(1)), Pincode: "411001", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	}
}

type chunkAnswer struct {
	Results []bulkimport.RowResult `json:"results"`
}

func decodeChunk(t *testing.T, r hosttest.HttpResp) []bulkimport.RowResult {
	t.Helper()
	var a chunkAnswer
	if err := json.Unmarshal(r.Body, &a); err != nil {
		t.Fatalf("decode chunk answer: %v: %s", err, r.Body)
	}
	return a.Results
}

// A dry run writes nothing; a commit creates the contacts unverified under one upload; the approval verifies the upload's open
// contacts as a batch, one by one, and each lead is published by the step a call-verified contact's is.
func TestHTTP_Supply_UploadThenApprovePublishesBatch(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	f.StartPublishStep(t)
	importID := uuid.New()
	rows := []command.ImportContactRow{uploadRow("Upload One Traders"), uploadRow("Upload Two Traders"), uploadRow("Upload Three Traders")}

	if r := f.SendChunk(t, op, importID, true, "", rows...); r.Status != http.StatusOK {
		t.Fatalf("dry run: %d %s", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.UploadsPath, op, nil); r.Status != http.StatusOK || strings.Contains(string(r.Body), importID.String()) {
		t.Fatalf("a dry run left an upload: %d %s", r.Status, r.Body)
	}

	commit := f.SendChunk(t, op, importID, false, uuid.NewString(), rows...)
	if commit.Status != http.StatusOK {
		t.Fatalf("commit: %d %s", commit.Status, commit.Body)
	}
	res := decodeChunk(t, commit)
	if len(res) != 3 || res[0].ID == "" || !res[2].OK {
		t.Fatalf("commit results = %+v, want three created", res)
	}
	up := f.UploadOf(t, op, importID)
	if up.State != "open" || up.Rows != 3 || up.Created != 3 || up.StateCounts == nil || up.StateCounts.New != 3 || up.Approval != nil || up.FileName != "april.xlsx" {
		t.Fatalf("upload after the commit = %+v, want open, 3 rows, 3 new, no approval", up)
	}
	if d := f.ContactDetail(t, op, res[0].ID); d.State != "new" || d.PlatformLeadID != nil {
		t.Fatalf("an uploaded contact = %+v, want new and without a lead", d)
	}

	// one of them is rejected by staff before the approval: it is not verified by it
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.ContactsPath+"/"+res[2].ID+"/reject", op, platformports.RejectUnverifiedContactRequest{ReasonCode: "other", Reason: "no"}); r.Status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.Status, r.Body)
	}
	// the same numbers again are duplicates now
	if r := f.SendChunk(t, op, uuid.New(), true, "", rows[0]); r.Status != http.StatusOK || decodeChunk(t, r)[0].Errors["mobile_e164"][0] != "contact_duplicate" {
		t.Fatalf("a repeated number: %d %s, want the row refused as contact_duplicate", r.Status, r.Body)
	}

	limit := 4
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.UploadsPath+"/"+importID.String()+"/approvals", op, platformports.ApproveUploadRequest{Tier: "standard", Reason: " "}); r.Status != http.StatusUnprocessableEntity || !hosttest.JsonHasField(r.Body, "reason") {
		t.Fatalf("approval without a reason: %d %s, want 422 naming reason", r.Status, r.Body)
	}
	r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.UploadsPath+"/"+importID.String()+"/approvals", op,
		platformports.ApproveUploadRequest{Tier: "priority", SaleLimit: &limit, Reason: "called the whole list"})
	var approved platformports.ContactUploadDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &approved) != nil || approved.Approval == nil || approved.Approval.Tier != "priority" {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	for _, id := range []string{res[0].ID, res[1].ID} {
		lead := f.AwaitLead(t, op, id)
		if d := f.ContactDetail(t, op, id); d.State != "verified" || lead == "" {
			t.Fatalf("contact %s after the approval = %+v", id, d)
		}
	}
	final := f.UploadOf(t, op, importID)
	if final.State != "approved" || final.StateCounts == nil || final.StateCounts.Verified != 2 || final.StateCounts.Rejected != 1 || final.Approval.ApprovedCount == nil || *final.Approval.ApprovedCount != 2 {
		t.Fatalf("upload after the approval = %+v, want approved with 2 verified and 1 rejected", final)
	}
	if again := f.Id.AuthedJSON(t, http.MethodPost, hosttest.UploadsPath+"/"+importID.String()+"/approvals", op, platformports.ApproveUploadRequest{Tier: "standard", Reason: "again"}); again.Status != http.StatusConflict || !hosttest.JsonHasCode(again.Body, "already_approved") {
		t.Fatalf("a second approval: %d %s, want 409 already_approved", again.Status, again.Body)
	}
	// an approved upload takes no more chunks
	if late := f.SendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Late Traders")); late.Status != http.StatusConflict || !hosttest.JsonHasCode(late.Body, "already_approved") {
		t.Fatalf("a chunk after the approval: %d %s, want 409 already_approved", late.Status, late.Body)
	}
	list := f.Id.AuthedJSON(t, http.MethodGet, hosttest.UploadsPath+"?sort=uploaded_at:asc", op, nil)
	var page platformports.ListContactUploadsResponse
	if list.Status != http.StatusOK || json.Unmarshal(list.Body, &page) != nil || len(page.Items) != 1 || page.Sort != "uploaded_at:asc" {
		t.Fatalf("list uploads: %d %s", list.Status, list.Body)
	}
	if strings.Contains(string(list.Body), "state_counts") || strings.Contains(string(list.Body), "approved_count") || page.Items[0].State != "approved" {
		t.Fatalf("the list counts an upload's contacts or misreads its state: %s", list.Body)
	}
}

// A commit without X-Command-Id is refused before anything is read, and writes nothing.
func TestHTTP_Supply_UploadCommitNeedsCommandID(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	importID := uuid.New()
	r := f.SendChunk(t, op, importID, false, "", uploadRow("No Command Id Traders"))
	if r.Status != http.StatusBadRequest || !hosttest.JsonHasCode(r.Body, "command_id_required") {
		t.Fatalf("commit without X-Command-Id: %d %s, want 400 command_id_required", r.Status, r.Body)
	}
	if g := f.Id.AuthedJSON(t, http.MethodGet, hosttest.UploadsPath+"/"+importID.String(), op, nil); g.Status != http.StatusNotFound {
		t.Fatalf("the refused commit left an upload: %d %s", g.Status, g.Body)
	}
	bad := uploadRow("Half Valid")
	bad.City = ""
	if r := f.SendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Valid One"), bad); r.Status != http.StatusUnprocessableEntity || !hosttest.JsonHasCode(r.Body, "import_chunk_refused") {
		t.Fatalf("a commit with a failing row: %d %s, want 422 import_chunk_refused", r.Status, r.Body)
	}
	if g := f.Id.AuthedJSON(t, http.MethodGet, hosttest.UploadsPath+"/"+importID.String(), op, nil); g.Status != http.StatusNotFound {
		t.Fatalf("the refused commit left an upload: %d %s", g.Status, g.Body)
	}
}

// The same X-Command-Id answers the first answer and writes nothing again: a commit creates its contacts once, and an approval
// sends one event.
func TestHTTP_Supply_ApprovalReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	importID := uuid.New()
	rows := []command.ImportContactRow{uploadRow("Replay One Traders"), uploadRow("Replay Two Traders")}
	chunkID := "0190f1e2-0000-7000-8000-0000000d0021"
	first := f.SendChunk(t, op, importID, false, chunkID, rows...)
	second := f.SendChunk(t, op, importID, false, chunkID, rows...)
	if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
		t.Fatalf("commit: first %d %s, replay %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	if up := f.UploadOf(t, op, importID); up.Rows != 2 || up.Created != 2 {
		t.Fatalf("upload after a replayed commit = %+v, want 2 rows", up)
	}
	approval := platformports.ApproveUploadRequest{Tier: "standard", Reason: "all good"}
	hdr := map[string]string{"X-Command-Id": "0190f1e2-0000-7000-8000-0000000d0022"}
	a1 := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.UploadsPath+"/"+importID.String()+"/approvals", op, approval, hdr)
	a2 := f.Id.DoWithHeaders(t, http.MethodPost, hosttest.UploadsPath+"/"+importID.String()+"/approvals", op, approval, hdr)
	if a1.Status != http.StatusOK || a2.Status != http.StatusOK || a2.Header.Get("X-Idempotent-Replay") != "true" || string(a1.Body) != string(a2.Body) {
		t.Fatalf("approval: first %d %s, replay %d %s", a1.Status, a1.Body, a2.Status, a2.Body)
	}
	if got := hosttest.CountEvents(t, f, "platform.contact_upload_approved.v1"); got != 1 {
		t.Fatalf("approval events = %d, want 1", got)
	}
}

// Only platform staff holding the supply permission reach the upload routes: a company, even with the permission in its token, a
// platform token without it, and an operator inside a company's scope are refused.
func TestHTTP_Supply_OnlyPlatformStaffReachTheUploads(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	company := f.Id.RegisterAndLogin(t, "uploadco")
	company.AccessToken = f.MintBuyerTokenWith(t, company, permission.IdentityPermissions.PlatformUnverifiedContacts.Manage)
	noPerm := f.MintPlatformTokenNoSupply(t)
	importID := uuid.New()
	if r := f.SendChunk(t, op, importID, false, uuid.NewString(), uploadRow("Guarded Upload Traders")); r.Status != http.StatusOK {
		t.Fatalf("seed upload: %d %s", r.Status, r.Body)
	}
	chunk := bulkimport.Request[command.ImportContactRow]{DryRun: true, ImportID: uuid.New(), FileName: "x.xlsx", Rows: []command.ImportContactRow{uploadRow("Guarded Dry Traders")}}
	routes := map[string]any{
		"POST " + hosttest.BulkContactsPath:                                     chunk,
		"GET " + hosttest.UploadsPath:                                           nil,
		"GET " + hosttest.UploadsPath + "/" + importID.String():                 nil,
		"POST " + hosttest.UploadsPath + "/" + importID.String() + "/approvals": platformports.ApproveUploadRequest{Tier: "standard", Reason: "x"},
	}
	for route, body := range routes {
		method, path, _ := strings.Cut(route, " ")
		if r := f.Id.DoWithHeaders(t, method, path, company.AccessToken, body, nil); r.Status != http.StatusForbidden {
			t.Errorf("company token, %s = %d %s, want 403", route, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, method, path, noPerm, body, nil); r.Status != http.StatusForbidden {
			t.Errorf("platform token without the permission, %s = %d %s, want 403", route, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, method, path, op, body, hosttest.ScopeHdr(company.TenantID)); r.Status != http.StatusForbidden || !hosttest.JsonHasCode(r.Body, "tenant_scope_not_supported") {
			t.Errorf("operator inside a company's scope, %s = %d %s, want 403 tenant_scope_not_supported", route, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, method, path, "", body, nil); r.Status != http.StatusUnauthorized {
			t.Errorf("no token, %s = %d %s, want 401", route, r.Status, r.Body)
		}
	}
	if up := f.UploadOf(t, op, importID); up.State != "open" || up.Approval != nil {
		t.Errorf("the upload changed through a refused route: %+v", up)
	}
}
