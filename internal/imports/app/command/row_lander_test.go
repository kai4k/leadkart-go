package command_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/imports/app/command"
)

type supplierRow struct {
	Key  string `json:"source_key"`
	Name string `json:"name"`
}

// A retried payload decodes strictly into the kind's row; what does not names its member.
func TestDecodePayloads_Strictly(t *testing.T) {
	t.Parallel()
	got, err := command.DecodePayloads[supplierRow]([]json.RawMessage{json.RawMessage(`{"source_key":"S1","name":"Medisun"}`)})
	require.NoError(t, err)
	require.Equal(t, []supplierRow{{Key: "S1", Name: "Medisun"}}, got)

	for payload, want := range map[string]command.PayloadError{
		`{"source_key":"S1","colour":"red"}`:     {Field: "colour", Code: command.CodeUnknownField},
		`{"source_key":"S1","zeta":1,"alpha":2}`: {Field: "alpha", Code: command.CodeUnknownField},
		`{"source_key":"S1","co\u0000lour":1}`:   {Field: "colour", Code: command.CodeUnknownField},
		`{"source_key":"S1","Name":"x"}`:         {Field: "Name", Code: command.CodeUnknownField},
		`{"source_key":"S1","name":7}`:           {Field: "name", Code: "invalid"},
		`[1]`:                                    {Field: command.FieldPayload, Code: "invalid"},
		`{"source_key":"S1"} {}`:                 {Field: command.FieldPayload, Code: "invalid"},
	} {
		_, err := command.DecodePayloads[supplierRow]([]json.RawMessage{json.RawMessage(payload)})
		require.ErrorIs(t, err, command.ErrPayloadInvalid, payload)
		pe, ok := errors.AsType[*command.PayloadError](err)
		require.True(t, ok, payload)
		require.Equal(t, want, *pe, payload)
	}
}
