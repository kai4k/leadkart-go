package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// A held bill is released or edited only as it was read: a change in between refuses both.
func TestHeldBill_AStaleVersionIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 40, 6000)
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	read := w.bills.Bills[out.BillID].Version()
	revise := command.NewReviseBillHandler(w.billHandler("29"))
	edit := command.ReviseBillCommand{PostBillCommand: cmd, BillID: out.BillID, Version: read}
	_, err = revise.Handle(t.Context(), edit)
	require.NoError(t, err)

	_, err = revise.Handle(t.Context(), edit)
	require.ErrorIs(t, err, bill.ErrStale)
	accept := command.NewAcceptBillVarianceHandler(w.bills, clock)
	release := command.AcceptBillVarianceCommand{TenantID: w.tenantID, Actor: memberid.ID(newID()), BillID: out.BillID, Version: read}
	_, err = accept.Handle(t.Context(), release)
	require.ErrorIs(t, err, bill.ErrStale, "the approver saw the bill as it was before the edit")
	require.Equal(t, bill.ReviewNeedsReview, w.bills.Bills[out.BillID].Review())

	release.Version = w.bills.Bills[out.BillID].Version()
	_, err = accept.Handle(t.Context(), release)
	require.NoError(t, err)
}
