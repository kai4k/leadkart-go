//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; the import log's router stops with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.
//
// arch-test:http-justified — the http.Client is the CLI's own (client.New), pointed at the fixture's
// httptest.NewServer over the real public chain (newHTTPChainFixtureOf); only its password sign-in is
// answered in-process (operatorSignIn), every other request crosses the full middleware chain.

package host_test

import (
	"context"
	"encoding/json"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// The workbook importer end to end (workbook importer plan 2026-12-09, Task 17): the CLI's own reader,
// run and client land a synthetic v1 workbook in a fresh company through the real API, as a LeadKart
// operator inside an impersonation session of the company, twice; then the company's admin reads what
// it left to do and fixes a row in the Import inbox.

// books are the company's stock and balances, read off the ledgers.
type books = stddb.WorkbookBooksRow

func booksOf(t *testing.T, pool *pgxpool.Pool, tenantID string) books {
	t.Helper()
	r := hosttest.OwnerRead(t, pool, func(ctx context.Context, q *stddb.Queries) (stddb.WorkbookBooksRow, error) {
		return q.WorkbookBooks(ctx, tenantID)
	})
	return r
}

// wantProblem checks a problem row's answer against what the generator says Go gives it.
func wantProblem(t *testing.T, p workbooktest.ProblemRow, l bulkimport.Landed) {
	t.Helper()
	if string(l.State) != p.State {
		t.Errorf("%s %s: state %s, want %s (%+v)", p.Sheet, p.SourceKey, l.State, p.State, l)
		return
	}
	switch {
	case l.State == bulkimport.StateToFix:
		if !slices.ContainsFunc(l.Reasons, func(r bulkimport.Reason) bool { return r.Code == p.Code && r.Field == p.Field }) {
			t.Errorf("%s %s: reasons %+v, want %s on %q", p.Sheet, p.SourceKey, l.Reasons, p.Code, p.Field)
		}
	case p.Code != "":
		if !slices.ContainsFunc(l.Notes, func(n completeness.Note) bool { return n.Code == p.Code && n.Field == p.Field }) {
			t.Errorf("%s %s: notes %+v, want %s on %s", p.Sheet, p.SourceKey, l.Notes, p.Code, p.Field)
		}
	default:
		if !slices.Contains(completeness.Fields(l.MissingFields), p.Field) {
			t.Errorf("%s %s: missing %v, want %s", p.Sheet, p.SourceKey, completeness.Fields(l.MissingFields), p.Field)
		}
	}
}

// openInbox is the company's open Import inbox rows, every page, by kind and source key.
func openInbox(t *testing.T, f hosttest.HTTPFixture, token string) map[string]importsports.InboxRowSummaryDto {
	t.Helper()
	out := map[string]importsports.InboxRowSummaryDto{}
	for cursor := ""; ; {
		r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox?page_size=100&cursor="+url.QueryEscape(cursor), token, nil)
		f.WantStatus(t, "list the inbox", r, http.StatusOK)
		page := hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body)
		for _, it := range page.Items {
			k := it.Kind + " " + it.SourceKey
			if _, twice := out[k]; twice {
				t.Fatalf("the inbox holds %s twice", k)
			}
			out[k] = it
		}
		if !page.HasMore {
			return out
		}
		cursor = page.NextCursor
	}
}

func dataCompleteness(t *testing.T, f hosttest.HTTPFixture, token string) homeports.DataCompletenessDto {
	t.Helper()
	r := f.Do(t, http.MethodGet, "/api/v1/data-completeness", token, nil)
	f.WantStatus(t, "GET /data-completeness", r, http.StatusOK)
	return hosttest.DecodeInto[homeports.DataCompletenessDto](t, r.Body)
}

func toFixOf(d homeports.DataCompletenessDto) map[string]int64 {
	out := map[string]int64{}
	for _, k := range d.ToFix {
		out[k.Kind] = k.Rows
	}
	return out
}

