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

// A kind marshals its to-fix row once: the payload as sent, and a note, never quoted, on each member
// holding U+0000, which the inbox's hold removes (Held.WithoutNUL), so the answer says what the held
// copy lost.
func TestHeldPayload_NotesTheMembersTheHoldWillStrip(t *testing.T) {
	t.Parallel()
	row := heldRow{Key: "S\x001", Name: "Nul\x00Co", Phone: "98\x0001\x00"}
	want, err := json.Marshal(row)
	require.NoError(t, err)
	payload, notes, err := bulkimport.HeldPayload(row)
	require.NoError(t, err)
	require.Equal(t, string(want), string(payload), "the payload is the row as marshalled: the hold strips")
	require.Equal(t, []completeness.Note{
		{Field: "name", Code: "invalid_characters"},
		{Field: "phone", Code: "invalid_characters"},
		{Field: "source_key", Code: "invalid_characters"},
	}, notes)
}

func TestHeldPayload_ALiteralBackslashUIsNoNUL(t *testing.T) {
	t.Parallel()
	row := heldRow{Key: "S1", Name: `Back\u0000slash <Co>`}
	want, err := json.Marshal(row)
	require.NoError(t, err)
	payload, notes, err := bulkimport.HeldPayload(row)
	require.NoError(t, err)
	require.Equal(t, string(want), string(payload))
	require.Empty(t, notes)
}

func TestWithoutNUL_ReachesNestedValuesAndMemberNames(t *testing.T) {
	t.Parallel()
	obj := map[string]any{"a": "x", "b": []any{"y\x00", map[string]any{"c\x00": "z"}}, "d\x00": json.Number("1")}
	require.Equal(t, []string{"b", "d\x00"}, bulkimport.WithoutNUL(obj))
	require.Equal(t, map[string]any{"a": "x", "b": []any{"y", map[string]any{"c": "z"}}, "d": json.Number("1")}, obj)
}

// The hold's one place: no U+0000 anywhere the inbox writes. The payload loses each (values and member
// names), the reasons' strings too; a wait on a key no ledger holds waits on nothing (stripping it
// would wait on another parent).
func TestHeld_WithoutNUL(t *testing.T) {
	t.Parallel()
	h := bulkimport.Held{SourceKey: "B1",
		Payload:    json.RawMessage(`{"source_key":"B1","product\u0000_key":"P\u00001","n":[{"x":"a\u0000"}]}`),
		Reasons:    []bulkimport.Reason{{Code: "waiting_for", Field: "product_key", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "P\x001"}, RecordID: "r\x00"}},
		WaitingFor: &bulkimport.Ref{Kind: "products", SourceKey: "P\x001"}}
	got, err := h.WithoutNUL()
	require.NoError(t, err)
	require.JSONEq(t, `{"source_key":"B1","product_key":"P1","n":[{"x":"a"}]}`, string(got.Payload))
	require.Equal(t, []bulkimport.Reason{{Code: "waiting_for", Field: "product_key", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "P1"}, RecordID: "r"}}, got.Reasons)
	require.Nil(t, got.WaitingFor)
	require.Equal(t, "P\x001", h.Reasons[0].Ref.SourceKey, "the caller's held row is not changed")

	clean := bulkimport.Held{SourceKey: "B2", Payload: json.RawMessage(`{"source_key":"B2"}`), WaitingFor: &bulkimport.Ref{Kind: "products", SourceKey: "P2"}}
	got, err = clean.WithoutNUL()
	require.NoError(t, err)
	require.Equal(t, clean, got)
}
