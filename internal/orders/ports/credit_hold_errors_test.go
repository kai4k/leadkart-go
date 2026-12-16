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
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// Apply credit plan 2 T12: the 409 credit_hold body answers the credit to apply the exposure is net of and the overdue
// part is covered by, beside the reasons, the exposure and the limit.
func TestMapOrderMutation_CreditHoldAnswersTheCreditToApply(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/orders/orders/x/confirm", nil)

	mapOrderMutation(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req, fmt.Errorf("confirm: %w", &command.CreditHoldError{
		Reasons: []customeraccount.Reason{customeraccount.ReasonOverdue}, ExposurePaise: 10_000, LimitPaise: 0, CreditToApplyPaise: 50_000,
	}), "confirm order")

	require.Equal(t, http.StatusConflict, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "credit_hold", body["error"])
	require.Equal(t, []any{"overdue"}, body["reasons"])
	require.EqualValues(t, 10_000, body["exposure_paise"])
	require.EqualValues(t, 0, body["limit_paise"])
	require.EqualValues(t, 50_000, body["credit_to_apply_paise"])
}

// Apply credit plan 2 T12: the single account read answers the credit to apply beside the net exposure.
func TestCustomerAccountToDto_AnswersTheCreditToApply(t *testing.T) {
	t.Parallel()
	acc, err := customeraccount.NewAccount("t1", "l1")
	require.NoError(t, err)

	got := customerAccountToDto(query.CustomerAccountView{Account: acc, ExposurePaise: -20_000, CreditToApplyPaise: 50_000})

	require.Equal(t, int64(50_000), got.CreditToApplyPaise)
	require.Equal(t, int64(-20_000), got.ExposurePaise)
}
