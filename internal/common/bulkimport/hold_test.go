package bulkimport_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

type heldRow struct {
	Key   string `json:"source_key"`
	Name  string `json:"name"`
	Phone string `json:"phone,omitzero"`
}

// The inbox keeps a to-fix row as sent, except U+0000, which no Postgres text or jsonb value holds:
// each is removed, and the member that lost one is noted, never quoted.
func TestHeldPayload_RemovesNULAndNotesTheMember(t *testing.T) {
	t.Parallel()
	payload, notes, err := bulkimport.HeldPayload(heldRow{Key: "S\x001", Name: "Nul\x00Co", Phone: "98\x0001\x00"})
	require.NoError(t, err)
	require.JSONEq(t, `{"source_key":"S1","name":"NulCo","phone":"9801"}`, string(payload))
	require.NotContains(t, string(payload), `\u0000`)
	require.Equal(t, []completeness.Note{
		{Field: "name", Code: "invalid_characters"},
		{Field: "phone", Code: "invalid_characters"},
		{Field: "source_key", Code: "invalid_characters"},
	}, notes)
}

func TestHeldPayload_KeepsARowWithoutNULAsMarshalled(t *testing.T) {
	t.Parallel()
	row := heldRow{Key: "S1", Name: `Back\u0000slash <Co>`}
	want, err := json.Marshal(row)
	require.NoError(t, err)
	payload, notes, err := bulkimport.HeldPayload(row)
	require.NoError(t, err)
	require.Equal(t, string(want), string(payload), "a literal backslash-u text is not a NUL")
	require.Empty(t, notes)
}

func TestWithoutNUL_ReachesNestedValues(t *testing.T) {
	t.Parallel()
	obj := map[string]any{"a": "x", "b": []any{"y\x00", map[string]any{"c": "z\x00"}}, "d": json.Number("1")}
	require.Equal(t, []string{"b"}, bulkimport.WithoutNUL(obj))
	require.Equal(t, map[string]any{"a": "x", "b": []any{"y", map[string]any{"c": "z"}}, "d": json.Number("1")}, obj)
}
