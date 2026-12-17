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

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// Task 10: the cancel's money refusals on the wire. A field refusal is 422 validation_failed naming its field (a refund
// reference past its limit too); a refund reference another payment has is 409 payment_duplicate_reference; an invoice
// whose receivable has not opened is 409 receivable_opening; cheques still in hand for the order are 409
// order_has_cheques_in_hand listing them; a refund without the right to record payments is 403 permission_required.
func TestMapOrderMutation_CancelWithMoneyRefusals(t *testing.T) {
	t.Parallel()
	answer := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/cancel", nil)
		mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, fmt.Errorf("cancel: %w", err), "cancel order")
		return rec
	}
	var body struct {
		Error   string              `json:"error"`
		Errors  map[string][]string `json:"errors"`
		Cheques []ChequeInHandDto   `json:"cheques"`
	}
	for _, tc := range []struct {
		field, reason string
	}{{"money", "required"}, {"refund", "required"}, {"refund.method", "invalid"}, {"refund.refunded_on", "before_money"}} {
		rec := answer(&command.FieldError{Field: tc.field, Reason: tc.reason, Err: order.ErrInvalid})
		body.Errors = nil
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, "validation_failed", body.Error)
		require.Equal(t, map[string][]string{tc.field: {tc.reason}}, body.Errors)
	}

	cheque := order.ChequeRef{ID: "c1", Number: "000123", AmountPaise: 5_000, Status: "deposited"}
	rec := answer(&order.ChequesInHandError{Cheques: []order.ChequeRef{cheque}})
	require.Equal(t, http.StatusConflict, rec.Code)
	body.Cheques = nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "order_has_cheques_in_hand", body.Error)
	require.Equal(t, []ChequeInHandDto{{ID: "c1", Number: "000123", AmountPaise: 5_000, Status: "deposited"}}, body.Cheques)

	rec = answer(command.ErrRefundNotPermitted)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), `"permission_required"`)

	// a refund reference past the payments' limit is the field's refusal, not the generic text limit's code
	rec = answer(&command.FieldError{Field: "refund.reference", Reason: "too_long", Err: &textlimit.Error{Field: "reference", Max: 100, Unit: textlimit.UnitChars}})
	body.Errors = nil
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, map[string][]string{"refund.reference": {"too_long"}}, body.Errors)

	// ruling C2: a refund reference another payment has; M4: an invoice whose receivable has not opened
	for err, code := range map[error]string{payment.ErrAlreadyExistsForExternalReference: "payment_duplicate_reference", receivable.ErrOpening: "receivable_opening"} {
		rec = answer(err)
		require.Equal(t, http.StatusConflict, rec.Code, code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, code, body.Error)
	}
}
