package tablehttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

const exportTarget = "/api/v1/crm/leads/export?format=csv"

var exportList = &listquery.ListSpec{Key: "crm.leads", Filters: []string{"q", "status", "assignee"}}

func exportSpec() tablehttp.Export[row] {
	text := column("name", tablehttp.KindText, false)
	text.Label = "Name"
	text.Value = func(r row) tablehttp.Cell { return tablehttp.Text(r.name) }
	money := column("amount_paise", tablehttp.KindMoney, true)
	money.Label = "Amount"
	day := column("day", tablehttp.KindDate, false)
	day.Label = "Day"
	day.Value = func(row) tablehttp.Cell { return tablehttp.Date(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)) }
	return tablehttp.Export[row]{
		Stem: "leads", Sheet: "Leads", List: exportList, TextParams: []string{"q"},
		Columns: []tablehttp.Column[row]{text, money, day},
	}
}

func count(n int) tablehttp.Probe {
	return func(context.Context, int) (int, error) { return n, nil }
}

func walkOf(rows ...row) tablehttp.Walk[row] {
	return func(_ context.Context, yield func(row) bool) error {
		for _, r := range rows {
			if !yield(r) {
				break
			}
		}
		return nil
	}
}

type notes []tablehttp.Outcome

func (n *notes) note(_ context.Context, o tablehttp.Outcome) { *n = append(*n, o) }

func problem(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p))
	return p
}

func exporter() *tablehttp.Exporter {
	return tablehttp.NewExporter(slog.New(slog.DiscardHandler), func() time.Time { return time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC) })
}

// asks is a [tablehttp.Requester] that answers err, and remembers the asks.
type asks struct {
	err     error
	formats []tablehttp.Format
}

func (a *asks) Request(_ context.Context, _, _ string, format tablehttp.Format, _ url.Values) (string, error) {
	a.formats = append(a.formats, format)
	return "id-1", a.err
}

func accept(t *testing.T, target string, req *asks, probe tablehttp.Probe) (*httptest.ResponseRecorder, notes) {
	t.Helper()
	var n notes
	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, nil)
	exporter().Accept(rec, r, req, tablehttp.AcceptSpec{
		Route: "POST /api/v1/crm/leads/export", Name: "Leads", Formats: []tablehttp.Format{tablehttp.FormatCSV, tablehttp.FormatXLSX},
		List: exportList, TextParams: []string{"q"}, Probe: probe, Note: n.note,
	})
	return rec, n
}

func TestAccept_AnswersTheIDAndNotesTheAsk(t *testing.T) {
	t.Parallel()
	req := &asks{}
	rec, n := accept(t, exportTarget+"&q=Asha+Rao&status=new&foo=1", req, count(2))

	require.Equal(t, http.StatusAccepted, rec.Code)
	assert.JSONEq(t, `{"id":"id-1"}`, rec.Body.String())
	assert.Equal(t, []tablehttp.Format{tablehttp.FormatCSV}, req.formats)
	assert.Equal(t, notes{{Format: tablehttp.FormatCSV, Params: map[string]string{"q": "set", "status": "new"}}}, n)
}

func TestAccept_OverTheCapRefusesBeforeARequestIsStored(t *testing.T) {
	t.Parallel()
	for format, rowCap := range map[string]int{"csv": tablehttp.MaxExportRows, "xlsx": tablehttp.MaxXLSXRows} {
		req := &asks{}
		var asked int
		rec, n := accept(t, "/x/export?format="+format, req, func(_ context.Context, limit int) (int, error) {
			asked = limit
			return limit, nil
		})

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, format)
		assert.Equal(t, rowCap+1, asked, format)
		assert.Empty(t, req.formats, format)
		p := problem(t, rec.Body.Bytes())
		assert.Equal(t, "export_too_large", p["error"], format)
		assert.InDelta(t, rowCap, p["max_rows"], 0, format)
		require.Len(t, n, 1, format)
		assert.True(t, n[0].Refused, format)
	}
}

