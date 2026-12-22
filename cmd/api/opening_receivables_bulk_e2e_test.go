//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-reason — the proofs count the rows of Orders opening receivables and the Import
// inbox as the database owner: a dry run, a replay and a clash must leave the books unchanged.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The workbook's Open bills sheet through the real public chain (idempotency middleware included),
// Postgres and the outbox: POST /api/v1/orders/opening-receivables/bulk posts a customer's open bills as
// Orders opening receivables, against the customer account an earlier customer_accounts import landed.

const openingReceivablesBulkPath = "/api/v1/orders/opening-receivables/bulk"

// openingReceivablesWorld is a fresh company with a CRM customer whose account (C1, 30 days) an earlier
// import landed, and the import log running (the inbox projection and the log lines come from the outbox).
type openingReceivablesWorld struct {
	f          e2eFixture
	owner      registeredTenant
	customerC1 string
}

func newOpeningReceivablesWorld(t *testing.T, prefix string) *openingReceivablesWorld {
	t.Helper()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		apps := wireImporting(depsOf(pool, time.Now))
		return wireCrm(depsOf(pool, time.Now)), apps.Orders, []serverOption{withPurchase(apps.Purchase), withImports(apps.Imports)}
	})
	runImportLog(t, f)
	owner := f.registerAndLogin(t, prefix)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken,
		crmports.CreateLeadRequest{ContactName: "Sharma Medicals", PhoneE164: uniquePhone(), Pincode: "452001", StateCode: "23"})
	var lead crmports.CreateLeadResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &lead) != nil {
		t.Fatalf("create lead: %d %s", r.status, r.body)
	}
	origin, err := bulkimport.NewOrigin(uuid.New(), "C1")
	if err != nil {
		t.Fatal(err)
	}
	thirty := 30
	account, err := customeraccount.NewImported(tenant.ID(owner.TenantID), lead.ID, &thirty, nil, origin, membership.ID(owner.MembershipID), uuid.Nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	accounts := ordersadapters.NewCustomerAccountRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := accounts.AddMany(t.Context(), tenant.ID(owner.TenantID), []*customeraccount.Account{account}); err != nil {
		t.Fatalf("land the customer account: %v", err)
	}
	return &openingReceivablesWorld{f: f, owner: owner, customerC1: lead.ID}
}

func (w *openingReceivablesWorld) send(t *testing.T, dryRun bool, importID uuid.UUID, commandID string, rows ...orderscommand.ImportOpeningReceivableRow) httpResp {
	t.Helper()
	return w.f.doWithHeaders(t, http.MethodPost, openingReceivablesBulkPath, w.owner.AccessToken, bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		DryRun: dryRun, ImportID: importID, FileName: "open-bills.xlsx", LastChunk: true, Rows: rows,
	}, map[string]string{"X-Command-Id": commandID, "X-Forwarded-For": "198.51.100.18"})
}

func (w *openingReceivablesWorld) commit(t *testing.T, importID uuid.UUID, rows ...orderscommand.ImportOpeningReceivableRow) landedAnswer {
	t.Helper()
	r := w.send(t, false, importID, uuid.NewString(), rows...)
	w.f.wantStatus(t, "commit", r, http.StatusOK)
	return decodeInto[landedAnswer](t, r.body)
}

func (w *openingReceivablesWorld) receivables(t *testing.T) int {
	t.Helper()
	return ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = $1`, w.owner.TenantID)
}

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
func TestE2E_OpeningReceivablesBulk_PostsOnceAndTheRerunPostsNothing(t *testing.T) {
	t.Parallel()
	w := newOpeningReceivablesWorld(t, "openrecv")

	dry := w.send(t, true, uuid.Nil, uuid.NewString(), openingChunk()...)
	w.f.wantStatus(t, "dry run", dry, http.StatusOK)
	d := decodeInto[landedAnswer](t, dry.body)
	if got := landedStates(d.Results); d.ImportID == uuid.Nil || got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated || got[2] != bulkimport.StateToFix {
		t.Fatalf("dry run = %s", dry.body)
	}
	if n := w.receivables(t); n != 0 {
		t.Fatalf("a dry run posted %d receivables", n)
	}

	commandID := uuid.NewString()
	first := w.send(t, false, d.ImportID, commandID, openingChunk()...)
	w.f.wantStatus(t, "commit", first, http.StatusOK)
	res := decodeInto[landedAnswer](t, first.body)
	if got := landedStates(res.Results); got[0] != bulkimport.StateCreated || got[1] != bulkimport.StateCreated || got[2] != bulkimport.StateToFix {
		t.Fatalf("states = %v, want the dry run's", got)
	}
	want := bulkimport.Reason{Code: bulkimport.CodeWaitingFor, Field: "party_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: "C9"}}
	if r := res.Results[2].Reasons; len(r) != 1 || r[0].Code != want.Code || r[0].Field != want.Field || r[0].Ref == nil || *r[0].Ref != *want.Ref {
		t.Fatalf("C9 reasons = %+v, want %+v", r, want)
	}

	get := w.f.doWithHeaders(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+res.Results[0].ID, w.owner.AccessToken, nil, nil)
	w.f.wantStatus(t, "GET opening receivable", get, http.StatusOK)
	inv := decodeInto[ordersports.OpeningReceivableDto](t, get.body)
	if inv.CustomerLeadID != w.customerC1 || inv.Kind != "bill" || inv.Number != "INV-88" || inv.DueOn != "2026-05-10" ||
		inv.TermsDays != 30 || inv.OpenPaise != 250000 || inv.BillAmountPaise == nil || *inv.BillAmountPaise != 300000 ||
		inv.ImportID != d.ImportID.String() {
		t.Fatalf("opening receivable = %s", get.body)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.opening_receivables WHERE import_id = $1 AND kind = 'difference' AND open_paise = -50000`, d.ImportID); n != 1 {
		t.Fatalf("opening credits = %d, want 1", n)
	}
	waitForLine(t, w.f, w.owner.AccessToken, d.ImportID, "the log line of the chunk", inboxLogLine{CreatedCount: 2, FailedCount: 1, Status: "done"})
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM imports.inbox_rows WHERE import_id = $1 AND status = 'open'`, d.ImportID); n != 1 {
		t.Fatalf("open inbox rows = %d, want 1 (C9's bill)", n)
	}

	// The same command id: the stored answer, nothing posted again.
	replay := w.send(t, false, d.ImportID, commandID, openingChunk()...)
	w.f.wantStatus(t, "replay", replay, http.StatusOK)
	if string(replay.body) != string(first.body) {
		t.Fatalf("replay = %s, want the first answer %s", replay.body, first.body)
	}
	if n := w.receivables(t); n != 2 {
		t.Fatalf("receivables after the replay = %d, want 2", n)
	}

	// A rerun under another import: the posted rows are already there, with their records.
	again := w.commit(t, uuid.New(), openingChunk()[:2]...)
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
	clash := w.commit(t, uuid.New(), drifted...)
	for i, r := range clash.Results {
		if r.State != bulkimport.StateToFix || len(r.Reasons) != 1 || r.Reasons[0].Code != bulkimport.CodeClashesWith || r.Reasons[0].RecordID != res.Results[i].ID {
			t.Fatalf("drifted row %d = %+v, want to fix, clashes_with naming %s", i, r, res.Results[i].ID)
		}
	}
	if n := w.receivables(t); n != 2 {
		t.Fatalf("receivables after the rerun and the drift = %d, want 2: nothing posted twice", n)
	}
}
