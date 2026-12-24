//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"context"
	"net/http"
	"testing"

	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The workbook's Open bills sheet through the real public chain (idempotency middleware included),
// Postgres and the outbox: POST /api/v1/orders/opening-receivables/bulk posts a customer's open bills as
// Orders opening receivables, against the customer account an earlier customer_accounts import landed.

// chunk is a customer's bill, the customer's opening credit and a bill of a customer no import landed.
func openingChunk() []orderscommand.ImportOpeningReceivableRow {
	return []orderscommand.ImportOpeningReceivableRow{
		{Key: "C1|INV-88", PartyKey: "C1", BillNumber: "INV-88", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"},
		{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-12-09", OpenAmount: "-500"},
		{Key: "C9|INV-1", PartyKey: "C9", BillNumber: "INV-1", BillDate: "2026-04-01", OpenAmount: "100"},
	}
}

// A dry run answers every row and writes nothing; the commit posts the customer's bill and credit (the bill
// due after the account's 30 days), holds the bill of the customer no import landed (waiting for its
// account) in the Import inbox, and logs the chunk; the same command id replays the answer and posts
// nothing twice; a rerun under another import answers each posted row already_there; and a re-export
// whose keys drifted is a clash with the posted records, never a second posting.
func TestHTTP_OpeningReceivablesBulk_PostsOnceAndTheRerunPostsNothing(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "openrecv")

	dry := w.Send(t, true, uuid.Nil, uuid.NewString(), openingChunk()...)
	w.F.WantStatus(t, "dry run", dry, http.StatusOK)
	d := hosttest.DecodeInto[hosttest.LandedAnswer](t, dry.Body)
	if got := hosttest.LandedStates(d.Results); d.ImportID == uuid.Nil || got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated || got[2] != bulkimport.StateToFix {
		t.Fatalf("dry run = %s", dry.Body)
	}
	if n := w.Receivables(t); n != 0 {
		t.Fatalf("a dry run posted %d receivables", n)
	}

	commandID := uuid.NewString()
	first := w.Send(t, false, d.ImportID, commandID, openingChunk()...)
	w.F.WantStatus(t, "commit", first, http.StatusOK)
	res := hosttest.DecodeInto[hosttest.LandedAnswer](t, first.Body)
	if got := hosttest.LandedStates(res.Results); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated || got[2] != bulkimport.StateToFix {
		t.Fatalf("states = %v, want the dry run's", got)
	}
	want := bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Field: "party_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}}
	if r := res.Results[2].Reasons; len(r) != 1 || r[0].Code != want.Code || r[0].Field != want.Field || r[0].Ref == nil || *r[0].Ref != *want.Ref {
		t.Fatalf("C9 reasons = %+v, want %+v", r, want)
	}

	get := w.F.DoWithHeaders(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+res.Results[0].ID, w.Owner.AccessToken, nil, nil)
	w.F.WantStatus(t, "GET opening receivable", get, http.StatusOK)
	inv := hosttest.DecodeInto[ordersports.OpeningReceivableDto](t, get.Body)
	if inv.CustomerLeadID != w.CustomerC1 || inv.Kind != "bill" || inv.Number != "INV-88" || inv.DueOn != "2026-05-10" ||
		inv.TermsDays != 30 || inv.OpenPaise != 250000 || inv.BillAmountPaise == nil || *inv.BillAmountPaise != 300000 ||
		inv.ImportID != d.ImportID.String() {
		t.Fatalf("opening receivable = %s", get.Body)
	}
	if n := hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountOpeningDifferencesOfImport(ctx, d.ImportID.String())
	}); n != 1 {
		t.Fatalf("opening credits = %d, want 1", n)
	}
	hosttest.WaitForLine(t, w.F, w.Owner.AccessToken, d.ImportID, "the log line of the chunk", hosttest.InboxLogLine{CreatedCount: 2, FailedCount: 1, Status: "done"})
	if n := hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountOpenInboxRowsOfImport(ctx, d.ImportID.String())
	}); n != 1 {
		t.Fatalf("open inbox rows = %d, want 1 (C9's bill)", n)
	}

	// The same command id: the stored answer, nothing posted again.
	replay := w.Send(t, false, d.ImportID, commandID, openingChunk()...)
	w.F.WantStatus(t, "replay", replay, http.StatusOK)
	if string(replay.Body) != string(first.Body) {
		t.Fatalf("replay = %s, want the first answer %s", replay.Body, first.Body)
	}
	if n := w.Receivables(t); n != 2 {
		t.Fatalf("receivables after the replay = %d, want 2", n)
	}

	// A rerun under another import: the posted rows are already there, with their records.
	again := w.Commit(t, uuid.New(), openingChunk()[:2]...)
	for i, r := range again.Results {
		if r.State != bulkimport.StateAlreadyThere || r.ID != res.Results[i].ID {
			t.Fatalf("rerun row %d = %+v, want already_there %s", i, r, res.Results[i].ID)
		}
	}

	// A re-export whose keys drifted: each row clashes with the record it would post again.
	drifted := openingChunk()[:2]
	for i := range drifted {
		drifted[i].Key += "|re-export"
	}
	clash := w.Commit(t, uuid.New(), drifted...)
	for i, r := range clash.Results {
		if r.State != bulkimport.StateToFix || len(r.Reasons) != 1 || r.Reasons[0].Code != bulkimport.CodeClashesWith || r.Reasons[0].RecordID != res.Results[i].ID {
			t.Fatalf("drifted row %d = %+v, want to fix, clashes_with naming %s", i, r, res.Results[i].ID)
		}
	}
	if n := w.Receivables(t); n != 2 {
		t.Fatalf("receivables after the rerun and the drift = %d, want 2: nothing posted twice", n)
	}
}
