//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the forwarder stops with the test.
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
)

const followUpsBulkURL = "/api/v1/crm/follow-ups/bulk"

// The follow-ups import on the wired stack: a call whose lead has not landed waits for it (in the inbox, naming
// the lead key); the inbox retry once the lead is imported lands the call on the lead and
// raises its last contact; a row that names the lead already there lands at once; the same X-Command-Id replays
// the stored answer; and the same key again is already_there.
func TestE2E_FollowUpsImport_WaitsForItsLeadThenLandsAndRaisesLastContact(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	waiting := crmcommand.ImportFollowUpRow{Key: "F1", LeadKey: "L1", Date: "2026-12-01 15:30", Outcome: "Connected", Notes: "spoke to the owner"}
	imp := uuid.New()
	res := r.post(t, followUpsBulkURL, bulkimport.LandingRequest[crmcommand.ImportFollowUpRow]{ImportID: imp, FileName: "leads.xlsx", LastChunk: true,
		Rows: []crmcommand.ImportFollowUpRow{waiting}})
	if res[0].State != bulkimport.StateToFix || len(res[0].Reasons) == 0 || res[0].Reasons[0].Code != bulkimport.CodeWaitingFor {
		t.Fatalf("a call before its lead = %+v, want to_fix waiting_for", res[0])
	}
	row := openInboxRow(t, r.f, r.owner.AccessToken, "lead_follow_ups", "F1")
	if row.SourceKey != "F1" {
		t.Fatalf("the inbox row = %+v", row)
	}

	_, leads := r.importLeads(t, crmcommand.ImportLeadRow{Key: "L1", Name: "Asha Pharma", Phone: "9829011111", Pincode: "302001", AddressLine1: "Shop 4", State: "Rajasthan"})
	leadID := leads[0].ID
	// a commit never releases waiting rows: the owner retries the held call, which now finds its lead
	wantLanded(t, "the retried call", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/crm/follow-ups/bulk/retry", "notes", "spoke to the owner"))
	waitFor(t, "the call on the lead", func() bool {
		c := r.f.do(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/calls", r.owner.AccessToken, nil)
		if c.status != http.StatusOK {
			return false
		}
		items := decodeInto[crmports.ListLeadCallsResponse](t, c.body).Items
		return len(items) == 1 && items[0].Outcome == "connected" && items[0].Notes == "spoke to the owner"
	})
	waitFor(t, "the lead's last contact", func() bool {
		want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		return r.lead(t, leadID).LastContactedAt.Equal(want)
	})

	// a call for a lead that is there lands at once, and the same command replays
	row2 := crmcommand.ImportFollowUpRow{Key: "F2", LeadKey: "L1", Date: "2026-12-02", Outcome: "no such label"}
	cmd, again := uuid.NewString(), uuid.New()
	send := func() httpResp {
		return r.f.doWithHeaders(t, http.MethodPost, followUpsBulkURL, r.owner.AccessToken,
			bulkimport.LandingRequest[crmcommand.ImportFollowUpRow]{ImportID: again, FileName: "leads.xlsx", LastChunk: true, Rows: []crmcommand.ImportFollowUpRow{row2}},
			map[string]string{"X-Command-Id": cmd, "X-Forwarded-For": "198.51.100.53"})
	}
	first, second := send(), send()
	r.f.wantStatus(t, "the call for a lead that is there", first, http.StatusOK)
	got := decodeInto[landedAnswer](t, first.body).Results[0]
	if got.State != bulkimport.StateCreated || len(got.Notes) == 0 || got.Notes[0].Code != "mapped_to_other" {
		t.Fatalf("F2 = %+v, want created with the mapped_to_other note", got)
	}
	if second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
		t.Fatalf("the same X-Command-Id replays: header %q", second.header.Get("X-Idempotent-Replay"))
	}
	rerun := r.post(t, followUpsBulkURL, bulkimport.LandingRequest[crmcommand.ImportFollowUpRow]{ImportID: uuid.New(), FileName: "leads.xlsx", LastChunk: true,
		Rows: []crmcommand.ImportFollowUpRow{row2}})
	if rerun[0].State != bulkimport.StateAlreadyThere || rerun[0].ID != got.ID {
		t.Fatalf("rerun of F2 = %+v, want already_there under %s", rerun[0], got.ID)
	}
}