// openingReceivables are the receivables list's opening bills, every page, by opening receivable id.
func openingReceivables(t *testing.T, f hosttest.HTTPFixture, token string) map[string]ordersports.ReceivableDto {
	t.Helper()
	out := map[string]ordersports.ReceivableDto{}
	for cursor := ""; ; {
		r := f.Do(t, http.MethodGet, "/api/v1/orders/receivables?page_size=100&cursor="+url.QueryEscape(cursor), token, nil)
		f.WantStatus(t, "list receivables", r, http.StatusOK)
		page := hosttest.DecodeInto[ordersports.ListReceivablesResponse](t, r.Body)
		for _, it := range page.Items {
			if it.OpeningReceivableID != nil {
				out[*it.OpeningReceivableID] = it
			}
		}
		if !page.HasMore {
			return out
		}
		cursor = page.NextCursor
	}
}

// wantFirstRun is what a fresh company's run of the generator's workbook lands, per (sheet, kind). A new
// company starts with the statutory GST rates (0, 5, 18, 40%), so the products at 5 and 18% land created and
// the one at the removed 12% lands incomplete: its GST % is noted gst_rate_not_active and gst_rate is a gap.
// A customer lands as two kinds: the CRM customer, then its Orders account, which waits for a customer
// held to fix.
var wantFirstRun = map[string]hosttest.SheetCounts{
	hosttest.LineOf("Suppliers", "suppliers"):            {Created: 20, Incomplete: 1},            // S-NOSTATE lands without its state
	hosttest.LineOf("Products", "products"):              {Created: 61, Incomplete: 2, ToFix: 2},  // P-GST12 (12% is off the seeded slabs), P-NOHSN; P-NONAME, P-SKUCLASH
	hosttest.LineOf("Batches", "batches"):                {Created: 121, Incomplete: 3, ToFix: 1}, // B-FRACTION lands with no stock and the gap opening_stock; B-NONUMBER, B-NONUMBER2; B-WAITING
	hosttest.LineOf("Customers", "customers"):            {Created: 40, Incomplete: 2, ToFix: 1},  // C-PHONECLASH lands without the phone C0001 kept, C-NOOWNER without an owner (its owner mobile is no member's); C-NONAME
	hosttest.LineOf("Customers", "customer_accounts"):    {Created: 42, ToFix: 1},                 // C-NONAME's account waits for its customer
	hosttest.LineOf("Open bills", "opening_receivables"): {Created: 81, ToFix: 3},                 // OB-NOPARTY, the second OB-C0001-1, OB-C0001-1#2
	hosttest.LineOf("Open bills", "opening_payables"):    {Created: 40},
}

