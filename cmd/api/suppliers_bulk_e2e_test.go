//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the forwarder stops with the test.
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox forwarder on the real clock.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The supplier import (workbook importer Task 6) through the real public chain (body limit,
// idempotency) and Postgres: POST /api/v1/purchase/suppliers/bulk, the import log read by
// GET /api/v1/imports/{id}, and the Import inbox's open rows.

const (
	bulkGSTIN27      = "27AAACM1234C1Z5"
	bulkTakenGSTIN   = "27AAACT1234C1Z5"
	bulkDrugLicence  = "MH-W-20B-54321"
	bulkMfgLicence   = "ML/MH/1"
	suppliersBulkURL = "/api/v1/purchase/suppliers/bulk"
)

// newSuppliersWorld is a fresh company behind the public chain with Purchase and the imports module
// wired as cmd/api wires them, its owner the importing caller.
func newSuppliersWorld(t *testing.T) (e2eFixture, registeredTenant) {
	t.Helper()
	pool := startWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	wiring, err := wireIdentity(newHostDeps(pool, newTestHybridCache(t), nil, time.Now), cfg)
	if err != nil {
		t.Fatalf("wireIdentity: %v", err)
	}
	mw, err := buildPublicChain(cfg, silentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	imports := wireImports(depsOf(pool, time.Now))
	srv := httptest.NewServer(mw(newServer(silentLogger(), wiring.App, wirePlatform(depsOf(pool, time.Now)), wireInventory(depsOf(pool, nil)), crmapp.Application{},
		wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		withPurchase(wirePurchase(depsOf(pool, time.Now))),
		withImports(imports), withBulkImports(wiring.BulkImport))))
	t.Cleanup(srv.Close)
	f := e2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, app: wiring.App, persons: wiring.Persons, stamps: wiring.StampCache}
	return f, f.registerAndLogin(t, "supbulk")
}

// landedAnswer is a bulk route's 200 answer (every per-row kind).
type landedAnswer struct {
	ImportID uuid.UUID           `json:"import_id"`
	Results  []bulkimport.Landed `json:"results"`
}

func sendSuppliers(t *testing.T, f e2eFixture, token string, req bulkimport.LandingRequest[command.ImportSupplierRow]) landedAnswer {
	t.Helper()
	r := f.doWithHeaders(t, http.MethodPost, suppliersBulkURL, token, req,
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.20"})
	f.wantStatus(t, suppliersBulkURL, r, http.StatusOK)
	out := decodeInto[landedAnswer](t, r.body)
	if len(out.Results) != len(req.Rows) {
		t.Fatalf("results = %d, want %d: %s", len(out.Results), len(req.Rows), r.body)
	}
	return out
}

// landedStates is the rows' states, in order (every bulk e2e: suppliers, catalogue, customers).
func landedStates(rows []bulkimport.Landed) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(rows))
	for _, l := range rows {
		out = append(out, l.State)
	}
	return out
}

func supplierCount(t *testing.T, f e2eFixture, token string) int {
	t.Helper()
	r := f.do(t, http.MethodGet, "/api/v1/purchase/suppliers?page_size=100", token, nil)
	f.wantStatus(t, "GET /purchase/suppliers", r, http.StatusOK)
	return len(decodeInto[struct {
		Items []map[string]any `json:"items"`
	}](t, r.body).Items)
}