func TestAccept_Refusals(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		target, code string
		status       int
		req          *asks
		probe        tablehttp.Probe
	}{
		"no format":      {target: "/x/export", req: &asks{}, status: 400, code: "invalid_format"},
		"wrong format":   {target: "/x/export?format=pdf", req: &asks{}, status: 400, code: "invalid_format"},
		"failed probe":   {target: exportTarget, req: &asks{}, status: 500, code: "internal_error", probe: func(context.Context, int) (int, error) { return 0, errors.New("db down") }},
		"probe refusal":  {target: exportTarget, req: &asks{}, status: 400, code: "bad_filter", probe: func(context.Context, int) (int, error) { return 0, &tablehttp.Refusal{Status: 400, Code: "bad_filter"} }},
		"pending limit":  {target: exportTarget, req: &asks{err: tablehttp.ErrPendingLimit}, status: 429, code: "export_pending_limit"},
		"failed request": {target: exportTarget, req: &asks{err: errors.New("db down")}, status: 500, code: "internal_error"},
	} {
		rec, n := accept(t, c.target, c.req, c.probe)

		require.Equal(t, c.status, rec.Code, name)
		assert.Equal(t, c.code, problem(t, rec.Body.Bytes())["error"], name)
		assert.NotContains(t, rec.Body.String(), "db down", name)
		require.Len(t, n, 1, name)
		assert.True(t, n[0].Refused, name)
	}
}

func write(t *testing.T, format tablehttp.Format, spec tablehttp.Export[row], walk tablehttp.Walk[row]) (string, int) {
	t.Helper()
	var out bytes.Buffer
	n, err := tablehttp.WriteList(t.Context(), &out, format, spec, walk)
	require.NoError(t, err)
	return out.String(), n
}

func TestWrite_CSVHasBOMHeaderAndFormattedCells(t *testing.T) {
	t.Parallel()
	body, n := write(t, tablehttp.FormatCSV, exportSpec(), walkOf(row{name: "Asha", paise: 123450}))

	assert.Equal(t, "\uFEFFName,Amount,Day\r\nAsha,1234.50,2026-11-03\r\n", body)
	assert.Equal(t, 1, n)
}

func TestWrite_NeutralisesFormulaCells(t *testing.T) {
	t.Parallel()
	body, _ := write(t, tablehttp.FormatCSV, exportSpec(), walkOf(row{name: `=HYPERLINK("x")`, paise: -5}))

	assert.Contains(t, body, `"'=HYPERLINK(""x"")",-0.05`, "a negative amount stays a number")
}

// Rows added between the probe and the walk must not be dropped from a file that looks whole.
func TestWrite_AListPastTheCapFails(t *testing.T) {
	t.Parallel()
	for format, rowCap := range map[tablehttp.Format]int{tablehttp.FormatCSV: tablehttp.MaxExportRows, tablehttp.FormatXLSX: tablehttp.MaxXLSXRows} {
		n, err := tablehttp.WriteList(t.Context(), io.Discard, format, exportSpec(), func(_ context.Context, yield func(row) bool) error {
			for range rowCap + 1 {
				if !yield(row{}) {
					break
				}
			}
			return nil
		})

		require.Error(t, err, format)
		assert.Equal(t, rowCap, n, format)
	}
}

