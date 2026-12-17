package ports

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// Plan 2 T3 review I1: a write-off (posted or approved) on an order whose invoice is issued but whose receivable has
// not opened yet is a retryable 409 receivable_opening, not 409 no_invoice; an order with no invoice stays no_invoice.
func TestMapApproval_ReceivableOpeningIsItsOwnCode(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for err, want := range map[error]string{
		receivable.ErrOpening:      "receivable_opening",
		command.ErrInvoiceNotFound: "no_invoice",
	} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			mapApproval(rec, log, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), fmt.Errorf("orders post_write_off: %w", err), "post write-off")
			require.Equal(t, http.StatusConflict, rec.Code)
			var body struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, want, body.Error)
		})
	}
}
