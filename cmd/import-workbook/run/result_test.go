package run_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/client"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/run"
	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbook"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// answering answers each row as rows says, by source key.
type answering map[string]client.Landed

func (a answering) Land(_ context.Context, _ string, req client.Request) (client.Answer, error) {
	ans := client.Answer{ImportID: "import"}
	for i, r := range req.Rows {
		l := a[r["source_key"]]
		l.Index, l.SourceKey = i, r["source_key"]
		ans.Results = append(ans.Results, l)
	}
	return ans, nil
}

func TestResult_WritesStateAndReasonsBesideEachSourceRow(t *testing.T) {
	t.Parallel()
	products := sheet("products",
		map[string]string{"source_key": "P1", "name": "Tablet One", "hsn_code": "3004"},
		map[string]string{"source_key": "P2", "name": "Tablet Two"},
		map[string]string{"source_key": "P3", "sku": "SKU-1"},
	)
	products.Headers = append(products.Headers, "Stock in MARG")
	products.Rows[0].Cells["Stock in MARG"] = "40"
	products.Rows[0].Warnings = []string{"Products!F2: an Excel number: a leading zero may have been lost; type the HSN as text"}
	suppliers := sheet("suppliers", map[string]string{"source_key": "S1", "name": "Maker"})
	suppliers.Refused = `the sheet has no "Name" column`

	lander := answering{
		"P1": {State: bulkimport.StateCreated, ID: "0197a2c0-0000-7000-8000-000000000001"},
		"P2": {State: bulkimport.StateIncomplete, ID: "0197a2c0-0000-7000-8000-000000000002",
			MissingFields: []completeness.Gap{{Field: "hsn_code", Blocks: []completeness.Action{"quoting", "invoicing"}}, {Field: "dosage_form", Blocks: []completeness.Action{}}},
			Notes:         []completeness.Note{{Field: "gst_rate", Code: "gst_rate_not_active", Original: "12"}}},
		"P3": {State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{
			{Code: "required", Field: "name"},
			{Code: "clashes_with", Field: "sku", RecordID: "0197a2c0-0000-7000-8000-000000000009"},
			{Code: "duplicate_in_workbook", Field: "source_key", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "P1"}},
		}},
	}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(t.Context(), lander, &workbook.Book{Sheets: []workbook.SheetData{suppliers, products}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)

	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	require.Equal(t, []string{"Suppliers", "Products"}, f.GetSheetList())

	rows, err := f.GetRows("Products")
	require.NoError(t, err)
	require.Len(t, rows, 5)
	require.Equal(t, []string{"LeadKart import of synthetic-v1.xlsx: what each row became"}, rows[0])
	rows = rows[1:] // the title row
	n := len(products.Headers)
	require.Equal(t, append(append([]string{"Source row"}, products.Headers...),
		"LeadKart state", "Reasons", "Missing fields", "Notes from LeadKart", "Importer warnings", "LeadKart id"), rows[0])
	cell := func(r int, name string) string {
		for i, h := range rows[0] {
			if h == name && i < len(rows[r]) {
				return rows[r][i]
			}
		}
		return ""
	}
	require.Equal(t, "P1", cell(1, "Source key"))
	require.Equal(t, "2", cell(1, "Source row"))
	require.Equal(t, "4", cell(3, "Source row"))
	require.Equal(t, "40", cell(1, "Stock in MARG"))
	require.Equal(t, "created", cell(1, "LeadKart state"))
	require.Equal(t, "0197a2c0-0000-7000-8000-000000000001", cell(1, "LeadKart id"))
	require.Contains(t, cell(1, "Importer warnings"), "Products!F2")
	require.Equal(t, "incomplete", cell(2, "LeadKart state"))
	require.Equal(t, "hsn_code (blocks quoting, invoicing); dosage_form", cell(2, "Missing fields"))
	require.Equal(t, `gst_rate: gst_rate_not_active (was "12")`, cell(2, "Notes from LeadKart"))
	require.Equal(t, "to fix", cell(3, "LeadKart state"))
	require.Equal(t, "name: required; sku: clashes_with (record 0197a2c0-0000-7000-8000-000000000009); source_key: duplicate_in_workbook (products P1)",
		cell(3, "Reasons"))
	require.Len(t, rows[1], n+7)

	refused, err := f.GetRows("Suppliers")
	require.NoError(t, err)
	require.Len(t, refused, 3)
	require.Equal(t, []string{"2", "S1"}, refused[2][:2])
	require.Contains(t, refused[2], `sheet refused: the sheet has no "Name" column`)
}