func TestWrite_XLSXHasTypedCellsFrozenHeaderAndTotals(t *testing.T) {
	t.Parallel()
	spec := exportSpec()
	spec.Totals = true
	body, n := write(t, tablehttp.FormatXLSX, spec, walkOf(row{name: `=HYPERLINK("x")`, paise: 123450}, row{name: "Asha", paise: 50}))
	assert.Equal(t, 2, n)
	f := workbook(t, []byte(body))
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

func TestAuditParams_NeverKeepsFreeText(t *testing.T) {
	t.Parallel()
	list := &listquery.ListSpec{Filters: []string{"q", "phone", "id", "from", "status", "city", "long", "team", "two"}}
	q := url.Values{
		"q": {"ravi"}, "phone": {"9812345678"}, "id": {"0198c2a1-7b1e-7cc3-9d0a-2f6e5b4a1c90"},
		"from": {"2026-04-01"}, "status": {"new"}, "city": {"New Delhi"}, "long": {strings.Repeat("a", 33)},
		"team": {""}, "two": {"a", "b"}, "sort": {"created_at:desc"}, "cursor": {"abc"},
	}

	assert.Equal(t, map[string]string{
		"q": "set", "phone": "set", "id": "0198c2a1-7b1e-7cc3-9d0a-2f6e5b4a1c90", "from": "2026-04-01",
		"status": "new", "city": "set", "long": "set", "two": "set", "sort": "created_at:desc",
	}, tablehttp.AuditParams(q, list, nil), "q and phone are free text whether the caller names them or not")
	assert.Equal(t, map[string]string{"status": "set"},
		tablehttp.AuditParams(url.Values{"status": {"new"}}, list, []string{"status"}))
}

func bookOf(sheets ...tablehttp.BookSheet) tablehttp.BookLoader {
	return func(context.Context, int) ([]tablehttp.BookSheet, error) { return sheets, nil }
}

func TestWriteBook_OneSheetEach(t *testing.T) {
	t.Parallel()
	meta := []tablehttp.ColumnMeta{{Key: "qty", Label: "Qty", Kind: tablehttp.KindQuantity, Total: true, Priority: 1}}
	var out bytes.Buffer
	n, err := exporter().WriteBook(t.Context(), &out, bookOf(
		tablehttp.BookSheet{Name: "B2B", Columns: meta, Rows: [][]tablehttp.Cell{{tablehttp.Quantity(3)}}, Totals: true},
		tablehttp.BookSheet{Name: "HSN", Columns: meta},
	))

	require.NoError(t, err)
	assert.Equal(t, 1, n)
	f := workbook(t, out.Bytes())
	assert.Equal(t, []string{"B2B", "HSN"}, f.GetSheetList())
	assert.Equal(t, "3", cell(t, f, "B2B", "A2"))
	assert.Equal(t, "Qty", cell(t, f, "HSN", "A1"))
}

func TestWriteBook_OverTheCapFails(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	_, err := exporter().WriteBook(t.Context(), &out, bookOf(
		tablehttp.BookSheet{Name: "A", Rows: make([][]tablehttp.Cell, tablehttp.MaxXLSXRows)},
		tablehttp.BookSheet{Name: "B", Rows: make([][]tablehttp.Cell, 1)},
	))

	require.Error(t, err)
	assert.Zero(t, out.Len())
}

func TestWriteFile_LoadsThenWritesUnlessOverTheCap(t *testing.T) {
	t.Parallel()
	for rows, ok := range map[int]bool{1: true, tablehttp.MaxExportRows + 1: false} {
		var out bytes.Buffer
		var asked int
		_, err := tablehttp.WriteFile(t.Context(), &out, tablehttp.FormatCSV, func(_ context.Context, limit int) (string, int, error) {
			asked = limit
			return "a,b", rows, nil
		}, func(_ context.Context, w io.Writer, data string) (int, error) {
			_, err := io.WriteString(w, data)
			return 1, err
		})

		assert.Equal(t, tablehttp.MaxExportRows+1, asked)
		assert.Equal(t, ok, err == nil, rows)
		assert.Equal(t, ok, out.String() == "a,b", rows)
	}
}

func TestDownload_SetsTheFileHeaders(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	name := exporter().FileName("leads", tablehttp.FormatCSV, 330)
	tablehttp.Download(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil), name,
		tablehttp.ContentType(tablehttp.FormatCSV), strings.NewReader("a"))

	assert.Equal(t, "a", rec.Body.String())
	assert.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="leads-2026-12-01.csv"`, rec.Header().Get("Content-Disposition"), "the IST business day")
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}

// A list with no count of its own is counted by walking its own pages, which the list clamps.
func TestListExportHandler_RefusesAnOverCapListWithoutItsOwnCount(t *testing.T) {
	t.Parallel()
	x := tablehttp.ListExport[int, string]{
		Route: "POST /x/export", Name: "X", Stem: "x", Note: func(context.Context, tablehttp.Outcome) {},
		Request: func(_ http.ResponseWriter, r *http.Request) (string, bool) { return r.URL.Query().Get("cursor"), true },
		Page: func(_ context.Context, cursor string) ([]int, string, error) {
			page, _ := strconv.Atoi(cursor)
			if page == tablehttp.MaxExportRows/200 {
				return []int{0}, "", nil // one row over the cap
			}
			return make([]int, 200), strconv.Itoa(page + 1), nil
		},
	}
	req := &asks{}
	rec := httptest.NewRecorder()
	x.Handler(exporter(), req).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x/export?format=csv", nil))
	require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	require.Less(t, rec.Code, 500, rec.Body.String())
	require.Empty(t, req.formats, "nothing is stored")
}
