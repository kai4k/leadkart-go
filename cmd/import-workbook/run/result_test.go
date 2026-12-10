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
