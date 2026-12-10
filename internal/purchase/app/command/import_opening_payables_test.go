package command_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
)

var (
	openingTenant   = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0010")
	openingSupplier = "01923400-0000-7000-8000-515151510010"
	openingImport   = "01923400-0000-7000-8000-dddddddd0010"
	openingActor    = membership.ID("01923400-0000-7000-8000-cccccccc0010")
)

func newOpeningPayablesImport() (command.ImportOpeningPayablesHandler, *openingpayabletest.FakeRepository) {
	repo := openingpayabletest.NewFakeRepository()
	n := 0
	return command.NewImportOpeningPayablesHandler(repo, clock, func() openingpayable.ID {
		n++
		return openingpayable.ID(fmt.Sprintf("01923400-0000-7000-8000-0a0a%08d", n))
	}), repo
}

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

// An opening_bills import posts a supplier's open bills and opening difference as opening payables,
// answering their ids in order; a bill with no due date is due after the terms given.
func TestImportOpeningPayables_PostsTheBills(t *testing.T) {
	t.Parallel()
	h, repo := newOpeningPayablesImport()
	amount := int64(150000)
	res, err := h.Handle(t.Context(), command.ImportOpeningPayablesCommand{
		TenantID: openingTenant, ImportID: openingImport, Actor: openingActor,
		Bills: []command.OpeningPayableBill{
			{SupplierID: openingSupplier, Kind: openingpayable.KindBill, Number: "PB-7", BillDate: day("2026-03-01"), TermsDays: 15,
				BillAmountPaise: &amount, OpenPaise: 120000},
			{SupplierID: openingSupplier, Kind: openingpayable.KindDifference, BillDate: day("2026-12-09"), DueOn: day("2026-12-31"), OpenPaise: -5000},
		},
	})
	require.NoError(t, err)
	require.Len(t, res.IDs, 2)
	bill := repo.Store[res.IDs[0]]
	require.Equal(t, day("2026-03-16"), bill.DueOn())
	require.Equal(t, "PB-7", bill.Number())
	require.EqualValues(t, 120000, bill.OutstandingPaise())
	require.EqualValues(t, 150000, *bill.BillAmountPaise())
	require.Equal(t, openingImport, bill.ImportID())
	require.Equal(t, openingActor, bill.CreatedBy())
	require.Equal(t, fixedNow, bill.CreatedAt())
	advance := repo.Store[res.IDs[1]]
	require.True(t, advance.IsCredit())
	require.Equal(t, day("2026-12-31"), advance.DueOn())
}

// LeadKart staff import inside the company's scope: the payable names the operator's person.
func TestImportOpeningPayables_AnOperatorIsTheAuthor(t *testing.T) {
	t.Parallel()
	h, repo := newOpeningPayablesImport()
	op := "01923400-0000-7000-8000-eeeeeeee0010"
	res, err := h.Handle(t.Context(), command.ImportOpeningPayablesCommand{TenantID: openingTenant, ImportID: openingImport, OperatorPersonID: op,
		Bills: []command.OpeningPayableBill{{SupplierID: openingSupplier, Kind: openingpayable.KindBill, Number: "PB-1", BillDate: day("2026-03-01"), OpenPaise: 1}}})
	require.NoError(t, err)
	require.Equal(t, op, repo.Store[res.IDs[0]].OperatorPersonID())
	require.Empty(t, repo.Store[res.IDs[0]].CreatedBy())
}

// One bill the aggregate refuses posts none of the chunk's.
func TestImportOpeningPayables_ARefusedBillPostsNone(t *testing.T) {
	t.Parallel()
	h, repo := newOpeningPayablesImport()
	_, err := h.Handle(t.Context(), command.ImportOpeningPayablesCommand{TenantID: openingTenant, ImportID: openingImport, Actor: openingActor,
		Bills: []command.OpeningPayableBill{
			{SupplierID: openingSupplier, Kind: openingpayable.KindBill, Number: "PB-1", BillDate: day("2026-03-01"), OpenPaise: 1},
			{SupplierID: openingSupplier, Kind: openingpayable.KindBill, Number: "PB-2", BillDate: day("2026-03-01"), OpenPaise: 0},
		}})
	require.ErrorIs(t, err, openingpayable.ErrInvalid)
	require.Empty(t, repo.Store)
}