// A synthetic v1 workbook lands in a fresh company through the CLI's run: the dry run writes nothing
// and answers what the commit then lands; every row is in exactly one state; each problem row answers
// the state and reason the generator gave it; a second run answers every landed row already there and
// posts no stock or balance twice; Home's data completeness counts the product without an HSN, the
// company's missing GSTIN and the rows to fix; the Import inbox holds exactly those rows, and a retry of
// the product whose SKU clashed lands it and the batch that waited for it; the receivables list the
// customers' opening bills, aged by their due date.
func TestHTTP_WorkbookImport_FreshCompany(t *testing.T) {
	t.Parallel()
	f, company := hosttest.NewWorkbookWorld(t)
	hosttest.RunImportLog(t, f, hosttest.CompanyPolicyHandlers(f.Pool)...)
	// The worker seeds the new company's policy, the statutory GST rates included (0, 5, 18, 40%), and
	// Inventory learns it before the products land.
	inventory := inventoryadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	hosttest.WaitFor(t, "the seeded policy in Inventory's replica", func() bool {
		v, err := inventory.ReadPolicy(t.Context(), tenancy.ID(company.TenantID))
		return err == nil && v.Version == 1 && len(v.Policy.Tax.GSTRates) == 4
	})
	path := workbooktest.Write(t, workbooktest.Build(20261209, workbooktest.Size{
		Suppliers: 20, Products: 60, BatchesPerProduct: 2, Customers: 40, BillsPerParty: 2, Problems: true,
		Owners: workbooktest.Owners{Email: company.Email}, // the admin owns every customer: they land complete
	}))
	im := hosttest.NewImporter(t, f, company, path)
	admin := company.AccessToken

	dry, dryLanded := im.Run(t, true)
	if got := booksOf(t, f.Pool, company.TenantID); got != (books{}) {
		t.Fatalf("the dry run wrote %+v", got)
	}
	first, landed := im.Run(t, false)
	var kinds []string // one import (one log line) per run of each kind
	for _, s := range im.Book.Sheets {
		for _, k := range s.Sheet.Kinds {
			kinds = append(kinds, k.Kind)
		}
	}
	for _, s := range im.Book.Sheets {
		for _, k := range s.Sheet.Kinds {
			line := hosttest.LineOf(s.Sheet.Name, k.Kind)
			if first[line] != wantFirstRun[line] {
				t.Errorf("%s: %+v, want %+v", line, first[line], wantFirstRun[line])
			}
			if dry[line] != first[line] {
				t.Errorf("%s: the dry run answered %+v, the commit %+v", line, dry[line], first[line])
			}
			// No row is lost: every row the kind takes has exactly one answer, in one state.
			taken := 0
			for _, r := range s.Rows {
				if hosttest.Takes(k, r) {
					taken++
				}
			}
			answered := 0
			for _, ls := range landed[k.Kind] {
				answered += len(ls)
			}
			if first[line].Rows() != taken || answered < taken {
				t.Errorf("%s: %d rows taken, %d counted, %d answered", line, taken, first[line].Rows(), answered)
				continue
			}
			hosttest.WantForetold(t, line, dryLanded.AnswersOf(t, s, k), landed.AnswersOf(t, s, k))
		}
	}
	for _, p := range workbooktest.ProblemRows() {
		kind := problemKind(p)
		answers := landed[kind][p.SourceKey]
		if len(answers) == 0 {
			t.Fatalf("no answer for %s %s as %s", p.Sheet, p.SourceKey, kind)
		}
		wantProblem(t, p, answers[len(answers)-1]) // a repeated key: the later row is the problem
	}
	// The repeated bill names the row it repeats: the first row of its key on the Open bills sheet.
	dup := landed[string(bulkimport.KindOpeningReceivables)][workbooktest.KeyBillDuplicate]
	if i := slices.IndexFunc(dup[len(dup)-1].Reasons, func(r bulkimport.Reason) bool { return r.Code == bulkimport.CodeDuplicateInWorkbook }); i < 0 ||
		dup[len(dup)-1].Reasons[i].Ref == nil || *dup[len(dup)-1].Reasons[i].Ref != (bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: workbooktest.KeyBillDuplicate}) {
		t.Errorf("the repeated bill's reasons %+v, want duplicate_in_workbook naming opening_receivables %s", dup[len(dup)-1].Reasons, workbooktest.KeyBillDuplicate)
	}
	// A customer held to fix leaves its account waiting for it (the cascade's parent).
	noName := landed[string(bulkimport.KindCustomerAccounts)][workbooktest.KeyCustomerNoName]
	if len(noName) == 0 || noName[0].State != bulkimport.StateToFix ||
		!slices.ContainsFunc(noName[0].Reasons, func(r bulkimport.Reason) bool { return r.Code == bulkimport.CodeWaitingFor }) {
		t.Errorf("the unnamed customer's account = %+v, want to_fix waiting_for its customer", noName)
	}
	if t.Failed() {
		t.FailNow()
	}

	// The rows to fix the run answered, under the kind that judged each: what the Import inbox holds.
	var wantOpen []string
	for kind, rows := range landed {
		for key, ls := range rows {
			if slices.ContainsFunc(ls, func(l bulkimport.Landed) bool { return l.State == bulkimport.StateToFix }) {
				wantOpen = append(wantOpen, kind+" "+key)
			}
		}
	}
	for _, p := range workbooktest.ProblemRows() {
		if p.State == string(bulkimport.StateToFix) && !slices.Contains(wantOpen, problemKind(p)+" "+p.SourceKey) {
			t.Errorf("the generator's problem row %s %s is not among the rows to fix %v", p.Sheet, p.SourceKey, wantOpen)
		}
	}

	// What the commit posted, from the workbook's own rows.
	var want books
	batches := im.Sheet(t, "Batches")
	for _, a := range landed.AnswersOf(t, batches, batches.Sheet.Kinds[0]) {
		if a.L.State == bulkimport.StateCreated || a.L.State == bulkimport.StateIncomplete {
			want.Batches++
		}
		// A landed batch takes its whole opening stock in, an incomplete one too (a batch without its number
		// counts its stock, owner 2026-12-14); a fraction does not parse and takes none.
		if a.L.State == bulkimport.StateCreated || a.L.State == bulkimport.StateIncomplete {
			if n, _ := strconv.ParseInt(a.Row.Members["opening_stock"], 10, 64); n > 0 {
				want.Movements, want.OnHand = want.Movements+1, want.OnHand+n
			}
		}
	}
	bills := im.Sheet(t, "Open bills")
	receivableBills := landed.AnswersOf(t, bills, hosttest.KindOf(t, bills, string(bulkimport.KindOpeningReceivables)))
	for _, side := range []struct {
		kind  string
		count *int64
		paise *int64
	}{{string(bulkimport.KindOpeningReceivables), &want.Receivables, &want.ReceivablePaise}, {string(bulkimport.KindOpeningPayables), &want.Payables, &want.PayablePaise}} {
		for _, a := range landed.AnswersOf(t, bills, hosttest.KindOf(t, bills, side.kind)) {
			if a.L.State != bulkimport.StateCreated {
				continue
			}
			paise, ok := bulkimport.ParseRupees(a.Row.Members["open_amount"])
			if !ok {
				t.Fatalf("open amount %q", a.Row.Members["open_amount"])
			}
			*side.count, *side.paise = *side.count+1, *side.paise+paise
		}
	}
	landedKeys, held := 0, 0
	for _, c := range wantFirstRun {
		landedKeys, held = landedKeys+c.Created+c.Incomplete, held+c.ToFix
	}
	want.Claims, want.Suppliers, want.Products = int64(landedKeys), 21, 63
	accounts, customers := first[hosttest.LineOf("Customers", "customer_accounts")], first[hosttest.LineOf("Customers", "customers")]
	want.Customers, want.Leads = int64(accounts.Created+accounts.Incomplete), int64(customers.Created+customers.Incomplete)
	want.Held = int64(len(wantOpen))
	// The inbox follows the chunk events (design 2026-12-12 §4.2.3): its claims and held rows, and every
	// import's log line, are there once the projection has run.
	waitForImports(t, f, admin, kinds, 1)
	after := booksOf(t, f.Pool, company.TenantID)
	if after != want {
		t.Fatalf("the commit posted %+v, want %+v", after, want)
	}

	// A second run answers every landed row already there, with its record, and posts nothing.
	second, again := im.Run(t, false)
	waitForImports(t, f, admin, kinds, 2)
	for line, c := range wantFirstRun {
		if want := (hosttest.SheetCounts{AlreadyThere: c.Created + c.Incomplete, ToFix: c.ToFix}); second[line] != want {
			t.Errorf("second run, %s: %+v, want %+v", line, second[line], want)
		}
	}
	for kind, rows := range landed {
		for key, ls := range rows {
			for i, l := range ls {
				if l.State != bulkimport.StateCreated && l.State != bulkimport.StateIncomplete {
					continue
				}
				if a := again[kind][key]; len(a) <= i || a[i].State != bulkimport.StateAlreadyThere || a[i].ID != l.ID {
					t.Errorf("second run, %s %s: %+v, want already_there %s", kind, key, a, l.ID)
				}
			}
		}
	}
	if got := booksOf(t, f.Pool, company.TenantID); got != after {
		t.Fatalf("the second run changed the books: %+v, was %+v", got, after)
	}

	// The Import inbox holds each row to fix once, refreshed by the second run, not repeated.
	inbox := openInbox(t, f, admin)
	gotOpen := make([]string, 0, len(inbox))
	for k := range inbox {
		gotOpen = append(gotOpen, k)
	}
	slices.Sort(wantOpen)
	slices.Sort(gotOpen)
	if !slices.Equal(gotOpen, wantOpen) {
		t.Fatalf("open inbox rows %v, want %v", gotOpen, wantOpen)
	}
	if int64(len(gotOpen)) != after.Held {
		t.Errorf("the inbox holds %d rows, the books count %d", len(gotOpen), after.Held)
	}

	// Home's data completeness: the product without an HSN, the company's own GSTIN and the rows to fix.
	dc := dataCompleteness(t, f, admin)
	if !slices.ContainsFunc(dc.Fields, func(g homequery.FieldCompleteness) bool {
		return g.Kind == completeness.KindProduct && g.Field == "hsn_code" && g.Records == 1
	}) {
		t.Errorf("data completeness fields %+v, want hsn_code on 1 product", dc.Fields)
	}
	// The rows that only lacked data landed with their gaps counted (ADR 0081, 2026-12-14): the two numberless
	// batches are one product's, the stateless supplier is one supplier, the fractional opening stock one product's.
	for _, want := range []homequery.FieldCompleteness{
		{Kind: completeness.KindBatch, Field: "batch_number", Records: 1},
		{Kind: completeness.KindSupplier, Field: "state", Records: 1},
		{Kind: completeness.KindBatch, Field: "opening_stock", Records: 1},
	} {
		if !slices.ContainsFunc(dc.Fields, func(g homequery.FieldCompleteness) bool {
			return g.Kind == want.Kind && g.Field == want.Field && g.Records == want.Records
		}) {
			t.Errorf("data completeness fields %+v, want %s on %d %s", dc.Fields, want.Field, want.Records, want.Kind)
		}
	}
	if !slices.ContainsFunc(dc.Company.Missing, func(g completeness.Gap) bool { return g.Field == "gstin" }) {
		t.Errorf("company missing %+v, want gstin", dc.Company.Missing)
	}
	wantToFix := map[string]int64{}
	for _, k := range wantOpen {
		wantToFix[strings.Fields(k)[0]]++
	}
	if got := toFixOf(dc); !maps.Equal(got, wantToFix) {
		t.Errorf("data completeness to fix %v, want %v", got, wantToFix)
	}

	// An edit of the product whose SKU clashed, under a SKU of its own, changes its payload and lands
	// nothing: the row stays open with its batch still waiting (retrying it is the products module's
	// route, which the retry-cascade http covers).
	clash := inbox[string(bulkimport.KindProducts)+" "+workbooktest.KeyProductSKUClash]
	r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox/"+clash.ID, admin, nil)
	f.WantStatus(t, "read the clashing product", r, http.StatusOK)
	if row := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body); len(row.WaitingChildren) != 1 ||
		row.WaitingChildren[0].SourceKey != workbooktest.KeyBatchWaiting || row.WaitingChildren[0].Status != "open" {
		t.Fatalf("the clashing product's children = %+v, want %s waiting", row.WaitingChildren, workbooktest.KeyBatchWaiting)
	}
	var payload map[string]string
	if err := json.Unmarshal(clash.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	payload["sku"] = "SKU-P9002"
	r = f.Do(t, http.MethodPatch, "/api/v1/imports/inbox/"+clash.ID, admin, map[string]any{"version": clash.Version, "payload": payload})
	f.WantStatus(t, "edit the clashing product", r, http.StatusOK)
	edited := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body)
	if edited.Status != "open" || edited.Version != clash.Version+1 || len(edited.WaitingChildren) != 1 || edited.WaitingChildren[0].Status != "open" {
		t.Fatalf("edited = %s", r.Body)
	}
	if got := openInbox(t, f, admin); len(got) != len(wantOpen) {
		t.Errorf("open inbox rows after the edit = %d, want %d", len(got), len(wantOpen))
	}

	// The receivables list the customers' opening bills, each aged by its due date on the business day, whole: the
	// opening difference (an advance) is credit to apply and covers no bill until it is applied (plan 2 Task 11).
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
	dayBefore := expiry.BusinessDay(time.Now(), offset)
	listed := openingReceivables(t, f, admin)
	dayAfter := expiry.BusinessDay(time.Now(), offset)
	var owed, credit, applied int64
	for _, a := range receivableBills {
		l, r := a.L, a.Row
		if l.State != bulkimport.StateCreated {
			continue
		}
		if r.Members["entry"] != "Bill" {
			paise, _ := bulkimport.ParseRupees(r.Members["open_amount"])
			credit -= paise
			continue
		}
		owed++
		got, ok := listed[l.ID]
		if !ok {
			t.Errorf("opening bill %s is not in the receivables", r.Members["source_key"])
			continue
		}
		applied += got.AppliedInPaise
		due := r.Members["due_date"]
		dueOn, err := time.Parse(time.DateOnly, due)
		if err != nil {
			t.Fatalf("due date %q: %v", due, err)
		}
		open, _ := bulkimport.ParseRupees(r.Members["open_amount"])
		days := got.DaysPastDue
		if got.DueOn != due || got.Status != string(receivable.StatusOverdue) ||
			(days != receivable.DaysPastDue(dueOn, dayBefore) && days != receivable.DaysPastDue(dueOn, dayAfter)) ||
			got.Bucket != string(receivable.BucketOf(days)) || got.InvoiceNumber != r.Members["bill_number"] ||
			got.OutstandingPaise != open {
			t.Errorf("opening bill %s = %+v, want due %s, overdue and aged on the business day", r.Members["source_key"], got, due)
		}
	}
	if int64(len(listed)) != owed || credit <= 0 || applied != 0 {
		t.Errorf("the receivables list %d opening bills with %d paise of credit applied, want the %d the customers owe and none applied (%d paise stand to apply)",
			len(listed), applied, owed, credit)
	}
	fixTheGaps(t, f, admin, landed)
}

