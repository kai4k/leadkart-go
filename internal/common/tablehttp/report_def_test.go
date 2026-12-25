package tablehttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

var (
	sealReportSpec   sync.Once
	sealedReportSpec *listquery.ListSpec
)

// definedReport reads two customers in November and one, gone since, the month before.
func definedReport(t *testing.T) tablehttp.Report[row, string] {
	t.Helper()
	spec := &listquery.ListSpec{
		Key: "reports.tablehttp-test", Route: "GET /r",
		Sorts:   tablehttp.ReportSorts(reportColumns),
		Filters: []string{"from", "to", "group", "compare"},
	}
	// The seal is process-wide: a second seal of the same spec is refused, so parallel tests share it.
	sealReportSpec.Do(func() { require.NoError(t, listquery.Seal(spec)); sealedReportSpec = spec })
	return tablehttp.Report[row, string]{
		ListExport: tablehttp.ListExport[row, string]{
			Route: "GET /r", Name: "Sales register", Stem: "sales-register", Spec: sealedReportSpec, Totals: true,
			Note:    func(context.Context, tablehttp.Outcome) {},
			Request: func(_ http.ResponseWriter, r *http.Request) (string, bool) { return r.URL.Query().Get("from"), true },
			Count:   func(context.Context, string, int) (int, error) { return 0, nil },
			Page:    func(context.Context, string) ([]row, string, error) { return nil, "", nil },
			Offset:  func(context.Context) (int, error) { return 330, nil },
			Columns: func(int) []tablehttp.Column[row] { return reportColumns },
		},
		Rows: func(_ context.Context, from string) ([]row, error) {
			if from == "2026-10-02" {
				return []row{{name: "Asha", paise: 50}, {name: "Gone", paise: 10}}, nil
			}
			return []row{{name: "Asha", paise: 100}, {name: "Bala", paise: 400}, {name: "Asha", paise: 20}}, nil
		},
		Dimensions: []tablehttp.Dimension[row]{{
			Key: "buyer", Label: "Buyer", IDName: "customer_id",
			Value: func(r row) (string, string) { return r.name, r.name },
		}},
	}
}

func screen(t *testing.T, query string) (int, map[string]any) {
	t.Helper()
	ex := tablehttp.NewExporter(slog.New(slog.DiscardHandler), time.Now)
	w := httptest.NewRecorder()
	definedReport(t).Screen(ex).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r?from=2026-11-01&to=2026-11-30"+query, nil))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return w.Code, body
}

func TestReportScreen_GroupsComparesAndSorts(t *testing.T) {
	t.Parallel()
	status, body := screen(t, "&group=buyer&compare=previous_period&sort=taxable_paise:desc")
	require.Equal(t, http.StatusOK, status, body)
	rows, ok := body["rows"].([]any)
	require.True(t, ok)
	require.Len(t, rows, 3)
	assert.Equal(t, map[string]any{
		"key": "Asha", "ids": map[string]any{"customer_id": "Asha"}, "buyer": "Asha", "taxable_paise": 120.0,
		"compare": map[string]any{"taxable_paise": 50.0}, "delta": map[string]any{"taxable_paise": 70.0},
		"delta_bps": map[string]any{"taxable_paise": 14000.0},
	}, rows[1])
	first, ok := rows[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"taxable_paise": nil}, first["delta_bps"], "nothing before has no ratio")
	last, ok := rows[2].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Gone", last["buyer"], "a group only the previous period has is kept")
	assert.Equal(t, map[string]any{"taxable_paise": 520.0}, body["totals"])
	assert.Equal(t, map[string]any{"taxable_paise": 60.0}, body["compare_totals"])
	assert.Equal(t, map[string]any{"from": "2026-10-02", "to": "2026-10-31"}, body["compare_period"])
}

func TestReportScreen_PlainHasEveryRowAndColumn(t *testing.T) {
	t.Parallel()
	status, body := screen(t, "")
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, body["rows"], 3)
	assert.Len(t, body["columns"], 2)
	assert.Equal(t, []any{map[string]any{"key": "buyer", "label": "Buyer"}}, body["dimensions"])
	assert.NotContains(t, body, "compare_totals")
}

func TestReportScreen_Refusals(t *testing.T) {
	t.Parallel()
	for query, code := range map[string]string{
		"&group=nope":                    tablehttp.CodeInvalidGroup,
		"&compare=previous_year":         tablehttp.CodeCompareNotSupported,
		"&group=buyer&compare=last_week": tablehttp.CodeInvalidCompare,
		"&sort=nope:asc":                 listquery.CodeInvalidSort,
		"&group=buyer&sort=customer:asc": listquery.CodeInvalidSort,
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			status, body := screen(t, query)
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, code, body["error"])
		})
	}
}

func TestReportBuilder_PrintsTheGroupedTable(t *testing.T) {
	t.Parallel()
	var printed reportperiod.Printout
	ex := tablehttp.NewExporter(slog.New(slog.DiscardHandler), time.Now).
		WithPrinter(func(_ context.Context, p reportperiod.Printout) ([]byte, error) {
			printed = p
			return []byte("%PDF"), nil
		})
	asked := url.Values{"from": {"2026-11-01"}, "to": {"2026-11-30"}, "group": {"buyer"}, "compare": {"previous_period"}}
	var file bytes.Buffer
	built, err := definedReport(t).Builder(ex).Build(t.Context(), tablehttp.FormatPDF, asked, &file)
	require.NoError(t, err)
	assert.Equal(t, "%PDF", file.String())
	assert.Equal(t, 3, built.Rows)
	require.Len(t, printed.Columns, 4)
	assert.Equal(t, "Taxable value change", printed.Columns[3].Label)
	assert.Equal(t, []string{"Total", "5.20", "0.60", "4.60"}, printed.Totals)

	_, err = definedReport(t).Builder(ex).Build(t.Context(), tablehttp.FormatCSV, asked, io.Discard)
	require.NoError(t, err)
}
