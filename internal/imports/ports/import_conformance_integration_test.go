//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog); the one-connection test bounds each step with a watchdog (within).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package ports_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The Import inbox follows the kinds' chunk events and holds no key of its own (design 2026-12-12
// §4.2.3): a held row is landed again by its owning module's own POST …/bulk/retry, and what that lands
// releases the rows waiting on it through imports.held_rows_released.v1, each module retrying its own.
// These tests run that path whole: the module routes, the outbox, the import log and the cascade.

// within runs step on the test goroutine under a watchdog: after d the rig's requests are cancelled (a
// request cancelled by its client cancels the server's context, and a handler blocked on a connection it
// cannot get returns), the step fails on its own, and the test reports what timed out.
func within(t *testing.T, d time.Duration, what string, r *hosttest.ConformanceRig, step func()) {
	t.Helper()
	if boundedStep(d, r, step) {
		t.Errorf("%s did not return in %s: it waits for a connection it cannot get", what, d)
	}
}

// boundedStep runs step, cancelling the rig's requests after d; it answers whether d passed first.
func boundedStep(d time.Duration, r *hosttest.ConformanceRig, step func()) (timedOut bool) {
	var fired atomic.Bool
	timer := time.AfterFunc(d, func() {
		fired.Store(true)
		r.CancelRequests()
	})
	defer timer.Stop()
	step()
	return fired.Load()
}

// inboxRows lists the inbox rows of kind in status.
func inboxRows(t *testing.T, f hosttest.HTTPFixture, token, kind, status string) []importsports.InboxRowSummaryDto {
	t.Helper()
	r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox?kind="+kind+"&status="+status+"&page_size=100", token, nil)
	f.WantStatus(t, "list the inbox", r, http.StatusOK)
	return hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body).Items
}

// A held product fixed in the inbox is landed by Inventory's own retry route, and the batch waiting on
// it lands through the cascade; the log lines settle on what landed.
func TestImportInbox_RetryResubmitsToTheOwningModule(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	r.ProductsToBatches(t)
	if open := inboxRows(t, r.F, r.Owner.AccessToken, "batches", "open"); len(open) != 0 {
		t.Fatalf("open batch rows after the cascade = %+v, want none", open)
	}
}

// The Import inbox's retry lands a customer through CRM's own route and the cascade runs on across
// modules: customers -> accounts -> receivables (CRM -> Orders), and, within a module, a product -> its
// batches and a supplier -> its payables.
func TestImportInbox_CascadeCrossesModules(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	r.CustomersToReceivables(t)
	r.SuppliersToPayables(t)
	for _, kind := range []string{"customers", "customer_accounts", "opening_receivables", "suppliers", "opening_payables"} {
		if open := inboxRows(t, r.F, r.Owner.AccessToken, kind, "open"); len(open) != 0 {
			t.Fatalf("open %s rows after the cascade = %+v, want none", kind, open)
		}
	}
}

// failInboxOnce is an inbox whose first AddMany fails as a crash between the claims and the holds would,
// the transaction rolling back; the event is delivered again.
type failInboxOnce struct {
	importsinbox.Repository
	failed atomic.Bool
}

var errInjectedCrash = errors.New("injected crash while adding held rows")

func (f *failInboxOnce) AddMany(ctx context.Context, rows ...*importsinbox.Row) (int, error) {
	if f.failed.CompareAndSwap(false, true) {
		return 0, errInjectedCrash
	}
	return f.Repository.AddMany(ctx, rows...)
}

