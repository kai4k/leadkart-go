//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; the import log's router stops with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.
//
// arch-test:http-justified — the http.Client is the CLI's own (client.New), pointed at the fixture's
// httptest.NewServer over the real public chain (newE2EChainFixtureOf); only its password sign-in is
// answered in-process (operatorSignIn), every other request crosses the full middleware chain.
//
// arch-test:raw-sql-justified — "nothing is posted twice" is read off the books themselves as the
// database owner: the company's stock movements and on-hand stock (Inventory), opening receivables
// (Orders), opening payables (Purchase) and source-key claims (imports), four modules' rows no single
// read of the API sums.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	importrun "github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The workbook importer end to end (workbook importer plan 2026-12-09, Task 17): the CLI's own reader,
// run and client land a synthetic v1 workbook in a fresh company through the real API, as a LeadKart
// operator inside an impersonation session of the company, twice; then the company's admin reads what
// it left to do and fixes a row in the Import inbox.

// newWorkbookWorld is a fresh company (name, slug and admin only) on the API as cmd/api serves it to an
// import: every per-row kind over the one ledger, the Import inbox with its retry, Home's data
// completeness and the receivables.
func newWorkbookWorld(t *testing.T) (e2eFixture, registeredTenant) {
	t.Helper()
	fx, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		apps := wireImporting(depsOf(pool, time.Now))
		return wireCrm(depsOf(pool, time.Now)), apps.Orders, []serverOption{
			withPurchase(apps.Purchase), withImports(apps.Imports), withHome(wireHome(depsOf(pool, time.Now))),
		}
	})
	return fx, fx.registerAndLogin(t, "wbe2e")
}

// operatorSignIn answers the CLI's password sign-in with a platform operator's token minted for the
// test (operators are seeded operationally, never signed in by password in a fixture) and sends every
// other request to the API: the company lookup, the impersonation session and every chunk are real.
type operatorSignIn struct {
	token string
	next  http.RoundTripper
}

func (o operatorSignIn) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/auth/login" {
		return o.next.RoundTrip(r)
	}
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	body, err := json.Marshal(map[string]string{"access_token": o.token})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)), Request: r,
	}, nil
}

// landedRows are a run's committed answers by kind and source key: a key the workbook repeats has one
// answer per row, in row order.
type landedRows map[string]map[string][]bulkimport.Landed

// recordingLander keeps every row's answer of one pass: the commits, or (dryRun) the dry runs.
type recordingLander struct {
	next   importrun.Lander
	dryRun bool
	landed landedRows
}

func (l *recordingLander) Land(ctx context.Context, kind string, req client.Request) (client.Answer, error) {
	ans, err := l.next.Land(ctx, kind, req)
	if err != nil || req.DryRun != l.dryRun {
		return ans, err
	}
	if l.landed[kind] == nil {
		l.landed[kind] = map[string][]bulkimport.Landed{}
	}
	for _, r := range ans.Results {
		l.landed[kind][r.SourceKey] = append(l.landed[kind][r.SourceKey], r)
	}
	return ans, nil
}

// importer is the CLI's run of one workbook into the company, as a LeadKart operator.
type importer struct {
	book *workbook.Book
	file string
	cl   *client.Client
}

func newImporter(t *testing.T, f e2eFixture, company registeredTenant, path string) importer {
	t.Helper()
	book, err := workbook.Read(path)
	if err != nil {
		t.Fatalf("read the workbook: %v", err)
	}
	p := permission.IdentityPermissions
	operator := mintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	hc := &http.Client{Transport: operatorSignIn{token: operator, next: http.DefaultTransport}}
	auth := client.Auth{Mode: client.ModeOperator, Email: "operator@platform.test", Password: "not-sent", Reason: "Onboarding test import"}
	return importer{book: book, file: filepath.Base(path), cl: client.New(f.URL, auth, company.Slug, hc, client.Sleep)}
}

// run lands the workbook (a dry run, or the dry runs and the commits) and answers each sheet's line and
// every row's answer of the last pass (the dry runs of a dry run, else the commits).
func (im importer) run(t *testing.T, dryRun bool) (map[string]sheetCounts, landedRows) {
	t.Helper()
	rec := &recordingLander{next: im.cl, dryRun: dryRun, landed: landedRows{}}
	var out strings.Builder
	sums, err := importrun.Import(t.Context(), rec, im.book, importrun.Options{DryRun: dryRun, FileName: im.file, Out: &out})
	if err != nil {
		t.Fatalf("import (dry run %v): %v\n%s", dryRun, err, out.String())
	}
	counts := map[string]sheetCounts{}
	for _, s := range sums {
		if s.Refused != "" {
			t.Fatalf("%s refused: %s", s.Sheet, s.Refused)
		}
		counts[s.Sheet] = sheetCounts{Created: s.Created, Incomplete: s.Incomplete, AlreadyThere: s.AlreadyThere, ToFix: s.ToFix}
	}
	return counts, rec.landed
}

