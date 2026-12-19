package tablehttp_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

func workbook(t *testing.T, body []byte) *excelize.File {
	t.Helper()
	f, err := excelize.OpenReader(bytes.NewReader(body))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func cell(t *testing.T, f *excelize.File, sheet, ref string, opts ...excelize.Options) string {
	t.Helper()
	v, err := f.GetCellValue(sheet, ref, opts...)
	require.NoError(t, err)
	return v
}

func bold(t *testing.T, f *excelize.File, sheet, ref string) bool {
	t.Helper()
	id, err := f.GetCellStyle(sheet, ref)
	require.NoError(t, err)
	style, err := f.GetStyle(id)
	require.NoError(t, err)
	return style.Font != nil && style.Font.Bold
}

func TestRun_XLSXHasTypedCellsFrozenHeaderAndTotals(t *testing.T) {
	t.Parallel()
	spec := exportSpec()
	spec.Totals = true
	rec, n := run(t, "/x/export?format=xlsx", spec, count(2),
		walkOf(row{name: `=HYPERLINK("x")`, paise: 123450}, row{name: "Asha", paise: 50}))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="leads-2026-12-01.xlsx"`, rec.Header().Get("Content-Disposition"))
	require.Len(t, n, 1)
	assert.Equal(t, 2, n[0].Rows)

	f := workbook(t, rec.Body.Bytes())
	assert.Equal(t, []string{"Leads"}, f.GetSheetList())
	assert.Equal(t, "Name", cell(t, f, "Leads", "A1"))
	assert.True(t, bold(t, f, "Leads", "A1"))
	assert.Equal(t, "1234.5", cell(t, f, "Leads", "B2", excelize.Options{RawCellValue: true}), "a number, not text")
	assert.Equal(t, "1,234.50", cell(t, f, "Leads", "B2"))
	assert.Equal(t, "03-11-2026", cell(t, f, "Leads", "C2"))
	assert.Equal(t, `=HYPERLINK("x")`, cell(t, f, "Leads", "A2"), "a string cell keeps the text")
	formula, err := f.GetCellFormula("Leads", "A2")
	require.NoError(t, err)
	assert.Empty(t, formula)
	assert.Equal(t, "Total", cell(t, f, "Leads", "A4"))
	assert.Equal(t, "1,235.00", cell(t, f, "Leads", "B4"))
	assert.True(t, bold(t, f, "Leads", "B4"))
	panes, err := f.GetPanes("Leads")
	require.NoError(t, err)
	assert.True(t, panes.Freeze)
	assert.Equal(t, 1, panes.YSplit)
}

func TestRunBook_OneSheetEach(t *testing.T) {
	t.Parallel()
	meta := []tablehttp.ColumnMeta{{Key: "qty", Label: "Qty", Kind: tablehttp.KindQuantity, Total: true, Priority: 1}}
	book := tablehttp.Book{Stem: "gstr1", List: exportList, Sheets: []tablehttp.BookSheet{
		{Name: "B2B", Columns: meta, Rows: [][]tablehttp.Cell{{tablehttp.Quantity(3)}}, Totals: true},
		{Name: "HSN", Columns: meta},
	}}
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/export", nil)
	tablehttp.RunBook(exporter(1), rec, req, book, count(1), 330, n.note)

	require.Equal(t, http.StatusOK, rec.Code)
	f := workbook(t, rec.Body.Bytes())
	assert.Equal(t, []string{"B2B", "HSN"}, f.GetSheetList())
	assert.Equal(t, "3", cell(t, f, "B2B", "A2"))
	assert.Equal(t, "Qty", cell(t, f, "HSN", "A1"))
	require.Len(t, n, 1)
	assert.Equal(t, 1, n[0].Rows)
	assert.Equal(t, tablehttp.FormatXLSX, n[0].Format)
}

func TestSendFile_ProbesThenStreamsTheWriter(t *testing.T) {
	t.Parallel()
	file := tablehttp.File{Name: "itc.csv", ContentType: "text/csv; charset=utf-8", Format: tablehttp.FormatCSV, List: exportList}
	var order []string
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/export?status=new", nil)
	tablehttp.SendFile(exporter(1), rec, req, file, func(context.Context, int) (int, error) {
		order = append(order, "probe")
		return 1, nil
	}, func(_ context.Context, w io.Writer) (int, error) {
		order = append(order, "write")
		_, err := io.WriteString(w, "a,b\r\n")
		return 1, err
	}, n.note)

	assert.Equal(t, []string{"probe", "write"}, order)
	assert.Equal(t, "a,b\r\n", rec.Body.String())
	assert.Equal(t, `attachment; filename="itc.csv"`, rec.Header().Get("Content-Disposition"))
	require.Len(t, n, 1)
	assert.Equal(t, tablehttp.Outcome{Format: tablehttp.FormatCSV, Rows: 1, Params: map[string]string{"status": "new"}}, n[0])
}