// fixTheGaps fills, through each record's own edit, the gaps the rows that only lacked data landed with: the
// numberless batch takes its number once (its twin cannot take the same one: 409 on batch_number), and the
// stateless supplier its state, and the batch whose opening stock was a fraction is counted in by a stock
// movement (any movement ends that gap).
func fixTheGaps(t *testing.T, f hosttest.HTTPFixture, admin string, landed hosttest.LandedRows) {
	t.Helper()
	idOf := func(kind bulkimport.Kind, key string) string {
		t.Helper()
		ls := landed[string(kind)][key]
		if len(ls) == 0 || ls[len(ls)-1].ID == "" {
			t.Fatalf("%s %s landed no record: %+v", kind, key, ls)
		}
		return ls[len(ls)-1].ID
	}
	first, twin := idOf(bulkimport.KindBatches, workbooktest.KeyBatchNoNumber), idOf(bulkimport.KindBatches, workbooktest.KeyBatchNoNumber2)
	r := f.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+first, admin, nil)
	f.WantStatus(t, "read the numberless batch", r, http.StatusOK)
	if b := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body); b.BatchNumber != nil || b.QuantityOnHand <= 0 || b.Sellable ||
		!slices.Contains(completeness.Fields(b.MissingFields), "batch_number") {
		t.Fatalf("the numberless batch = %s, want no number, its stock on hand, not sellable", r.Body)
	}
	r = f.Do(t, http.MethodPatch, "/api/v1/inventory/batches/"+first, admin, map[string]any{"batch_number": "NB-SET-1"})
	f.WantStatus(t, "set the batch number", r, http.StatusOK)
	if b := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body); b.BatchNumber == nil || *b.BatchNumber != "NB-SET-1" ||
		slices.Contains(completeness.Fields(b.MissingFields), "batch_number") {
		t.Fatalf("the batch after its number = %s", r.Body)
	}
	r = f.Do(t, http.MethodPatch, "/api/v1/inventory/batches/"+twin, admin, map[string]any{"batch_number": "NB-SET-1"})
	f.WantStatus(t, "the twin takes the same number", r, http.StatusConflict)
	if p := hosttest.DecodeInto[struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}](t, r.Body); p.Error != "already_exists" || !slices.Equal(p.Errors["batch_number"], []string{"already_exists"}) {
		t.Errorf("the clash = %s, want already_exists on batch_number", r.Body)
	}

	fraction := idOf(bulkimport.KindBatches, workbooktest.KeyBatchFraction)
	r = f.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+fraction, admin, nil)
	f.WantStatus(t, "read the batch whose stock was a fraction", r, http.StatusOK)
	if b := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body); b.QuantityOnHand != 0 || b.OpeningStockPending == nil || *b.OpeningStockPending != "2.5" ||
		!slices.Contains(completeness.Fields(b.MissingFields), "opening_stock") {
		t.Fatalf("the fractional batch = %s, want no stock, 2.5 pending, the gap opening_stock", r.Body)
	}
	r = f.Do(t, http.MethodPost, "/api/v1/inventory/batches/"+fraction+"/movements", admin,
		inventoryports.LogMovementRequest{Type: "inbound", Quantity: 3, Reason: "opening stock counted"})
	f.WantStatus(t, "count the opening stock in", r, http.StatusCreated)
	r = f.Do(t, http.MethodGet, "/api/v1/inventory/batches/"+fraction, admin, nil)
	f.WantStatus(t, "read the counted batch", r, http.StatusOK)
	if b := hosttest.DecodeInto[inventoryports.BatchDto](t, r.Body); b.QuantityOnHand != 3 || b.OpeningStockPending != nil ||
		slices.Contains(completeness.Fields(b.MissingFields), "opening_stock") {
		t.Errorf("the counted batch = %s, want 3 on hand and no opening_stock gap", r.Body)
	}

	sup := idOf(bulkimport.KindSuppliers, workbooktest.KeySupplierNoState)
	r = f.Do(t, http.MethodGet, "/api/v1/purchase/suppliers?missing=state", admin, nil)
	f.WantStatus(t, "list the suppliers without a state", r, http.StatusOK)
	if !strings.Contains(string(r.Body), sup) {
		t.Errorf("?missing=state = %s, want %s", r.Body, sup)
	}
	r = f.Do(t, http.MethodPatch, "/api/v1/purchase/suppliers/"+sup, admin, map[string]any{"state_code": "27"})
	f.WantStatus(t, "set the supplier's state", r, http.StatusOK)
	if s := hosttest.DecodeInto[purchaseports.SupplierDto](t, r.Body); s.StateCode != "27" || slices.Contains(completeness.Fields(s.MissingFields), "state") {
		t.Errorf("the supplier after its state = %s", r.Body)
	}
}

