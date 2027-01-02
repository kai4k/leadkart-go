package ports

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

func TestOrderToDto_CarriesTheSplitAndTheShortageChoices(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

	dto := orderToDto(query.OrderView{
		BackorderOf:     &query.OrderRefView{ID: "p", NumberDisplay: "SO-1"},
		Backorders:      []query.OrderRefView{{ID: "c", NumberDisplay: "SO-2"}},
		Shortage:        &query.ShortageView{Choices: []string{"refuse"}, Default: "refuse"},
		ReductionReason: "batch delayed", ReducedAt: &at,
	})

	require.Equal(t, &OrderRefDto{ID: "p", NumberDisplay: "SO-1"}, dto.BackorderOf)
	require.Equal(t, []OrderRefDto{{ID: "c", NumberDisplay: "SO-2"}}, dto.Backorders)
	require.Equal(t, &OrderShortageDto{Choices: []string{"refuse"}, Default: "refuse"}, dto.Shortage)
	require.Equal(t, "batch delayed", dto.ReductionReason)
	require.Equal(t, &at, dto.ReducedAt)
}

func TestOrdersHTTP_ShortageChoiceRefusalsAreConflicts(t *testing.T) {
	t.Parallel()
	for err, code := range map[error]string{
		order.ErrShortageChoiceNotAllowed: "order_shortage_choice_not_allowed",
		order.ErrNothingAvailable:         "order_nothing_available",
	} {
		rec := httptest.NewRecorder()
		mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), err, "shortage")

		require.Equal(t, http.StatusConflict, rec.Code)
		require.Contains(t, rec.Body.String(), `"`+code+`"`)
	}
}