func TestE2E_SuppliersBulk_DryRunThenCommitThenRerun(t *testing.T) {
	t.Parallel()
	f, owner := newSuppliersWorld(t)
	runImportLog(t, f)
	token := owner.AccessToken
	taken := f.do(t, http.MethodPost, "/api/v1/purchase/suppliers", token, map[string]any{"name": "Taken Co", "kind": "packing", "gstin": bulkTakenGSTIN})
	f.wantStatus(t, "the supplier holding the GSTIN", taken, http.StatusCreated)
	takenID := decodeInto[struct {
		ID string `json:"id"`
	}](t, taken.body).ID

	rows := []command.ImportSupplierRow{
		{Key: "S1", Name: "Medisun Labs", Kind: "Manufacturer", GSTIN: bulkGSTIN27, DrugLicence: bulkDrugLicence, MfgLicence: bulkMfgLicence},
		{Key: "S2", Name: "Aster Pharma", Kind: "Manufacturer", State: "27"},
		{Key: "S3", Name: "Clash Co", GSTIN: bulkTakenGSTIN},
		{Key: "S4", Name: "Bad GSTIN", GSTIN: "27ABCDE", State: "Maharashtra", DrugLicence: bulkDrugLicence},
		{Key: "S5", Name: "Nowhere", State: "Atlantis"}, // a wrong state is held; a missing one lands incomplete
	}
	want := []bulkimport.State{"created", "incomplete", "to_fix", "created", "to_fix"}

	// 1. A dry run without an import id: Go mints it, and nothing is written.
	dry := sendSuppliers(t, f, token, bulkimport.LandingRequest[command.ImportSupplierRow]{DryRun: true, FileName: "suppliers.xlsx", LastChunk: true, Rows: rows})
	if dry.ImportID == uuid.Nil {
		t.Fatal("a dry run without an import id answers none")
	}
	if got := landedStates(dry.Results); !slices.Equal(got, want) {
		t.Fatalf("dry run states = %v, want %v", got, want)
	}
	if n := supplierCount(t, f, token); n != 1 {
		t.Fatalf("after the dry run: %d suppliers, want 1 (nothing written)", n)
	}
	if claimed, held := ledgerRows(t, f, owner, rows); claimed != 0 || held != 0 {
		t.Fatalf("after the dry run: %d claimed keys, %d open inbox rows; want none", claimed, held)
	}

	// 2. The commit with that id writes the created rows; the log counts 3 created, 2 failed.
	res := sendSuppliers(t, f, token, bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: dry.ImportID, FileName: "suppliers.xlsx", LastChunk: true, Rows: rows})
	if got := landedStates(res.Results); !slices.Equal(got, want) {
		t.Fatalf("commit states = %v, want %v", got, want)
	}
	if c := res.Results[2].Reasons[0]; c.Code != "clashes_with" || c.Field != "gstin" || c.RecordID != takenID {
		t.Fatalf("S3 reason = %+v, want clashes_with gstin %s", c, takenID)
	}
	if n := supplierCount(t, f, token); n != 4 {
		t.Fatalf("after the commit: %d suppliers, want 4", n)
	}
	waitForClaims(t, f, owner, rows, 3, 2) // the chunk event's claims and holds reach the read models asynchronously
	type importLine struct {
		CreatedCount int    `json:"created_count"`
		FailedCount  int    `json:"failed_count"`
		Kind         string `json:"kind"`
		Status       string `json:"status"`
	}
	var line importLine
	waitFor(t, "the chunk is on the import log", func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/"+dry.ImportID.String(), token, nil)
		if r.status != http.StatusOK {
			return false
		}
		line = decodeInto[importLine](t, r.body)
		return line.CreatedCount == 3
	})
	if line.FailedCount != 2 || line.Kind != "suppliers" {
		t.Fatalf("log line = %+v, want 3 created, 2 failed, suppliers", line)
	}

	// 3. A new run lands nothing twice: every landed row is already there, and each to-fix row has
	// one open inbox row.
	rerunID := uuid.New()
	rerun := sendSuppliers(t, f, token, bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: rerunID, FileName: "suppliers.xlsx", LastChunk: true, Rows: rows})
	if got := landedStates(rerun.Results); !slices.Equal(got, []bulkimport.State{"already_there", "already_there", "to_fix", "already_there", "to_fix"}) {
		t.Fatalf("rerun states = %v", got)
	}
	for _, i := range []int{0, 1, 3} {
		if rerun.Results[i].ID != res.Results[i].ID {
			t.Fatalf("rerun row %d names %s, want the record the first run created, %s", i, rerun.Results[i].ID, res.Results[i].ID)
		}
	}
	if n := supplierCount(t, f, token); n != 4 {
		t.Fatalf("after the rerun: %d suppliers, want 4", n)
	}
	// The rerun's holds reach the inbox through its chunk event; the log line of ITS import shows the chunk was
	// applied (the inbox and the log are written in one transaction), and only then are the open rows read.
	waitFor(t, "the rerun's chunk is on the import log", func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/"+rerunID.String(), token, nil)
		// the rerun holds no row new to the inbox (its twins are open already): the log never counts more
		// failures than the inbox holds (P-1)
		if r.status != http.StatusOK {
			return false
		}
		l := decodeInto[importLine](t, r.body)
		return l.Status == "done" && l.FailedCount == 0
	})
	waitForClaims(t, f, owner, rows, 3, 2)
	open := openInboxRows(t, f, owner, rows)
	perKey := map[string]int{}
	for _, row := range open {
		perKey[row.SourceKey()]++
	}
	if len(open) != 2 || perKey["S3"] != 1 || perKey["S5"] != 1 {
		t.Fatalf("open inbox rows per key = %v, want S3 and S5 once each", perKey)
	}
	for _, row := range open { // the open twin was refreshed by the rerun (its import the last to hold it), not held again
		if row.LastImportID() != rerunID.String() {
			t.Fatalf("open row %s is last held by import %s, want the rerun's %s", row.SourceKey(), row.LastImportID(), rerunID)
		}
	}
}

