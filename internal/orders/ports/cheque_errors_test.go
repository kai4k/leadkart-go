package ports

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// I3: a bounced cheque re-presented while an order it pays is cancelled is 409 cheque_order_cancelled (re-allocate it
// first), not the 422 of an allocation to another customer's order.
func TestMapChequeError_ARepresentationOntoACancelledOrder(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/cheques/x/represent", nil)
	mapChequeError(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, "represent cheque",
		fmt.Errorf("orders represent_cheque: %w", command.ErrChequeOrderCancelled))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"cheque_order_cancelled"`)
}
