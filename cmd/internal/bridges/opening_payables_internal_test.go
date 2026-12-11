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
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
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

// The bills Purchase already posted answer by Orders' natural key (a difference by its supplier alone);
// a bill posted again under another source key is the import's 409, never a second payable (final
// review I1).
func TestOpeningPayables_AnswersPostedBillsByNaturalKeyAndRefusesASecond(t *testing.T) {
	t.Parallel()
	repo := openingpayabletest.NewFakeRepository()
	b := OpeningPayables{
		Import: purchasecommand.NewImportOpeningPayablesHandler(repo, time.Now,
			func() openingpayable.ID { return openingpayable.ID(uuid.NewString()) }),
		Posted: purchasequery.NewOpeningPayableIDsHandler(repo),
	}
	tid, importID, s1, s2 := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString(), uuid.NewString()
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	ids, err := b.land(t.Context(), tid, bulkimport.Actor{MembershipID: uuid.New()}, importID, []orderscommand.SupplierBill{
		{SupplierID: s1, Kind: "bill", Number: "PB-7", BillDate: day(1), OpenPaise: 8000},
		{SupplierID: s1, Kind: "difference", BillDate: day(9), OpenPaise: -500},
	})
	require.NoError(t, err)

	bill := orderscommand.SupplierBillKey{SupplierID: s1, Kind: "bill", Number: "PB-7", BillDate: day(1)}
	diff := orderscommand.SupplierBillKey{SupplierID: s1, Kind: "difference"}
	got, err := b.IDsByKey(t.Context(), tid, []orderscommand.SupplierBillKey{bill, diff,
		{SupplierID: s1, Kind: "bill", Number: "PB-7", BillDate: day(2)}, {SupplierID: s2, Kind: "difference"}})
	require.NoError(t, err)
	require.Equal(t, map[orderscommand.SupplierBillKey]string{bill: ids[0], diff: ids[1]}, got)

	_, err = b.land(t.Context(), tid, bulkimport.Actor{MembershipID: uuid.New()}, uuid.NewString(), []orderscommand.SupplierBill{
		{SupplierID: s1, Kind: "difference", BillDate: day(10), OpenPaise: -700},
	})
	require.ErrorIs(t, err, bulkimport.ErrConflict)
	require.Len(t, repo.Store, 2)
}
