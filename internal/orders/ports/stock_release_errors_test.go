package ports

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// Apply credit plan 2 T8: a confirm while the stock of a return to quotation is still being released is 409
// order_stock_release_pending.
func TestMapOrderMutation_ConfirmWhileTheStockIsReleasedIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("confirm: %w", order.ErrStockReleasePending), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_stock_release_pending"`)
}

// Apply credit plan 2 T9: a confirm of a token_paid order whose token money is gone (its receipt cancelled, its cheque
// line returned, the order's own step still on its way) is 409 order_token_withdrawn.
func TestMapOrderMutation_ConfirmOfAWithdrawnTokenIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("confirm: %w: receipt r", order.ErrTokenWithdrawn), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_token_withdrawn"`)
}

// The manual invoice of an order that is not packed any more (sent back to quotation) is 409 order_not_packed.
func TestAutoInvoice_AcksAnOrderNoLongerPacked_ManualRouteIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/invoice", nil)

	mapInvoiceOrder(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("orders invoice_order: %w: the order is quotation_approved", order.ErrNotPacked))

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), `"order_not_packed"`)
}
