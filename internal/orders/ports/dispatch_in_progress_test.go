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

// X4E-3: cancelling an order a dispatch attempt holds is 409 order_dispatch_in_progress, not the generic
// invalid_state_transition.
func TestMapOrderMutation_CancelWhileDispatchingIs409(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/cancel", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
		fmt.Errorf("orders cancel_order: %w", order.ErrDispatchInProgress), "cancel order")

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "order_dispatch_in_progress")
}
