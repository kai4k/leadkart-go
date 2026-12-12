package ports

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

func retryRequest(t *testing.T, body string, commandID string) *http.Request {
	t.Helper()
	r := importRequest(t, http.MethodPost, "/api/v1/inventory/products/bulk/retry", body, uuid.NewString(), permission.IdentityPermissions.Inventory.Catalog.Import)
	if commandID != "" {
		r.Header.Set("X-Command-Id", commandID)
	}
	return r
}

func TestInventoryHTTP_RetryAnswersTheLandedRow(t *testing.T) {
	t.Parallel()
	rowID, importID := uuid.New(), uuid.New()
	var got command.RetryHeldCommand
	h := handleRetryHeld(discardLog(), "retry", func(_ context.Context, cmd command.RetryHeldCommand) (command.RetryHeldResult, error) {
		got = cmd
		return command.RetryHeldResult{ImportID: importID, RowID: rowID, Row: bulkimport.Landed{State: bulkimport.StateCreated, ID: "p1", SourceKey: "K1"}}, nil
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, retryRequest(t, `{"row_id":"`+rowID.String()+`","version":3}`, uuid.NewString()))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"import_id":"`+importID.String()+`","row_id":"`+rowID.String()+`","result":{"index":0,"source_key":"K1","state":"created","id":"p1"}}`, rec.Body.String())
	require.Equal(t, rowID, got.RowID)
	require.EqualValues(t, 3, got.Version)
	require.NotEqual(t, uuid.Nil, got.CommandID)
	require.Equal(t, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}, got.CascadeKinds)
}

func TestInventoryHTTP_RetryRefusals(t *testing.T) {
	t.Parallel()
	rowID := uuid.NewString()
	ok := `{"row_id":"` + rowID + `","version":3}`
	for _, tc := range []struct {
		name, body, commandID string
		err                   error
		status                int
		code                  string
	}{
		{"no command id", ok, "", nil, http.StatusBadRequest, bulkimport.ErrCodeCommandIDRequired},
		{"unknown member", `{"row_id":"` + rowID + `","version":3,"payload":{}}`, uuid.NewString(), nil, http.StatusBadRequest, ErrCodeInvalidBody},
		{"no version", `{"row_id":"` + rowID + `"}`, uuid.NewString(), nil, http.StatusBadRequest, ErrCodeInvalidBody},
		{"no row", `{"version":3}`, uuid.NewString(), nil, http.StatusBadRequest, ErrCodeInvalidBody},
		{"not found", ok, uuid.NewString(), command.ErrInboxRowNotFound, http.StatusNotFound, ErrCodeInboxRowNotFound},
		{"closed", ok, uuid.NewString(), command.ErrInboxRowClosed, http.StatusConflict, ErrCodeInboxRowClosed},
		{"version", ok, uuid.NewString(), command.ErrVersionConflict, http.StatusConflict, ErrCodeVersionConflict},
		{"conflict", ok, uuid.NewString(), bulkimport.ErrConflict, http.StatusConflict, bulkimport.ErrCodeConflict},
		{"payload", ok, uuid.NewString(), &command.PayloadError{Field: "name", Code: "invalid"}, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid},
	} {
		h := handleRetryHeld(discardLog(), "retry", func(context.Context, command.RetryHeldCommand) (command.RetryHeldResult, error) {
			return command.RetryHeldResult{}, tc.err
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, retryRequest(t, tc.body, tc.commandID))
		require.Equal(t, tc.status, rec.Code, tc.name+": "+rec.Body.String())
		require.Contains(t, rec.Body.String(), tc.code, tc.name)
	}
}
