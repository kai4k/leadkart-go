package bridges

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
)

// Orders' supplier bills reach Purchase as they were judged: each value, the import and the author (a
// member, or the operator's person), the ids answered in the bills' order.
func TestOpeningPayables_LandsTheBillsAsPurchasePayables(t *testing.T) {
	t.Parallel()
	repo := openingpayabletest.NewFakeRepository()
	b := OpeningPayables{Import: purchasecommand.NewImportOpeningPayablesHandler(repo, time.Now,
		func() openingpayable.ID { return openingpayable.ID(uuid.NewString()) })}
	tid, importID, supplierID := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	amount := int64(9000)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	operator := uuid.New()
	ids, err := b.land(t.Context(), tid, bulkimport.Actor{OperatorPersonID: operator}, importID, []orderscommand.SupplierBill{
		{SupplierID: supplierID, Kind: "bill", Number: "PB-7", BillDate: day(1), TermsDays: 15, BillAmountPaise: &amount, OpenPaise: 8000},
		{SupplierID: supplierID, Kind: "difference", BillDate: day(9), DueOn: day(20), OpenPaise: -500},
	})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	bill, diff := repo.Store[openingpayable.ID(ids[0])], repo.Store[openingpayable.ID(ids[1])]
	require.Equal(t, openingpayable.KindBill, bill.Kind())
	require.Equal(t, supplierID, bill.SupplierID())
	require.Equal(t, "PB-7", bill.Number())
	require.Equal(t, day(16), bill.DueOn())
	require.Equal(t, 15, bill.TermsDays())
	require.EqualValues(t, 9000, *bill.BillAmountPaise())
	require.EqualValues(t, 8000, bill.OpenPaise())
	require.Equal(t, importID, bill.ImportID())
	require.Equal(t, operator.String(), bill.OperatorPersonID())
	require.Empty(t, bill.CreatedBy())
	require.Equal(t, openingpayable.KindDifference, diff.Kind())
	require.Equal(t, day(20), diff.DueOn())

	none, err := b.land(t.Context(), tid, bulkimport.Actor{MembershipID: uuid.New()}, importID, nil)
	require.NoError(t, err)
	require.Empty(t, none)
}
