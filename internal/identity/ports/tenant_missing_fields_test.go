package ports

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// The company names its gaps the way every record does (preflight M3): each field with what it blocks.
func TestTenantDto_NamesItsGaps(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(projectViewToDto(query.TenantView{MissingFields: []string{"gstin", "phone"}}))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{
		map[string]any{"field": "gstin", "blocks": []any{"quoting", "invoicing", "purchasing"}},
		map[string]any{"field": "phone", "blocks": []any{}},
	}, got["missing_fields"])

	raw, err = json.Marshal(projectViewToDto(query.TenantView{}))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"missing_fields":[],"incomplete":false`)
}
