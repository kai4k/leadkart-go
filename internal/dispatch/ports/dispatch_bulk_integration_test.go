//go:build integration

package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// One call dispatches the selected notes, each on its own docket; a note that cannot move and one that
// does not exist are skipped by code, and the retried command replays the first answer.
func TestHTTP_Dispatch_BulkDispatch(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	tok := f.RegisterAndLogin(t, "bulkdispatch").AccessToken

	create := func(tag string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes", tok, dispatchports.CreateConsignmentNoteRequest{
			OrderID: hosttest.InvoicedOrderID(t, f, tok, tag), CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 1000,
		})
		var c dispatchports.CreateConsignmentNoteResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create note: %d %s", r.Status, r.Body)
		}
		return c.ConsignmentNoteID
	}
	first, second, failed := create("BULK-A"), create("BULK-B"), create("BULK-C")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/dispatch/consignment-notes/"+failed+"/failed", tok, dispatchports.MarkFailedRequest{Reason: "customer refused"}); r.Status != http.StatusOK {
		t.Fatalf("fail: %d %s", r.Status, r.Body)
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
	send := func() hosttest.HttpResp {
		t.Helper()
		r, err := f.TryDo(ctx, http.MethodPost, "/api/v1/dispatch/consignment-notes/dispatches", tok, body,
			map[string]string{"X-Command-Id": cmd})
		if err != nil {
			t.Fatalf("bulk dispatch: %v", err)
		}
		return r
	}

	r := send()
	var out dispatchports.BulkDispatchResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("bulk dispatch: %d %s", r.Status, r.Body)
	}
	codes := map[string]string{}
	for _, s := range out.Skipped {
		codes[s.ConsignmentNoteID] = s.Code
	}
	if out.Dispatched != 2 || len(codes) != 2 || codes[failed] != "invalid_status_transition" || codes[unknown] != "consignment_note_not_found" {
		t.Fatalf("answer %s", r.Body)
	}
	for _, id := range []string{first, second} {
		hosttest.WaitFor(t, "the saga dispatches the note", func() bool {
			var n dispatchports.ConsignmentNoteDto
			return json.Unmarshal(f.AuthedJSON(t, http.MethodGet, "/api/v1/dispatch/consignment-notes/"+id, tok, nil).Body, &n) == nil && n.Status == "dispatched"
		})
	}
	again := send()
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(r.Body) {
		t.Fatalf("replay: %d %s", again.Status, again.Body)
	}

	body.ConsignmentNotes = body.ConsignmentNotes[:1]
	body.ConsignmentNotes[0].DocketNumber = " "
	cmd = uuid.NewString()
	if x := send(); x.Status != http.StatusBadRequest || !hosttest.JsonHasError(x.Body, "docket_number_required") {
		t.Fatalf("blank docket: %d %s", x.Status, x.Body)
	}
}
