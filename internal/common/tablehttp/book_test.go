package tablehttp_test

import (
	"bytes"
	"context"
	"errors"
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

func bookOf(sheets ...tablehttp.BookSheet) tablehttp.BookLoader {
	return func(context.Context, int) ([]tablehttp.BookSheet, error) { return sheets, nil }
}

func TestRunBook_OneSheetEach(t *testing.T) {
	t.Parallel()
	meta := []tablehttp.ColumnMeta{{Key: "qty", Label: "Qty", Kind: tablehttp.KindQuantity, Total: true, Priority: 1}}
	load := bookOf(
		tablehttp.BookSheet{Name: "B2B", Columns: meta, Rows: [][]tablehttp.Cell{{tablehttp.Quantity(3)}}, Totals: true},
		tablehttp.BookSheet{Name: "HSN", Columns: meta},
	)
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/export", nil)
	tablehttp.RunBook(exporter(1), rec, req, tablehttp.Book{Stem: "gstr1", List: exportList}, load, 330, n.note)

	require.Equal(t, http.StatusOK, rec.Code)
	f := workbook(t, rec.Body.Bytes())
	assert.Equal(t, []string{"B2B", "HSN"}, f.GetSheetList())
	assert.Equal(t, "3", cell(t, f, "B2B", "A2"))
	assert.Equal(t, "Qty", cell(t, f, "HSN", "A1"))
	require.Len(t, n, 1)
	assert.Equal(t, 1, n[0].Rows)
	assert.Equal(t, tablehttp.FormatXLSX, n[0].Format)
}

func TestRunBook_OverTheXLSXCapRefusesBeforeAnyByte(t *testing.T) {
	t.Parallel()
	var asked int
	load := func(_ context.Context, limit int) ([]tablehttp.BookSheet, error) {
		asked = limit
		return []tablehttp.BookSheet{
			{Name: "A", Rows: make([][]tablehttp.Cell, tablehttp.MaxXLSXRows)},
			{Name: "B", Rows: make([][]tablehttp.Cell, 1)},
		}, nil
	}
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x/export", nil)
	tablehttp.RunBook(exporter(1), rec, req, tablehttp.Book{Stem: "gstr1"}, load, 330, n.note)

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Equal(t, tablehttp.MaxXLSXRows+1, asked)
	assert.InDelta(t, tablehttp.MaxXLSXRows, problem(t, rec.Body.Bytes())["max_rows"], 0)
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
}

func TestRun_XLSXHasALowerCapThanCSV(t *testing.T) {
	t.Parallel()
	rec, _ := run(t, "/x/export?format=xlsx", exportSpec(), count(tablehttp.MaxXLSXRows+1), walkOf())

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	p := problem(t, rec.Body.Bytes())
	assert.Equal(t, "export_too_large", p["error"])
	assert.InDelta(t, 50_000, p["max_rows"], 0)
	assert.Contains(t, p["detail"], "download CSV")

	rec, _ = run(t, exportTarget, exportSpec(), count(tablehttp.MaxXLSXRows+1), walkOf())
	assert.Equal(t, http.StatusOK, rec.Code, "CSV keeps the higher cap")
}

var itcFile = tablehttp.File{Name: "itc.csv", ContentType: "text/csv; charset=utf-8", Format: tablehttp.FormatCSV, List: exportList}

func send(t *testing.T, ex *tablehttp.Exporter, method string, f tablehttp.File,
	load func(context.Context, int) (string, int, error),
) (*httptest.ResponseRecorder, notes) {
	t.Helper()
	var n notes
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), method, "/x/export?status=new", nil)
	tablehttp.SendFile(ex, rec, req, f, load, func(_ context.Context, w io.Writer, data string) (int, error) {
		_, err := io.WriteString(w, data)
		return 1, err
	}, n.note)
	return rec, n
}

func TestSendFile_LoadsThenWrites(t *testing.T) {
	t.Parallel()
	var asked int
	var deadline bool
	rec, n := send(t, exporter(1), http.MethodGet, itcFile, func(ctx context.Context, limit int) (string, int, error) {
		asked = limit
		_, deadline = ctx.Deadline()
		return "a,b\r\n", 1, nil
	})

	assert.Equal(t, tablehttp.MaxExportRows+1, asked)
	assert.True(t, deadline, "the load is under the export deadline")
	assert.Equal(t, "a,b\r\n", rec.Body.String())
	assert.Equal(t, `attachment; filename="itc.csv"`, rec.Header().Get("Content-Disposition"))
	require.Len(t, n, 1)
	assert.Equal(t, tablehttp.Outcome{Format: tablehttp.FormatCSV, Rows: 1, Params: map[string]string{"status": "new"}}, n[0])
}

func TestSendFile_LoadsOnlyInsideASlot(t *testing.T) {
	t.Parallel()
	ex := exporter(1)
	entered, release := make(chan struct{}), make(chan struct{})
	first := make(chan struct{})
	go func() {
		defer close(first)
		send(t, ex, http.MethodGet, itcFile, func(context.Context, int) (string, int, error) {
			close(entered)
			<-release
			return "x", 1, nil
		})
	}()
	<-entered

	loaded := false
	rec, _ := send(t, ex, http.MethodGet, itcFile, func(context.Context, int) (string, int, error) {
		loaded = true
		return "x", 1, nil
	})
	close(release)
	<-first

	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.False(t, loaded)
}

func TestSendFile_RefusesMoreRowsThanTheCap(t *testing.T) {
	t.Parallel()
	rec, n := send(t, exporter(1), http.MethodGet, itcFile, func(context.Context, int) (string, int, error) {
		return "x", tablehttp.MaxExportRows + 1, nil
	})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Empty(t, rec.Header().Get("Content-Disposition"))
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
}

func TestSendFile_AFailedLoadIsAnsweredByTheModule(t *testing.T) {
	t.Parallel()
	failed := func(context.Context, int) (string, int, error) { return "", 0, errors.New("db down") }

	rec, n := send(t, exporter(1), http.MethodGet, itcFile, failed)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "db down")
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)

	own := itcFile
	own.Fail = func(w http.ResponseWriter, _ *http.Request, err error) { http.Error(w, err.Error(), http.StatusTeapot) }
	rec, _ = send(t, exporter(1), http.MethodGet, own, failed)
	assert.Equal(t, http.StatusTeapot, rec.Code)
}

func TestSendFile_HeadReadsNothing(t *testing.T) {
	t.Parallel()
	loaded := false
	rec, n := send(t, exporter(1), http.MethodHead, itcFile, func(context.Context, int) (string, int, error) {
		loaded = true
		return "x", 1, nil
	})

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, http.MethodGet, rec.Header().Get("Allow"))
	assert.False(t, loaded)
	require.Len(t, n, 1)
	assert.True(t, n[0].Refused)
}
