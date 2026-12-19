package tablehttp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

func written(t *testing.T, r *tablehttp.Refusal) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r.Write(w)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return w.Code, body
}

func TestParsePeriod_MapsTheLeafsErrors(t *testing.T) {
	t.Parallel()
	_, refusal := tablehttp.ParsePeriod(url.Values{"to": {"2026-04-01"}})
	require.NotNil(t, refusal)
	status, body := written(t, refusal)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_period", body["error"])
	assert.Equal(t, map[string]any{"from": []any{"invalid_period"}}, body["errors"])
	assert.NotContains(t, body, "max_rows")

	_, refusal = tablehttp.ParsePeriod(url.Values{"from": {"2026-01-01"}, "to": {"2027-06-01"}})
	require.NotNil(t, refusal)
	status, body = written(t, refusal)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Equal(t, "period_too_long", body["error"])

	p, refusal := tablehttp.ParsePeriod(url.Values{"from": {"2026-04-01"}, "to": {"2026-04-30"}})
	require.Nil(t, refusal)
	assert.Equal(t, 30, p.To.Day())
}