// openInboxRows is the Import inbox's open rows under the rows' keys.
func openInboxRows(t *testing.T, f e2eFixture, owner registeredTenant, rows []command.ImportSupplierRow) []*importsinbox.Row {
	t.Helper()
	open, err := importsadapters.NewInboxRepository(f.Pool, pg.NewTransactor(f.Pool)).
		ListOpenByKeys(t.Context(), tenant.ID(owner.TenantID), string(bulkimport.KindSuppliers), sourceKeys(rows))
	if err != nil {
		t.Fatalf("open inbox rows: %v", err)
	}
	return open
}

// ledgerRows counts the rows' keys the Import module's claimed-key read model holds and their open inbox rows
// (the record is its own claim; the chunk's event feeds both).
func ledgerRows(t *testing.T, f e2eFixture, owner registeredTenant, rows []command.ImportSupplierRow) (claimed, held int) {
	t.Helper()
	keys, err := importsadapters.NewClaimedKeys(f.Pool, pg.NewTransactor(f.Pool)).
		ListByKeys(t.Context(), tenant.ID(owner.TenantID), bulkimport.KindSuppliers, sourceKeys(rows))
	if err != nil {
		t.Fatalf("claimed keys: %v", err)
	}
	return len(keys), len(openInboxRows(t, f, owner, rows))
}

// waitForClaims waits, bounded, until the read models hold exactly claimed keys and held open rows for rows.
func waitForClaims(t *testing.T, f e2eFixture, owner registeredTenant, rows []command.ImportSupplierRow, claimed, held int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%d claimed keys and %d open inbox rows", claimed, held), func() bool {
		gotClaimed, gotHeld := ledgerRows(t, f, owner, rows)
		return gotClaimed == claimed && gotHeld == held
	})
}

func sourceKeys(rows []command.ImportSupplierRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Key)
	}
	return out
}

