package tokenanswer_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer/tokenanswertest"
)

// An answer is accepted with no reason, or refused with one of the order's reasons; anything else is refused at
// construction. The store keeps one answer per receipt.
func TestAnswer_OnePerReceipt(t *testing.T) {
	t.Parallel()
	in := tokenanswer.NewInput{TenantID: tenant.ID(uuid.NewString()), OrderID: uuid.NewString(), ReceiptID: tokenanswer.ID(uuid.NewString()),
		Outcome: tokenanswer.Refused, Reason: tokenanswer.ReasonTokenAlreadyRecorded, By: membership.ID(uuid.NewString()),
		At: time.Date(2026, 6, 1, 12, 0, 0, 123456789, time.UTC)}
	refused, err := tokenanswer.New(in)
	require.NoError(t, err)
	require.Equal(t, tokenanswer.Refused, refused.Outcome())
	require.Equal(t, tokenanswer.ReasonTokenAlreadyRecorded, refused.Reason())
	require.Equal(t, time.Date(2026, 6, 1, 12, 0, 0, 123456000, time.UTC), refused.AnsweredAt(), "kept to the microsecond, as stored")

	for name, mutate := range map[string]func(*tokenanswer.NewInput){
		"an unknown reason":        func(x *tokenanswer.NewInput) { x.Reason = "changed_mind" },
		"a refusal with no reason": func(x *tokenanswer.NewInput) { x.Reason = "" },
		"an acceptance with one":   func(x *tokenanswer.NewInput) { x.Outcome = tokenanswer.Accepted },
		"an unknown outcome":       func(x *tokenanswer.NewInput) { x.Outcome = "maybe" },
		"no order":                 func(x *tokenanswer.NewInput) { x.OrderID = "" },
		"no member":                func(x *tokenanswer.NewInput) { x.By = "" },
		"no time":                  func(x *tokenanswer.NewInput) { x.At = time.Time{} },
	} {
		bad := in
		mutate(&bad)
		_, err := tokenanswer.New(bad)
		require.ErrorIs(t, err, tokenanswer.ErrInvalid, name)
	}

	store := tokenanswertest.NewFakeRepository()
	require.NoError(t, store.Add(t.Context(), refused))
	acc := in
	acc.Outcome, acc.Reason = tokenanswer.Accepted, ""
	accepted, err := tokenanswer.New(acc)
	require.NoError(t, err)
	require.ErrorIs(t, store.Add(t.Context(), accepted), tokenanswer.ErrAlreadyAnswered)
	got, err := store.GetByID(t.Context(), in.TenantID, in.ReceiptID)
	require.NoError(t, err)
	require.Equal(t, tokenanswer.Refused, got.Outcome())
	_, err = store.GetByID(t.Context(), in.TenantID, tokenanswer.ID(uuid.NewString()))
	require.ErrorIs(t, err, tokenanswer.ErrNotFound)
}
