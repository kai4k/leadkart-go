package completenesshttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
)

func TestWriteProblem_Answers422MissingField(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	err := fmt.Errorf("ship: %w", &completeness.MissingError{
		Kind: completeness.KindProduct, RecordID: "p1", RecordName: "NEMOCIN 500 INJ", Field: "hsn_code",
		Action: completeness.ActionInvoicing, Path: "items[2].product_id",
	})
	require.True(t, completenesshttp.WriteProblem(rec, err))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	var body struct {
		Type    string `json:"type"`
		Status  int    `json:"status"`
		Error   string `json:"error"`
		Message string `json:"message"`
		Missing struct {
			Kind       string `json:"kind"`
			RecordID   string `json:"record_id"`
			RecordName string `json:"record_name"`
			Field      string `json:"field"`
			Action     string `json:"action"`
		} `json:"missing"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, completenesshttp.ErrCodeMissingField, body.Error)
	require.Equal(t, "missing_field", body.Error)
	require.Equal(t, http.StatusUnprocessableEntity, body.Status)
	require.Equal(t, "https://leadkart.api/errors/missing_field", body.Type)
	require.NotEmpty(t, body.Message)
	require.Equal(t, "product", body.Missing.Kind)
	require.Equal(t, "p1", body.Missing.RecordID)
	require.Equal(t, "NEMOCIN 500 INJ", body.Missing.RecordName)
	require.Equal(t, "hsn_code", body.Missing.Field)
	require.Equal(t, "invoicing", body.Missing.Action)
	require.Equal(t, map[string][]string{"items[2].product_id": {"missing_field"}}, body.Errors)
}

func TestWriteProblem_NoPathNoErrors(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.True(t, completenesshttp.WriteProblem(rec, &completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: "b1", RecordName: "NB24", Field: "expiry_date", Action: completeness.ActionSelling,
	}))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	_, hasErrors := body["errors"]
	require.False(t, hasErrors)
	require.Equal(t, "missing_field", body["error"])
}

func TestWriteProblem_FalseForAnotherError(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.False(t, completenesshttp.WriteProblem(rec, errors.New("boom")))
	require.False(t, completenesshttp.WriteProblem(rec, nil))
	require.Equal(t, 0, rec.Body.Len())
}