// Every held row reaches the inbox even when the apply of its chunk event crashes once: the event is
// delivered again, the chunk applied whole, no row lost and none twice (crash window W2).
func TestImportInbox_EveryHeldRowArrives(t *testing.T) {
	t.Parallel()
	var flaky *failInboxOnce
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{WrapInbox: func(in importsinbox.Repository) importsinbox.Repository {
		flaky = &failInboxOnce{Repository: in}
		return flaky
	}})
	rows := []inventorycommand.ImportProductRow{{Key: "P1", Name: "NEMOCIN 250"}}
	want := []string{"P7", "P8", "P9"}
	for _, k := range want {
		rows = append(rows, inventorycommand.ImportProductRow{Key: k, Name: ""})
	}
	got := hosttest.CatalogClient{F: r.F, Owner: r.Owner}.Products(t, uuid.New(), rows...)
	hosttest.WantCatalogStates(t, "products", got, bulkimport.StateIncomplete, bulkimport.StateToFix, bulkimport.StateToFix, bulkimport.StateToFix)
	for _, k := range want {
		hosttest.OpenInboxRow(t, r.F, r.Owner.AccessToken, "products", k)
	}
	if !flaky.failed.Load() {
		t.Fatal("the injected crash never happened: the proof did not exercise a redelivery")
	}
	perKey := map[string]int{}
	for _, row := range inboxRows(t, r.F, r.Owner.AccessToken, "products", "open") {
		perKey[row.SourceKey]++
	}
	for _, k := range want {
		if perKey[k] != 1 {
			t.Fatalf("open rows per key = %v, want each held key once", perKey)
		}
	}
}

// A release delivered again lands nothing twice: the batch the cascade landed keeps its one opening
// movement and its stock, and the log line and the inbox row stay as they were.
func TestImportInbox_RedeliveredReleaseLandsNothingTwice(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
	impB := r.ProductsToBatches(t)
	resolved := inboxRows(t, r.F, r.Owner.AccessToken, "batches", "resolved")
	if len(resolved) != 1 || resolved[0].RecordID == "" {
		t.Fatalf("resolved batch rows = %+v, want B1 with its record", resolved)
	}
	batchID := resolved[0].RecordID
	c := hosttest.CatalogClient{F: r.F, Owner: r.Owner}
	token := r.Owner.AccessToken
	b := r.F.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, token, nil)
	r.F.WantStatus(t, "GET batch", b, http.StatusOK)
	productID := hosttest.DecodeInto[struct {
		ProductID string `json:"product_id"`
	}](t, b.Body).ProductID
	// the product's whole stock: its batches and its ledger, whichever batch carries them
	stockOf := func() (batches, movements int, onHand int64) {
		lb := r.F.Do(t, http.MethodGet, "/api/v1/inventory/products/"+productID+"/batches", token, nil)
		r.F.WantStatus(t, "list batches", lb, http.StatusOK)
		for _, it := range hosttest.DecodeInto[struct {
			Items []struct {
				QuantityOnHand int64 `json:"quantity_on_hand"`
			} `json:"items"`
		}](t, lb.Body).Items {
			batches++
			onHand += it.QuantityOnHand
		}
		lm := r.F.Do(t, http.MethodGet, "/api/v1/inventory/products/"+productID+"/movements", token, nil)
		r.F.WantStatus(t, "list movements", lm, http.StatusOK)
		movements = len(hosttest.DecodeInto[struct {
			Items []json.RawMessage `json:"items"`
		}](t, lm.Body).Items)
		return batches, movements, onHand
	}
	if nb, nm, stock := stockOf(); nb != 1 || nm != 1 || stock != 10 {
		t.Fatalf("before: %d batches, %d movements, %d on hand for the product, want 1, 1 and 10", nb, nm, stock)
	}
	lineOf := func() hosttest.InboxLogLine {
		res := r.F.Do(t, http.MethodGet, "/api/v1/imports/"+impB.String(), token, nil)
		r.F.WantStatus(t, "GET import", res, http.StatusOK)
		return hosttest.DecodeInto[hosttest.InboxLogLine](t, res.Body)
	}
	lineBefore := lineOf()
	if lineBefore.CreatedCount != 1 {
		t.Fatalf("batches line before the redelivery = %+v, want created 1", lineBefore)
	}
	releases := r.ReleasedOf("batches")
	if len(releases) == 0 {
		t.Fatal("no release of batch rows was seen: the cascade did not run through the event")
	}
	for range 2 {
		for _, e := range releases {
			ctx := tenancy.WithID(t.Context(), tenancy.ID(e.TenantIDClaim.String()))
			if err := r.Inventory.Handle(ctx, &e); err != nil {
				t.Fatalf("redelivered release: %v", err)
			}
		}
	}
	// the outbox drains in order: once a chunk sent after the redelivery shows on its log line, every event the
	// redelivery emitted was handled before it
	marker := uuid.New()
	hosttest.WantCatalogStates(t, "marker", c.Products(t, marker, inventorycommand.ImportProductRow{Key: "PM", Name: "MARKER 10"}), bulkimport.StateIncomplete)
	r.WaitCreated(t, "the marker chunk's log line", marker, 1)
	if nb, nm, stock := stockOf(); nb != 1 || nm != 1 || stock != 10 {
		t.Fatalf("after: %d batches, %d movements, %d on hand for the product, want 1, 1 and 10", nb, nm, stock)
	}
	after := inboxRows(t, r.F, token, "batches", "resolved")
	if len(after) != 1 || after[0].Version != resolved[0].Version || after[0].RecordID != batchID {
		t.Fatalf("batch rows after = %+v, want B1 untouched at %+v", after, resolved[0])
	}
	if got := lineOf(); got != lineBefore {
		t.Fatalf("batches line after the redelivery = %+v, want it as the cascade left it, %+v", got, lineBefore)
	}
}

