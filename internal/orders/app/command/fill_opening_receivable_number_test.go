package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
)

// Lane OA round 1: an opening bill imported without a number is completed in the product. Its number is
// filled once; a number already set is imported history, and a number the customer's bill of that date
// holds is a clash.
func TestFillOpeningReceivableNumber_FillsABillsMissingNumberOnce(t *testing.T) {
	t.Parallel()
	tid, customer := tenant.ID(uuid.NewString()), uuid.NewString()
	openings := openingreceivabletest.NewFakeRepository()
	bill := func(number string) *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: customer, Kind: openingreceivable.KindBill,
			Number: number, BillDate: now(), OpenPaise: 250000, ImportID: uuid.NewString(), Actor: membership.ID(uuid.NewString()), Now: now(),
		})
		require.NoError(t, err)
		require.NoError(t, openings.AddMany(t.Context(), tid, []*openingreceivable.OpeningReceivable{o}))
		return o
	}
	held, gap := bill("OLD-1"), bill("")
	h := command.NewFillOpeningReceivableNumberHandler(openings)
	fill := func(id openingreceivable.ID, number string) error {
		return h.Handle(t.Context(), command.FillOpeningReceivableNumberCommand{TenantID: tid, OpeningReceivableID: id, Number: number})
	}

	require.ErrorIs(t, fill(gap.ID(), "OLD-1"), openingreceivable.ErrDuplicate, "the customer's bill of that date holds it")
	require.ErrorIs(t, fill(gap.ID(), "  "), openingreceivable.ErrInvalid)
	require.NoError(t, fill(gap.ID(), " OLD-2 "))
	got, err := openings.GetByID(t.Context(), tid, gap.ID())
	require.NoError(t, err)
	require.Equal(t, "OLD-2", got.Number())
	require.NoError(t, fill(gap.ID(), "OLD-2"), "the same number again changes nothing")
	require.ErrorIs(t, fill(gap.ID(), "OLD-3"), completeness.ErrAlreadySet)
	require.ErrorIs(t, fill(held.ID(), "OLD-9"), completeness.ErrAlreadySet, "an imported number is history")
	require.ErrorIs(t, fill(openingreceivable.ID(uuid.NewString()), "OLD-4"), openingreceivable.ErrNotFound)
}
