//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
)

// One call dispatches the selected notes, each on its own docket; a note that cannot move and one that
// does not exist are skipped by code, and the retried command replays the first answer.
func TestE2E_Dispatch_BulkDispatch(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	tok := f.registerAndLogin(t, "bulkdispatch").AccessToken

	create := func(tag string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
			OrderID: invoicedOrderID(t, f, tok, tag), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
		})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create note: %d %s", r.status, r.body)
		}
		return c.ConsignmentNoteID
	}
	first, second, failed := create("BULK-A"), create("BULK-B"), create("BULK-C")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+failed+"/failed", tok, dispatchports.MarkFailedRequest{Reason: "customer refused"}); r.status != http.StatusOK {
		t.Fatalf("fail: %d %s", r.status, r.body)
	}
	unknown := uuid.NewString()
	body := dispatchports.BulkDispatchRequest{ConsignmentNotes: []dispatchports.BulkDispatchNoteRequest{
		{ConsignmentNoteID: first, DocketNumber: "DK-1"}, {ConsignmentNoteID: second, DocketNumber: "DK-2"},
		{ConsignmentNoteID: failed, DocketNumber: "DK-3"}, {ConsignmentNoteID: unknown, DocketNumber: "DK-4"},
	}}
	cmd := uuid.NewString()
	// the bulk calls run one saga request per note: bounded as a whole
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	send := func() httpResp {
		t.Helper()
		r, err := f.tryDo(ctx, http.MethodPost, "/api/v1/dispatch/consignment-notes/dispatches", tok, body,
			map[string]string{"X-Command-Id": cmd})
		if err != nil {
			t.Fatalf("bulk dispatch: %v", err)
		}
		return r
	}

	r := send()
	var out dispatchports.BulkDispatchResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
		t.Fatalf("bulk dispatch: %d %s", r.status, r.body)
	}
	codes := map[string]string{}
	for _, s := range out.Skipped {
		codes[s.ConsignmentNoteID] = s.Code
	}
	if out.Dispatched != 2 || len(codes) != 2 || codes[failed] != "invalid_status_transition" || codes[unknown] != "consignment_note_not_found" {
		t.Fatalf("answer %s", r.body)
	}
	for _, id := range []string{first, second} {
		waitFor(t, "the saga dispatches the note", func() bool {
			var n dispatchports.ConsignmentNoteDto
			return json.Unmarshal(f.authedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+id, tok, nil).body, &n) == nil && n.Status == "dispatched"
		})
	}
	again := send()
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(r.body) {
		t.Fatalf("replay: %d %s", again.status, again.body)
	}

	body.ConsignmentNotes = body.ConsignmentNotes[:1]
	body.ConsignmentNotes[0].DocketNumber = " "
	cmd = uuid.NewString()
	if x := send(); x.status != http.StatusBadRequest || !jsonHasError(x.body, "docket_number_required") {
		t.Fatalf("blank docket: %d %s", x.status, x.body)
	}
}