// A dry run's result says so in its first row: nothing in it was written.
func TestResult_ADryRunIsMarkedAsOne(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "synthetic-v1.dry-run.result.xlsx")
	_, err := run.Import(t.Context(), answering{"S1": {State: bulkimport.StateCreated}},
		&workbook.Book{Sheets: []workbook.SheetData{sheet("suppliers", map[string]string{"source_key": "S1", "name": "Maker"})}},
		run.Options{DryRun: true, FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	title, err := f.GetCellValue("Suppliers", "A1")
	require.NoError(t, err)
	require.Equal(t, "DRY RUN of synthetic-v1.xlsx: nothing was written; each row shows what an import would do", title)
}

// cancelling lands its first call, then cancels the run (Ctrl-C) during the second.
type cancelling struct {
	cancel context.CancelFunc
	calls  int
}

func (c *cancelling) Land(ctx context.Context, kind string, req client.Request) (client.Answer, error) {
	c.calls++
	if c.calls > 1 {
		c.cancel()
		return client.Answer{}, ctx.Err()
	}
	return (&fakeLander{}).Land(ctx, kind, req)
}

// A cancelled run (Ctrl-C, SIGTERM) still writes its result workbook: what landed, and the rows it
// never reached left blank.
func TestResult_ACancelledRunWritesItsResult(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(ctx, &cancelling{cancel: cancel},
		&workbook.Book{Sheets: []workbook.SheetData{sheet("suppliers", keyed(2, "S", nil)...)}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.ErrorIs(t, err, context.Canceled)
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	rows, err := f.GetRows("Suppliers")
	require.NoError(t, err)
	require.Len(t, rows, 4, "title, header and both rows")
}

// perKind answers each row as the kind's table says, by source key.
type perKind map[string]answering

func (p perKind) Land(ctx context.Context, kind string, req client.Request) (client.Answer, error) {
	return p[kind].Land(ctx, kind, req)
}

func resultRows(t *testing.T, path, sheetName string) [][]string {
	t.Helper()
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	rows, err := f.GetRows(sheetName)
	require.NoError(t, err)
	return rows[1:] // the title row
}

func cellOf(rows [][]string, r int, name string) string {
	for i, h := range rows[0] {
		if h == name && i < len(rows[r]) {
			return rows[r][i]
		}
	}
	return ""
}

// A customer row lands as two kinds; the result shows one row: the worst state wins, the reasons of
// both kinds are joined and the id is the first kind's.
func TestResult_WorstStateWinsAndReasonsJoin(t *testing.T) {
	t.Parallel()
	customers := sheet("customers",
		map[string]string{"source_key": "C1", "name": "One"},
		map[string]string{"source_key": "C2", "name": "Two"},
		map[string]string{"source_key": "C3", "name": "Three"},
		map[string]string{"source_key": "C4", "name": "Four"},
	)
	waiting := []bulkimport.Reason{{Code: "waiting_for", Field: "source_key", Ref: &bulkimport.Ref{Kind: "customers", SourceKey: "C1"}}}
	l := perKind{
		"customers": {
			"C1": {State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: "clashes_with", Field: "phone"}}},
			"C2": {State: bulkimport.StateIncomplete, ID: "id-customer-2"},
			"C3": {State: bulkimport.StateCreated, ID: "id-customer-3"},
			"C4": {State: bulkimport.StateAlreadyThere},
		},
		"customer_accounts": {
			"C1": {State: bulkimport.StateToFix, Reasons: waiting},
			"C2": {State: bulkimport.StateCreated, ID: "id-account-2"},
			"C3": {State: bulkimport.StateToFix, Reasons: []bulkimport.Reason{{Code: "invalid", Field: "terms_days"}}},
			"C4": {State: bulkimport.StateCreated, ID: "id-account-4"},
		},
	}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	sums, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{customers}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)
	require.Len(t, sums, 2, "one summary a kind")
	rows := resultRows(t, path, "Customers")
	require.Len(t, rows, 5, "header and the four rows, not one a kind")
	require.Equal(t, "to fix", cellOf(rows, 1, "LeadKart state"))
	require.Equal(t, "phone: clashes_with; source_key: waiting_for (customers C1)", cellOf(rows, 1, "Reasons"))
	require.Equal(t, "incomplete", cellOf(rows, 2, "LeadKart state"))
	require.Equal(t, "id-customer-2", cellOf(rows, 2, "LeadKart id"))
	require.Equal(t, "to fix", cellOf(rows, 3, "LeadKart state"))
	require.Equal(t, "terms_days: invalid", cellOf(rows, 3, "Reasons"))
	require.Equal(t, "created", cellOf(rows, 4, "LeadKart state"), "created is worse than already there")
	require.Empty(t, cellOf(rows, 4, "LeadKart id"), "the first kind answered no id")
}

