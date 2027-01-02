package tablehttp_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/api"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

var reportColumns = []tablehttp.Column[row]{
	{
		ColumnMeta: tablehttp.ColumnMeta{Key: "customer", Label: "Customer", Kind: tablehttp.KindText, Priority: 1},
		Value:      func(r row) tablehttp.Cell { return tablehttp.Text(r.name) },
	},
	{
		ColumnMeta: tablehttp.ColumnMeta{Key: "taxable_paise", Label: "Taxable value", Kind: tablehttp.KindMoney, Total: true, Priority: 2},
		Value:      func(r row) tablehttp.Cell { return tablehttp.Money(r.paise) },
	},
}

func orderRef(r row) *tablehttp.Ref {
	if r.name == "" {
		return nil
	}
	return &tablehttp.Ref{Kind: "order", ID: "0190f3a1-0000-7000-8000-000000000001"}
}

// report answers the screen of an ungrouped report of rows.
func report(t *testing.T, rows []row) (int, map[string]any) {
	t.Helper()
	x := definedReport(t)
	x.Rows = func(context.Context, string) ([]row, error) { return rows, nil }
	x.Ref, x.Dimensions = orderRef, nil
	ex := tablehttp.NewExporter(slog.New(slog.DiscardHandler), func() time.Time { return time.Date(2026, 12, 1, 4, 30, 0, 0, time.UTC) })
	w := httptest.NewRecorder()
	x.Screen(ex).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r?from=2026-11-01&to=2026-11-30", nil))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return w.Code, body
}

func TestReportScreen_EnvelopeAndTotals(t *testing.T) {
	t.Parallel()
	status, body := report(t, []row{{name: "Asha Traders", paise: 100}, {paise: 250}})
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "sales-register", body["key"])
	assert.Equal(t, "Sales register", body["title"])
	assert.Equal(t, map[string]any{"from": "2026-11-01", "to": "2026-11-30"}, body["period"])
	assert.Equal(t, "2026-12-01T04:30:00Z", body["generated_at"])
	assert.Equal(t, []any{
		map[string]any{"key": "customer", "label": "Customer", "kind": "text", "total": false, "priority": 1.0, "sortable": true},
		map[string]any{"key": "taxable_paise", "label": "Taxable value", "kind": "money", "total": true, "priority": 2.0, "sortable": true},
	}, body["columns"])
	assert.Equal(t, []any{
		map[string]any{"customer": "Asha Traders", "taxable_paise": 100.0, "ref": map[string]any{"kind": "order", "id": "0190f3a1-0000-7000-8000-000000000001"}},
		map[string]any{"customer": "", "taxable_paise": 250.0},
	}, body["rows"])
	assert.Equal(t, map[string]any{"taxable_paise": 350.0}, body["totals"])
	assert.InEpsilon(t, 2.0, body["row_count"], 0)
	assert.Equal(t, false, body["has_more"])
}

func TestReportScreen_NoRowsIsAnEmptyListAndZeroTotals(t *testing.T) {
	t.Parallel()
	status, body := report(t, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []any{}, body["rows"])
	assert.Equal(t, map[string]any{"taxable_paise": 0.0}, body["totals"])
}

func TestReportScreen_OverTheCapRefuses(t *testing.T) {
	t.Parallel()
	status, body := report(t, make([]row, reportperiod.MaxReportRows+1))
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "report_too_large", body["error"])
	assert.InEpsilon(t, 5000.0, body["max_rows"], 0)
	assert.NotContains(t, body, "rows")
}

func TestReportSchema_MatchesTheEnvelope(t *testing.T) {
	t.Parallel()
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(api.OpenAPIYAML, &doc))
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	_, body := report(t, []row{{name: "Asha Traders", paise: 100}, {paise: 250}})
	validate(t, schemas, map[string]any{"$ref": "#/components/schemas/Report"}, body, "report")
}

// validate checks value against the part of JSON Schema the Report schemas use.
func validate(t *testing.T, schemas, schema map[string]any, value any, at string) {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		target, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		require.True(t, ok, "%s: no schema %s", at, ref)
		validate(t, schemas, target, value, at)
		return
	}
	if enum, ok := schema["enum"].([]any); ok {
		assert.True(t, slices.Contains(enum, value), "%s: %v not in %v", at, value, enum)
	}
	switch schema["type"] {
	case "object":
		object, ok := value.(map[string]any)
		require.True(t, ok, "%s: want an object, got %T", at, value)
		required, _ := schema["required"].([]any)
		for _, key := range required {
			assert.Contains(t, object, key, "%s: missing", at)
		}
		properties, _ := schema["properties"].(map[string]any)
		for key, v := range object {
			property, ok := properties[key].(map[string]any)
			if !ok {
				property, ok = schema["additionalProperties"].(map[string]any)
			}
			if !ok {
				assert.NotEqual(t, false, schema["additionalProperties"], "%s: undeclared member %q", at, key)
				continue
			}
			validate(t, schemas, property, v, at+"."+key)
		}
	case "array":
		array, ok := value.([]any)
		require.True(t, ok, "%s: want an array, got %T", at, value)
		items, ok := schema["items"].(map[string]any)
		require.True(t, ok, "%s: array schema without items", at)
		for _, v := range array {
			validate(t, schemas, items, v, at+"[]")
		}
	case "string":
		assert.IsType(t, "", value, at)
	case "boolean":
		assert.IsType(t, false, value, at)
	case "integer":
		n, ok := value.(float64)
		assert.True(t, ok && n == float64(int64(n)), "%s: want an integer, got %v", at, value)
	case nil:
		// A cell: whatever its column's kind says.
	default:
		t.Fatalf("%s: unhandled schema type %v", at, schema["type"])
	}
}