// No chunk opens a second connection: the importing modules and the import log run on a pool of one
// connection, so a chunk, a retry and a cascade that asked for a second connection while holding the
// first would never return.
func TestImports_NoChunkOpensASecondConnection(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{OneConnection: true})
	within(t, 90*time.Second, "the catalogue chunks and their cascade", r, func() { r.ProductsToBatches(t) })
	within(t, 90*time.Second, "the customers chunks and their cascade", r, func() { r.CustomersToReceivables(t) })
	within(t, 90*time.Second, "the suppliers chunks and their cascade", r, func() { r.SuppliersToPayables(t) })
	if n := r.ImportPool.Config().MaxConns; n != 1 {
		t.Fatalf("the importing pool holds %d connections, want 1", n)
	}
}

// outcome is one concurrent commit's answer.
type outcome struct {
	status int
	state  bulkimport.State
	id     string
	body   string
	// clash is the record a to_fix answer says it clashes with.
	clash string
	err   error
}

// commitConcurrently sends n copies of one chunk at once, each under an import and a command id of its
// own, and answers each outcome; no assertion runs off the test goroutine.
func commitConcurrently(ctx context.Context, f hosttest.HTTPFixture, token, path string, n int, body func(imp uuid.UUID) any) []outcome {
	out := make([]outcome, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := f.TryDo(ctx, http.MethodPost, path, token, body(uuid.New()),
				map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.33"})
			if err != nil {
				out[i].err = err
				return
			}
			out[i].status, out[i].body = res.Status, string(res.Body)
			if res.Status != http.StatusOK {
				out[i].state = bulkimport.State(strings.TrimSpace(string(res.Body)))
				return
			}
			var ans hosttest.LandedAnswer
			if err := json.Unmarshal(res.Body, &ans); err != nil || len(ans.Results) != 1 {
				out[i].err = errors.New("a commit of one row answered " + string(res.Body))
				return
			}
			out[i].state, out[i].id = ans.Results[0].State, ans.Results[0].ID
			for _, rs := range ans.Results[0].Reasons {
				if rs.Code == "clashes_with" {
					out[i].clash = rs.RecordID
				}
			}
		}()
	}
	wg.Wait()
	return out
}

// wantLandedOnce asserts that of the concurrent commits of one key exactly one created the record, the
// others answered already_there with its id or 409 import_conflict (the loser met the winner mid-chunk),
// and a later commit answers already_there with that same record.
func wantLandedOnce(t *testing.T, got []outcome, again func() bulkimport.Landed) {
	t.Helper()
	var created, there, conflict, clash int
	var id string
	for _, o := range got {
		switch {
		case o.err != nil:
			t.Fatalf("a commit failed: %v", o.err)
		case o.status == http.StatusOK && o.state == bulkimport.StateCreated:
			created++
			id = o.id
		case o.status == http.StatusOK && o.state == bulkimport.StateAlreadyThere:
			there++
		case o.status == http.StatusOK && o.state == bulkimport.StateToFix && o.clash != "":
			clash++ // the winner's record was visible: the loser is told what it clashes with
		case o.status == http.StatusConflict && strings.Contains(string(o.state), "import_conflict"):
			conflict++
		default:
			t.Fatalf("a commit answered %d %q: %s", o.status, o.state, o.body)
		}
	}
	if created != 1 || created+there+conflict+clash != len(got) {
		t.Fatalf("outcomes %+v: want exactly one created, the rest already_there, clashing with the record or import_conflict", got)
	}
	for _, o := range got {
		if o.clash != "" && o.clash != id {
			t.Fatalf("a commit clashed with %s, want the created record %s", o.clash, id)
		}
	}
	if l := again(); l.State != bulkimport.StateAlreadyThere || l.ID != id {
		t.Fatalf("a later commit = %+v, want already_there with record %s", l, id)
	}
}