// sheet is the read sheet called name.
func (im importer) sheet(t *testing.T, name string) workbook.SheetData {
	t.Helper()
	for _, s := range im.book.Sheets {
		if s.Sheet.Name == name {
			return s
		}
	}
	t.Fatalf("the workbook has no sheet %q", name)
	return workbook.SheetData{}
}

// sheetCounts is one sheet's line: created, incomplete, already there, to fix.
type sheetCounts struct{ Created, Incomplete, AlreadyThere, ToFix int }

func (c sheetCounts) rows() int { return c.Created + c.Incomplete + c.AlreadyThere + c.ToFix }

// books are the company's stock and balances, read off the ledgers.
type books struct {
	Movements, OnHand              int64 // stock movements, and the batches' stock on hand
	Batches                        int64
	Receivables, ReceivablePaise   int64 // opening receivables, and their open amount
	Payables, PayablePaise         int64 // opening payables, and their open amount
	Claims, Held                   int64 // source keys claimed; rows held in the Import inbox
	Suppliers, Products, Customers int64
}

func booksOf(t *testing.T, pool *pgxpool.Pool, tenantID string) books {
	t.Helper()
	var b books
	ownerDo(t, pool, func(conn *pgx.Conn) error {
		return conn.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM inventory.stock_movements WHERE tenant_id = $1),
			(SELECT coalesce(sum(quantity_on_hand), 0) FROM inventory.batches WHERE tenant_id = $1),
			(SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = $1),
			(SELECT coalesce(sum(open_paise), 0) FROM orders.opening_receivables WHERE tenant_id = $1),
			(SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = $1),
			(SELECT coalesce(sum(open_paise), 0) FROM purchase.opening_payables WHERE tenant_id = $1),
			(SELECT count(*) FROM imports.source_keys WHERE tenant_id = $1),
			(SELECT count(*) FROM purchase.suppliers WHERE tenant_id = $1),
			(SELECT count(*) FROM inventory.products WHERE tenant_id = $1),
			(SELECT count(*) FROM inventory.batches WHERE tenant_id = $1),
			(SELECT count(*) FROM orders.customer_accounts WHERE tenant_id = $1),
			(SELECT count(*) FROM imports.inbox_rows WHERE tenant_id = $1)`, tenantID).
			Scan(&b.Movements, &b.OnHand, &b.Receivables, &b.ReceivablePaise, &b.Payables, &b.PayablePaise,
				&b.Claims, &b.Suppliers, &b.Products, &b.Batches, &b.Customers, &b.Held)
	})
	return b
}

// rowAnswers pairs each row of s with its answer, in row order (a repeated key's rows take its
// answers in turn).
func (l landedRows) rowAnswers(t *testing.T, s workbook.SheetData) []bulkimport.Landed {
	t.Helper()
	out := make([]bulkimport.Landed, 0, len(s.Rows))
	seen := map[string]int{}
	for _, r := range s.Rows {
		key := r.Members["source_key"]
		got := l[s.Sheet.Kind][key]
		if seen[key] >= len(got) {
			t.Fatalf("no answer for %s row %d (%s)", s.Sheet.Name, r.Number, key)
		}
		out = append(out, got[seen[key]])
		seen[key]++
	}
	return out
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
func openInbox(t *testing.T, f e2eFixture, token string) map[string]importsports.InboxRowSummaryDto {
	t.Helper()
	out := map[string]importsports.InboxRowSummaryDto{}
	for cursor := ""; ; {
		r := f.do(t, http.MethodGet, "/api/v1/imports/inbox?page_size=100&cursor="+url.QueryEscape(cursor), token, nil)
		f.wantStatus(t, "list the inbox", r, http.StatusOK)
		page := decodeInto[importsports.ListInboxResponse](t, r.body)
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

func dataCompleteness(t *testing.T, f e2eFixture, token string) homeports.DataCompletenessDto {
	t.Helper()
	r := f.do(t, http.MethodGet, "/api/v1/data-completeness", token, nil)
	f.wantStatus(t, "GET /data-completeness", r, http.StatusOK)
	return decodeInto[homeports.DataCompletenessDto](t, r.body)
}

func toFixOf(d homeports.DataCompletenessDto) map[string]int64 {
	out := map[string]int64{}
	for _, k := range d.ToFix {
		out[k.Kind] = k.Rows
	}
	return out
}

// openingReceivables are the receivables list's opening bills, every page, by opening receivable id.
func openingReceivables(t *testing.T, f e2eFixture, token string) map[string]ordersports.ReceivableDto {
	t.Helper()
	out := map[string]ordersports.ReceivableDto{}
	for cursor := ""; ; {
		r := f.do(t, http.MethodGet, "/api/v1/orders/receivables?page_size=100&cursor="+url.QueryEscape(cursor), token, nil)
		f.wantStatus(t, "list receivables", r, http.StatusOK)
		page := decodeInto[ordersports.ListReceivablesResponse](t, r.body)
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

// wantFirstRun is what a fresh company's run of the generator's workbook lands, per sheet. A new company
// starts with the statutory GST rates (0, 5, 18, 40%), so the products at 5 and 18% land created and the
// one at the removed 12% lands incomplete: its GST % is noted gst_rate_not_active and gst_rate is a gap.
var wantFirstRun = map[string]sheetCounts{
	"Suppliers":  {Created: 20, ToFix: 1},                // S-NOSTATE
	"Products":   {Created: 61, Incomplete: 2, ToFix: 2}, // P-GST12 (12% is off the seeded slabs), P-NOHSN; P-NONAME, P-SKUCLASH
	"Batches":    {Created: 121, ToFix: 2},               // B-WAITING, B-FRACTION
	"Customers":  {Created: 40, ToFix: 1},                // C-NONAME
	"Open bills": {Created: 121, ToFix: 3},               // OB-NOPARTY, the second OB-C0001-1, OB-C0001-1#2
}

// A synthetic v1 workbook lands in a fresh company through the CLI's run: the dry run writes nothing
// and answers what the commit then lands; every row is in exactly one state; each problem row answers
// the state and reason the generator gave it; a second run answers every landed row already there and
// posts no stock or balance twice; Home's data completeness counts the product without an HSN, the
// company's missing GSTIN and the rows to fix; the Import inbox holds exactly those rows, and a retry of
// the product whose SKU clashed lands it and the batch that waited for it; the receivables list the
// customers' opening bills, aged by their due date.
func TestE2E_WorkbookImport_FreshCompany(t *testing.T) {
	f, company := newWorkbookWorld(t)
	runImportLog(t, f, companyPolicyHandlers(f.Pool)...)
	// The worker seeds the new company's policy, the statutory GST rates included (0, 5, 18, 40%), and
	// Inventory learns it before the products land.
	inventory := inventoryadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	waitFor(t, "the seeded policy in Inventory's replica", func() bool {
		v, err := inventory.ReadPolicy(t.Context(), tenant.ID(company.TenantID))
		return err == nil && v.Version == 1 && len(v.Policy.Tax.GSTRates) == 4
	})
	path := workbooktest.Write(t, workbooktest.Build(20261209, workbooktest.Size{
		Suppliers: 20, Products: 60, BatchesPerProduct: 2, Customers: 40, BillsPerParty: 2, Problems: true,
	}))
	im := newImporter(t, f, company, path)
	admin := company.AccessToken

	dry, dryLanded := im.run(t, true)
	if got := booksOf(t, f.Pool, company.TenantID); got != (books{}) {
		t.Fatalf("the dry run wrote %+v", got)
	}
	first, landed := im.run(t, false)
	for _, s := range im.book.Sheets {
		name := s.Sheet.Name
		if first[name] != wantFirstRun[name] {
			t.Errorf("%s: %+v, want %+v", name, first[name], wantFirstRun[name])
		}
		if dry[name] != first[name] {
			t.Errorf("%s: the dry run answered %+v, the commit %+v", name, dry[name], first[name])
		}
		// No row is lost: every row of the sheet has exactly one answer, in one state.
		answered := 0
		for _, ls := range landed[s.Sheet.Kind] {
			answered += len(ls)
		}
		if first[name].rows() != len(s.Rows) || answered != len(s.Rows) {
			t.Errorf("%s: %d rows read, %d counted, %d answered", name, len(s.Rows), first[name].rows(), answered)
			continue
		}
		// The dry run foretold each row, not only the sheet's counts.
		for i, l := range landed.rowAnswers(t, s) {
			if d := dryLanded.rowAnswers(t, s)[i]; d.State != l.State {
				t.Errorf("%s row %d: the dry run answered %s, the commit %s", name, s.Rows[i].Number, d.State, l.State)
			}
		}
	}
	for _, p := range workbooktest.ProblemRows() {
		answers := landed[im.sheet(t, p.Sheet).Sheet.Kind][p.SourceKey]
		if len(answers) == 0 {
			t.Fatalf("no answer for %s %s", p.Sheet, p.SourceKey)
		}
		wantProblem(t, p, answers[len(answers)-1]) // a repeated key: the later row is the problem
	}
	// The repeated bill names the row it repeats: the first row of its key on the Open bills sheet.
	dup := landed["opening_bills"][workbooktest.KeyBillDuplicate] // the Open bills sheet's kind
	if i := slices.IndexFunc(dup[len(dup)-1].Reasons, func(r bulkimport.Reason) bool { return r.Code == bulkimport.CodeDuplicateInWorkbook }); i < 0 ||
		dup[len(dup)-1].Reasons[i].Ref == nil || *dup[len(dup)-1].Reasons[i].Ref != (bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: workbooktest.KeyBillDuplicate}) {
		t.Errorf("the repeated bill's reasons %+v, want duplicate_in_workbook naming opening_receivables %s", dup[len(dup)-1].Reasons, workbooktest.KeyBillDuplicate)
	}
	if t.Failed() {
		t.FailNow()
	}

	// What the commit posted, from the workbook's own rows.
	var want books
	batches := im.sheet(t, "Batches")
	for i, l := range landed.rowAnswers(t, batches) {
		if l.State == bulkimport.StateCreated || l.State == bulkimport.StateIncomplete {
			want.Batches++
		}
		if l.State == bulkimport.StateCreated {
			if n, _ := strconv.ParseInt(batches.Rows[i].Members["opening_stock"], 10, 64); n > 0 {
				want.Movements, want.OnHand = want.Movements+1, want.OnHand+n
			}
		}
	}
	bills := im.sheet(t, "Open bills")
	billAnswers := landed.rowAnswers(t, bills)
	for i, l := range billAnswers {
		if l.State != bulkimport.StateCreated {
			continue
		}
		r := bills.Rows[i]
		paise, ok := bulkimport.ParseRupees(r.Members["open_amount"])
		if !ok {
			t.Fatalf("open amount %q", r.Members["open_amount"])
		}
		if r.Members["party_kind"] == "Customer" {
			want.Receivables, want.ReceivablePaise = want.Receivables+1, want.ReceivablePaise+paise
		} else {
			want.Payables, want.PayablePaise = want.Payables+1, want.PayablePaise+paise
		}
	}
	landedKeys, held := 0, 0
	for name, c := range wantFirstRun {
		if name == "Products" || name == "Batches" {
			continue // Inventory's records carry their own keys (design 2026-12-12 section 4.2.1); the import ledger holds none of them
		}
		landedKeys, held = landedKeys+c.Created+c.Incomplete, held+c.ToFix
	}
	want.Claims, want.Held, want.Suppliers, want.Products, want.Customers = int64(landedKeys), int64(held), 20, 63, 40
	after := booksOf(t, f.Pool, company.TenantID)
	if after != want {
		t.Fatalf("the commit posted %+v, want %+v", after, want)
	}

	// A second run answers every landed row already there, with its record, and posts nothing.
	second, again := im.run(t, false)
	for name, c := range wantFirstRun {
		if want := (sheetCounts{AlreadyThere: c.Created + c.Incomplete, ToFix: c.ToFix}); second[name] != want {
			t.Errorf("second run, %s: %+v, want %+v", name, second[name], want)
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
	var wantOpen []string
	for _, p := range workbooktest.ProblemRows() {
		if p.State == string(bulkimport.StateToFix) {
			wantOpen = append(wantOpen, inboxKindOf(im.sheet(t, p.Sheet).Sheet.Kind)+" "+p.SourceKey)
		}
	}
	gotOpen := make([]string, 0, len(inbox))
	for k := range inbox {
		gotOpen = append(gotOpen, k)
	}
	slices.Sort(wantOpen)
	slices.Sort(gotOpen)
	if !slices.Equal(gotOpen, wantOpen) {
		t.Fatalf("open inbox rows %v, want %v", gotOpen, wantOpen)
	}

	// Home's data completeness: the product without an HSN, the company's own GSTIN and the rows to fix.
	dc := dataCompleteness(t, f, admin)
	if !slices.ContainsFunc(dc.Fields, func(g homequery.FieldCompleteness) bool {
		return g.Kind == completeness.KindProduct && g.Field == "hsn_code" && g.Records == 1
	}) {
		t.Errorf("data completeness fields %+v, want hsn_code on 1 product", dc.Fields)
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

	// A retry of the product whose SKU clashed, under a SKU of its own, lands it and the batch that waited.
	clash := inbox[string(bulkimport.KindProducts)+" "+workbooktest.KeyProductSKUClash]
	r := f.do(t, http.MethodGet, "/api/v1/imports/inbox/"+clash.ID, admin, nil)
	f.wantStatus(t, "read the clashing product", r, http.StatusOK)
	if row := decodeInto[importsports.InboxRowDto](t, r.body); len(row.WaitingChildren) != 1 ||
		row.WaitingChildren[0].SourceKey != workbooktest.KeyBatchWaiting || row.WaitingChildren[0].Status != "open" {
		t.Fatalf("the clashing product's children = %+v, want %s waiting", row.WaitingChildren, workbooktest.KeyBatchWaiting)
	}
	var payload map[string]any
	if err := json.Unmarshal(clash.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	payload["sku"] = "SKU-P9002"
	r = f.do(t, http.MethodPost, "/api/v1/imports/inbox/"+clash.ID+"/retry", admin, map[string]any{"version": clash.Version, "payload": payload})
	f.wantStatus(t, "retry the clashing product", r, http.StatusOK)
	retried := decodeInto[importsports.RetryInboxRowAnswer](t, r.body)
	if retried.Status != "resolved" || retried.ResolvedState != string(bulkimport.StateCreated) || retried.RecordID == "" ||
		len(retried.WaitingChildren) != 1 || retried.WaitingChildrenTotal != 1 || retried.WaitingChildren[0].Status != "resolved" || len(retried.ChildrenLeftOpen) != 0 {
		t.Fatalf("retried = %s", r.body)
	}
	inbox = openInbox(t, f, admin)
	for _, k := range []string{string(bulkimport.KindProducts) + " " + workbooktest.KeyProductSKUClash, string(bulkimport.KindBatches) + " " + workbooktest.KeyBatchWaiting} {
		if _, open := inbox[k]; open {
			t.Errorf("%s is still open after the retry", k)
		}
	}
	if len(inbox) != len(wantOpen)-2 {
		t.Errorf("open inbox rows after the retry = %d, want %d", len(inbox), len(wantOpen)-2)
	}
	// The product and its batch claim their keys; the batch posts its opening stock once; the two
	// inbox rows stay, resolved.
	wantRetried := after
	wantRetried.Products++
	wantRetried.Batches++
	wantRetried.Claims += 2
	for _, r := range batches.Rows {
		if r.Members["source_key"] == workbooktest.KeyBatchWaiting {
			n, err := strconv.ParseInt(r.Members["opening_stock"], 10, 64)
			if err != nil || n <= 0 {
				t.Fatalf("the waiting batch's opening stock %q", r.Members["opening_stock"])
			}
			wantRetried.Movements, wantRetried.OnHand = wantRetried.Movements+1, wantRetried.OnHand+n
		}
	}
	if got := booksOf(t, f.Pool, company.TenantID); got != wantRetried {
		t.Errorf("after the retry the books are %+v, want %+v", got, wantRetried)
	}
	wantToFix[string(bulkimport.KindProducts)]--
	wantToFix[string(bulkimport.KindBatches)]--
	if got := toFixOf(dataCompleteness(t, f, admin)); !maps.Equal(got, wantToFix) {
		t.Errorf("data completeness to fix after the retry %v, want %v", got, wantToFix)
	}

	// The receivables list the customers' opening bills, each aged by its due date on the business day,
	// net of the opening difference (an advance) that covers part of them.
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
	dayBefore := expiry.BusinessDay(time.Now(), offset)
	listed := openingReceivables(t, f, admin)
	dayAfter := expiry.BusinessDay(time.Now(), offset)
	var owed, credit, applied int64
	for i, l := range billAnswers {
		r := bills.Rows[i]
		if l.State != bulkimport.StateCreated || r.Members["party_kind"] != "Customer" {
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
		applied += got.CreditAppliedPaise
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
			got.OutstandingPaise != open-got.CreditAppliedPaise {
			t.Errorf("opening bill %s = %+v, want due %s, overdue and aged on the business day", r.Members["source_key"], got, due)
		}
	}
	if int64(len(listed)) != owed || credit <= 0 || applied != credit {
		t.Errorf("the receivables list %d opening bills with %d paise of credit applied, want the %d the customers owe and %d",
			len(listed), applied, owed, credit)
	}
}

// inboxKindOf is the kind the inbox holds a sheet's row under. The Open bills sheet still posts to the
// opening-bills route (until O3 and CLI1 land it as two kinds), which holds its customer bills under
// opening_receivables (Task 0.3: opening_bills is no import kind).
func inboxKindOf(sheetKind string) string {
	if sheetKind == "opening_bills" {
		return string(bulkimport.KindOpeningReceivables)
	}
	return sheetKind
}
