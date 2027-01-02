package ports

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func TestOrdersHTTP_AmendRefusals(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		quotation.ErrDiscountApprovalRequired: {http.StatusConflict, "discount_approval_required"},
		quotation.ErrProductInactive:          {http.StatusUnprocessableEntity, "product_inactive"},
		quotation.ErrInvalid:                  {http.StatusUnprocessableEntity, "validation_failed"},
	} {
		rec := httptest.NewRecorder()

		require.True(t, writeAmendRefusal(rec, err))

		require.Equal(t, want.status, rec.Code)
		require.Contains(t, rec.Body.String(), `"`+want.code+`"`)
	}
}