// Concurrent commits of one supplier key land it once.
func TestImports_ConcurrentCommitsOfOneKeyLandOnce(t *testing.T) {
	t.Parallel()
	t.Run("suppliers", func(t *testing.T) { // arch-test:serial — each starts its own Postgres and log router
		r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
		row := purchasecommand.ImportSupplierRow{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: hosttest.BulkDrugLicence}
		body := func(imp uuid.UUID) any {
			return bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{ImportID: imp, FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{row}}
		}
		wantLandedOnce(t, commitConcurrently(t.Context(), r.F, r.Owner.AccessToken, hosttest.SuppliersBulkURL, 2, body), func() bulkimport.Landed {
			return r.Post(t, hosttest.SuppliersBulkURL, body(uuid.New()))[0]
		})
	})
	t.Run("opening_payables", func(t *testing.T) { // arch-test:serial — each starts its own Postgres and log router
		r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{})
		const path = "/api/v1/purchase/opening-payables/bulk"
		sup := r.Post(t, hosttest.SuppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
			ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
				{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: hosttest.BulkDrugLicence}}})
		hosttest.WantCatalogStates(t, "supplier", sup, bulkimport.StateCreated)
		row := purchasecommand.ImportOpeningPayableRow{Key: "S1|BILL-1", PartyKey: "S1", BillNumber: "BILL-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}
		body := func(imp uuid.UUID) any {
			return bulkimport.LandingRequest[purchasecommand.ImportOpeningPayableRow]{ImportID: imp, FileName: "b.xlsx", LastChunk: true, Rows: []purchasecommand.ImportOpeningPayableRow{row}}
		}
		got := commitConcurrently(t.Context(), r.F, r.Owner.AccessToken, path, 3, body)
		wantLandedOnce(t, got, func() bulkimport.Landed {
			return r.Post(t, path, body(uuid.New()))[0]
		})
		// a loser that was told it clashes was held; the winner's claim resolves that row whichever came first
		var clashes int
		for _, o := range got {
			if o.clash != "" {
				clashes++
			}
		}
		hosttest.WaitFor(t, "no open payable row is left", func() bool {
			return len(inboxRows(t, r.F, r.Owner.AccessToken, "opening_payables", "open")) == 0 &&
				len(inboxRows(t, r.F, r.Owner.AccessToken, "opening_payables", "resolved")) >= clashes
		})
	})
}

// The watchdog releases a step that waits for a connection: with the importing pool's only connection held
// by the test, a chunk's request blocks, and the step fails within the bound instead of hanging.
func TestWithin_ReleasesAStepBlockedOnTheConnection(t *testing.T) {
	t.Parallel()
	r := hosttest.NewConformanceRig(t, hosttest.ConformanceOpts{OneConnection: true})
	held, err := r.ImportPool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("hold the connection: %v", err)
	}
	defer held.Release()
	var reqErr error
	var resp hosttest.HttpResp
	start := time.Now()
	timedOut := boundedStep(3*time.Second, r, func() {
		resp, reqErr = r.F.TryDo(t.Context(), http.MethodPost, "/api/v1/inventory/products/bulk", r.Owner.AccessToken,
			bulkimport.LandingRequest[inventorycommand.ImportProductRow]{ImportID: uuid.New(), FileName: "p.xlsx", LastChunk: true,
				Rows: []inventorycommand.ImportProductRow{{Key: "P1", Name: "NEMOCIN 250"}}},
			map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.34"})
	})
	if !timedOut || reqErr == nil {
		t.Fatalf("timedOut = %v, request error = %v, answer %d %s: want the blocked request cancelled by the watchdog", timedOut, reqErr, resp.Status, resp.Body)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the blocked step took %s to fail, want about the 3s bound", took)
	}
}