// The route is gated by purchase.suppliers.import, which only the admin tier holds.
func TestE2E_SuppliersBulk_BelowAdminTier(t *testing.T) {
	t.Parallel()
	f, owner := newSuppliersWorld(t)
	mgr := f.createMember(t, owner, "supmgr")
	f.assignRole(t, owner.AccessToken, mgr.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	tok := f.loginToken(t, mgr.email, mgr.password)
	r := f.doWithHeaders(t, http.MethodPost, suppliersBulkURL, tok,
		bulkimport.LandingRequest[command.ImportSupplierRow]{DryRun: true, FileName: "suppliers.xlsx", Rows: []command.ImportSupplierRow{{Key: "S1", Name: "Medisun Labs", State: "27"}}},
		map[string]string{"X-Forwarded-For": "198.51.100.21"})
	if r.status != http.StatusForbidden {
		t.Fatalf("sales manager: %d %s, want 403", r.status, r.body)
	}
}

// A commit is a command: without X-Command-Id it is 400 command_id_required naming the header,
// and nothing is written; a dry run needs none.
func TestE2E_SuppliersBulk_CommitWithoutCommandIDIsRefused(t *testing.T) {
	t.Parallel()
	f, owner := newSuppliersWorld(t)
	rows := []command.ImportSupplierRow{{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: bulkDrugLicence}}
	send := func(dryRun bool) httpResp {
		return f.doWithHeaders(t, http.MethodPost, suppliersBulkURL, owner.AccessToken,
			bulkimport.LandingRequest[command.ImportSupplierRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "suppliers.xlsx", Rows: rows},
			map[string]string{"X-Forwarded-For": "198.51.100.22"})
	}
	r := send(false)
	f.wantStatus(t, "commit without X-Command-Id", r, http.StatusBadRequest)
	if e := decodeError(t, r.body); e.Error != bulkimport.ErrCodeCommandIDRequired || len(e.Errors["X-Command-Id"]) != 1 || e.Errors["X-Command-Id"][0] != "required" {
		t.Fatalf("400 = %s, want command_id_required naming X-Command-Id", r.body)
	}
	if n := supplierCount(t, f, owner.AccessToken); n != 0 {
		t.Fatalf("a commit without a command id wrote %d suppliers", n)
	}
	f.wantStatus(t, "dry run without X-Command-Id", send(true), http.StatusOK)
}

// A committed chunk whose rows hold U+0000 (no Postgres text or jsonb value can) answers 200 with
// per-row reasons, and the inbox holds each row without the NUL: a key holding one is held with no
// key, its payload keeping the rest. Never a 500.
func TestE2E_SuppliersBulk_RowsHoldingNULAreHeld(t *testing.T) {
	t.Parallel()
	f, owner := newSuppliersWorld(t)
	runImportLog(t, f)
	importID := uuid.New()
	rows := []command.ImportSupplierRow{
		{Key: "S\x001", Name: "Key Co", State: "27", DrugLicence: bulkDrugLicence},
		{Key: "N1", Name: "Nul\x00Co", State: "27", DrugLicence: bulkDrugLicence},
		{Key: "N2", Name: "Phone Co", State: "27", DrugLicence: bulkDrugLicence, Phone: "98\x0001"},
	}
	res := sendSuppliers(t, f, owner.AccessToken, bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: importID, FileName: "suppliers.xlsx", LastChunk: true, Rows: rows})
	if got := landedStates(res.Results); !slices.Equal(got, []bulkimport.State{"to_fix", "to_fix", "created"}) {
		t.Fatalf("states = %v, want to_fix, to_fix, created", got)
	}
	if r := res.Results[0].Reasons; len(r) != 1 || r[0].Code != "invalid_characters" || r[0].Field != "source_key" {
		t.Fatalf("row 0 reasons = %+v, want invalid_characters on source_key", r)
	}
	if r := res.Results[1].Reasons; len(r) != 1 || r[0].Code != "invalid_characters" || r[0].Field != "name" {
		t.Fatalf("row 1 reasons = %+v, want invalid_characters on name", r)
	}
	var held []*importsinbox.Row
	waitFor(t, "the two to-fix rows are held in the inbox", func() bool { // the chunk event feeds the inbox asynchronously
		var err error
		held, err = importsadapters.NewInboxRepository(f.Pool, pg.NewTransactor(f.Pool)).
			ListByFilter(t.Context(), tenant.ID(owner.TenantID), importsinbox.Filter{ImportID: importID.String(), Status: importsinbox.StatusOpen}, pagination.Cursor{}, 10)
		if err != nil {
			t.Fatalf("held rows: %v", err)
		}
		return len(held) == 2
	})
	keys := map[string]map[string]string{}
	for _, row := range held {
		var p map[string]string
		if err := json.Unmarshal(row.Payload(), &p); err != nil {
			t.Fatalf("held payload: %v", err)
		}
		keys[row.SourceKey()] = p
	}
	if len(held) != 2 || keys[""]["source_key"] != "S1" || keys["N1"]["name"] != "NulCo" {
		t.Fatalf("held rows = %v, want the keyless S1 row and N1, without NUL", keys)
	}
}