// An Open bills row with no usable Party kind is held by neither kind: it is never sent, and the
// result says to fix it, as Go does for a party kind it cannot read.
func TestRun_BlankPartyKindIsToFixLocally(t *testing.T) {
	t.Parallel()
	bills := sheet("opening_bills",
		map[string]string{"source_key": "B1", "party_key": "C1", "bill_number": "1"},
		map[string]string{"source_key": "B2", "party_kind": "Vendor", "party_key": "C1", "bill_number": "2"},
		map[string]string{"source_key": "B3", "party_kind": "Customer", "party_key": "C1", "bill_number": "3"},
		map[string]string{"source_key": "B4", "party_kind": " supplier", "party_key": "S1", "bill_number": "4"},
	)
	l := &fakeLander{}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	var out bytes.Buffer
	sums, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{bills}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &out, ResultPath: path})
	require.NoError(t, err)
	require.Equal(t, []run.SheetSummary{
		{Sheet: "Open bills", Kind: "opening_receivables", ImportID: "import-opening_receivables", Created: 1},
		{Sheet: "Open bills", Kind: "opening_payables", ImportID: "import-opening_payables", Created: 1},
		{Sheet: "Open bills", ToFix: 2},
	}, sums)
	require.Equal(t, []string{"B3"}, keysOf(l.commits("opening_receivables")[0].Rows))
	require.Equal(t, []string{"B4"}, keysOf(l.commits("opening_payables")[0].Rows))
	require.Contains(t, out.String(), "Open bills (no party_kind): created 0 · incomplete 0 · already there 0 · to fix 2\n")
	rows := resultRows(t, path, "Open bills")
	require.Equal(t, "to fix", cellOf(rows, 1, "LeadKart state"))
	require.Equal(t, "party_kind: required", cellOf(rows, 1, "Reasons"))
	require.Equal(t, "party_kind: invalid", cellOf(rows, 2, "Reasons"))
	require.Equal(t, "created", cellOf(rows, 3, "LeadKart state"))
	require.Equal(t, "created", cellOf(rows, 4, "LeadKart state"))
}

func keysOf(rows []map[string]string) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r["source_key"])
	}
	return out
}

// Each rank of the merge, one row each: to fix is worse than incomplete, and an unanswered kind is
// worse than any answer; gaps and notes are joined like reasons.
func TestResult_MergeRanksAndJoinsEverything(t *testing.T) {
	t.Parallel()
	customers := sheet("customers", keyed(2, "C", nil)...)
	gap := func(f string) []completeness.Gap {
		return []completeness.Gap{{Field: f, Blocks: []completeness.Action{}}}
	}
	note := func(f string) []completeness.Note { return []completeness.Note{{Field: f, Code: "n_" + f}} }
	l := perKind{
		"customers": {
			"C1": {State: bulkimport.StateIncomplete, MissingFields: gap("email"), Notes: note("state")},
			"C2": {State: bulkimport.StateCreated},
		},
		"customer_accounts": {
			"C1": {State: bulkimport.StateToFix, MissingFields: gap("terms"), Notes: note("credit")},
			"C2": {State: bulkimport.StateCreated},
		},
	}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{customers}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)
	rows := resultRows(t, path, "Customers")
	require.Equal(t, "to fix", cellOf(rows, 1, "LeadKart state"), "to fix is worse than incomplete")
	require.Equal(t, "email; terms", cellOf(rows, 1, "Missing fields"))
	require.Equal(t, "state: n_state; credit: n_credit", cellOf(rows, 1, "Notes from LeadKart"))
}