// problemKind is the kind that judged a generator problem row: a customer's problem is the CRM customer's
// (its account only waits), an open bill's is the receivable's (the generator's problem bills are a
// customer's); every other sheet lands as one kind.
func problemKind(p workbooktest.ProblemRow) string {
	switch p.Sheet {
	case "Customers":
		return string(bulkimport.KindCustomers)
	case "Open bills":
		return string(bulkimport.KindOpeningReceivables)
	}
	return strings.ToLower(p.Sheet)
}

// waitForImports waits until the company's import log holds `runs` lines of each of kinds, every one
// done: the chunk events of the imports so far were applied to the inbox and recorded.
func waitForImports(t *testing.T, f hosttest.HTTPFixture, token string, kinds []string, runs int) {
	t.Helper()
	for _, kind := range kinds {
		var last []importsports.ImportLogEntryDto
		hosttest.WaitFor(t, "the "+kind+" log lines", func() bool {
			r := f.Do(t, http.MethodGet, "/api/v1/imports?page_size=100&kind="+kind, token, nil)
			if r.Status != http.StatusOK {
				return false
			}
			last = hosttest.DecodeInto[importsports.ListImportsResponse](t, r.Body).Imports
			return len(last) == runs && !slices.ContainsFunc(last, func(l importsports.ImportLogEntryDto) bool { return l.Status != "done" })
		})
	}
}