// failingAccounts lands customers and answers every account chunk with an error: the run stops there.
type failingAccounts struct{ perKind }

func (f failingAccounts) Land(ctx context.Context, kind string, req client.Request) (client.Answer, error) {
	if kind == "customer_accounts" && !req.DryRun {
		return client.Answer{}, context.DeadlineExceeded
	}
	return f.perKind.Land(ctx, kind, req)
}

// A run that stops before a kind's commit never shows its rows done: the unanswered kind is the worst.
func TestResult_AnUnansweredKindIsTheWorst(t *testing.T) {
	t.Parallel()
	customers := sheet("customers", keyed(1, "C", nil)...)
	l := failingAccounts{perKind{
		"customers":         {"C1": {State: bulkimport.StateCreated, ID: "id-customer"}},
		"customer_accounts": {"C1": {State: bulkimport.StateCreated}},
	}}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{customers}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.Error(t, err)
	rows := resultRows(t, path, "Customers")
	require.Empty(t, cellOf(rows, 1, "LeadKart state"))
}

// The id column is the id of the sheet's first kind, the root of its link chain: on Customers the
// customer's, never the account's, whoever answered with one.
func TestResult_TheIDIsTheFirstKindsAlone(t *testing.T) {
	t.Parallel()
	customers := sheet("customers", keyed(2, "C", nil)...)
	l := perKind{
		"customers": {
			"C1": {State: bulkimport.StateCreated, ID: "id-customer-1"},
			"C2": {State: bulkimport.StateToFix}, // no customer, so no id
		},
		"customer_accounts": {
			"C1": {State: bulkimport.StateCreated, ID: "id-account-1"},
			"C2": {State: bulkimport.StateCreated, ID: "id-account-2"},
		},
	}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{customers}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)
	rows := resultRows(t, path, "Customers")
	require.Equal(t, "id-customer-1", cellOf(rows, 1, "LeadKart id"))
	require.Empty(t, cellOf(rows, 2, "LeadKart id"), "the account's id is never shown")
}

// A note that names who kept a value (phone_shared_blanked) says so beside it: the workbook row, else the record.
func TestResult_ANoteNamesWhoKeptTheValue(t *testing.T) {
	t.Parallel()
	customers := sheet("customers", keyed(2, "C", nil)...)
	l := perKind{"customers": {
		"C1": {State: bulkimport.StateIncomplete, Notes: []completeness.Note{{Field: "phone", Code: "phone_shared_blanked", Original: "9829012345",
			RecordID: "0197a2c0-0000-7000-8000-000000000009"}}},
		"C2": {State: bulkimport.StateIncomplete, Notes: []completeness.Note{{Field: "phone", Code: "phone_shared_blanked", Original: "9829012345",
			Ref: &completeness.NoteRef{Kind: "customers", SourceKey: "C1"}}}},
	}}
	path := filepath.Join(t.TempDir(), "synthetic-v1.result.xlsx")
	_, err := run.Import(t.Context(), l, &workbook.Book{Sheets: []workbook.SheetData{customers}},
		run.Options{FileName: "synthetic-v1.xlsx", Out: &bytes.Buffer{}, ResultPath: path})
	require.NoError(t, err)
	rows := resultRows(t, path, "Customers")
	require.Equal(t, `phone: phone_shared_blanked (was "9829012345") (record 0197a2c0-0000-7000-8000-000000000009)`, cellOf(rows, 1, "Notes from LeadKart"))
	require.Equal(t, `phone: phone_shared_blanked (was "9829012345") (customers C1)`, cellOf(rows, 2, "Notes from LeadKart"))
}