// The dry run predicts the commit when a repeat spans chunks: the Customers sheet holds bulkimport.MaxRows
// customers, so the customer that repeats the first one's phone is row MaxRows+1, the first of the sheet's
// second chunk; the Open bills sheet's receivables run past one chunk, so the bill posted again under
// another key sits in the second chunk too. The bill is to fix, clashes_with naming the first row, on the dry
// run as on the commit (which names the record as well); the customer lands without the phone, its note
// naming the first row on both passes; and every row of the dry run equals the commit's.
func TestHTTP_WorkbookImport_RepeatsAcrossChunks(t *testing.T) {
	t.Parallel()
	f, company := hosttest.NewWorkbookWorld(t)
	hosttest.RunImportLog(t, f, hosttest.CompanyPolicyHandlers(f.Pool)...)
	inventory := inventoryadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	hosttest.WaitFor(t, "the seeded policy in Inventory's replica", func() bool {
		v, err := inventory.ReadPolicy(t.Context(), tenancy.ID(company.TenantID))
		return err == nil && v.Version == 1 && len(v.Policy.Tax.GSTRates) == 4
	})
	path := workbooktest.Write(t, workbooktest.Build(20261214, workbooktest.Size{
		Suppliers: 2, Products: 2, BatchesPerProduct: 1, Customers: bulkimport.MaxRows, BillsPerParty: 1, Problems: true,
	}))
	im := hosttest.NewImporter(t, f, company, path)
	if got := im.Sheet(t, "Customers").Rows[bulkimport.MaxRows].Members["source_key"]; got != workbooktest.KeyCustomerPhoneClash {
		t.Fatalf("Customers row %d is %s, want %s", bulkimport.MaxRows+1, got, workbooktest.KeyCustomerPhoneClash)
	}
	bills := im.Sheet(t, "Open bills")
	receivables := hosttest.KindOf(t, bills, string(bulkimport.KindOpeningReceivables))
	var taken []string
	for _, r := range bills.Rows {
		if hosttest.Takes(receivables, r) {
			taken = append(taken, r.Members["source_key"])
		}
	}
	if i := slices.Index(taken, workbooktest.KeyBillSuffixed); i < bulkimport.MaxRows || taken[0] != workbooktest.KeyBillDuplicate {
		t.Fatalf("the repeated bill is receivable %d of %d, the first %s: want it in the second chunk and %s first", i+1, len(taken), taken[0], workbooktest.KeyBillDuplicate)
	}

	dry, dryLanded := im.Run(t, true)
	first, landed := im.Run(t, false)
	for _, s := range im.Book.Sheets {
		for _, k := range s.Sheet.Kinds {
			line := hosttest.LineOf(s.Sheet.Name, k.Kind)
			if dry[line] != first[line] {
				t.Errorf("%s: the dry run answered %+v, the commit %+v", line, dry[line], first[line])
			}
			hosttest.WantForetold(t, line, dryLanded.AnswersOf(t, s, k), landed.AnswersOf(t, s, k))
		}
	}
	for _, p := range workbooktest.ProblemRows() {
		for _, pass := range []hosttest.LandedRows{dryLanded, landed} {
			answers := pass[problemKind(p)][p.SourceKey]
			if len(answers) == 0 {
				t.Fatalf("no answer for %s %s", p.Sheet, p.SourceKey)
			}
			wantProblem(t, p, answers[len(answers)-1])
		}
	}
	// The phone C0001 kept: C-PHONECLASH, the first row of the second chunk, lands without it on both passes,
	// its note naming C0001 by its row (an import never holds a row for its phone, owner 2026-12-14).
	kept := completeness.NoteRef{Kind: string(bulkimport.KindCustomers), SourceKey: "C0001"}
	for pass, rows := range map[string]hosttest.LandedRows{"dry run": dryLanded, "commit": landed} {
		answers := rows[string(bulkimport.KindCustomers)][workbooktest.KeyCustomerPhoneClash]
		l := answers[len(answers)-1]
		i := slices.IndexFunc(l.Notes, func(n completeness.Note) bool { return n.Code == "phone_shared_blanked" && n.Field == "phone" })
		if l.State != bulkimport.StateIncomplete || i < 0 || l.Notes[i].Ref == nil || *l.Notes[i].Ref != kept || l.Notes[i].RecordID != "" ||
			!slices.Contains(completeness.Fields(l.MissingFields), "phone") || len(l.Takes) != 0 {
			t.Errorf("%s of %s = %+v, want incomplete without its phone, noted phone_shared_blanked naming %+v", pass, workbooktest.KeyCustomerPhoneClash, l, kept)
		}
	}
	for _, c := range []struct {
		kind, key, field string
		first            bulkimport.Ref
	}{
		{string(bulkimport.KindOpeningReceivables), workbooktest.KeyBillSuffixed, "bill_number",
			bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: workbooktest.KeyBillDuplicate}},
	} {
		for pass, rows := range map[string]hosttest.LandedRows{"dry run": dryLanded, "commit": landed} {
			answers := rows[c.kind][c.key]
			l := answers[len(answers)-1]
			i := slices.IndexFunc(l.Reasons, func(r bulkimport.Reason) bool { return r.Code == bulkimport.CodeClashesWith && r.Field == c.field })
			if l.State != bulkimport.StateToFix || i < 0 || l.Reasons[i].Ref == nil || *l.Reasons[i].Ref != c.first {
				t.Errorf("%s of %s %s = %+v, want to_fix clashes_with on %s naming %+v", pass, c.kind, c.key, l, c.field, c.first)
				continue
			}
			if made := l.Reasons[i].RecordID != ""; made != (pass == "commit") {
				t.Errorf("%s of %s %s names record %q: only the commit names the record it made", pass, c.kind, c.key, l.Reasons[i].RecordID)
			}
		}
	}
}
