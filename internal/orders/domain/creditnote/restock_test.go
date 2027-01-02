package creditnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
)

func TestCreditNote_Restock_OnlyWhenItReturnsGoods(t *testing.T) {
	t.Parallel()
	money := sampleCDN(t, tenancy.ID(ids.NewV7().String()), invoice.ID(ids.NewV7().String()), invoicenumber.KindCreditNote, 1)
	require.Nil(t, money.Restock(), "a note that takes nothing back waits for nothing")

	goods := credit(50000)
	goods.Lines[0].Returns = []creditnote.Return{{BatchID: "b", Qty: 1, Condition: creditnote.ConditionSaleable}}
	n, err := creditnote.New(creditnote.NewInput{
		ID: creditnote.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), InvoiceID: invoice.ID(ids.NewV7().String()),
		Number: invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 2), Kind: invoicenumber.KindCreditNote,
		Reason: "customer return", Credit: goods, IssuedAt: fixedNow(), IssuedByMembership: memberid.ID(ids.NewV7().String()),
	})
	require.NoError(t, err)
	require.NotNil(t, n.Restock())
	require.False(t, n.Restock().Done())
	require.Equal(t, fixedNow(), n.Restock().RequestedAt())
}

func TestRestock_DoneOnceAndResendOnlyWhilePending(t *testing.T) {
	t.Parallel()
	r := creditnote.RestockFromDB(fixedNow(), time.Time{}, creditnote.Reversal{})
	later := fixedNow().Add(time.Hour)

	require.NoError(t, r.Resend(later))
	require.Equal(t, later, r.RequestedAt(), "the stall clock restarts")

	require.True(t, r.MarkRestocked(later.Add(time.Minute)))
	require.False(t, r.MarkRestocked(later.Add(time.Hour)), "a redelivered answer changes nothing")
	require.True(t, r.Done())
	require.Equal(t, later.Add(time.Minute), r.RestockedAt())
	require.ErrorIs(t, r.Resend(later), creditnote.ErrNoRestockPending)
}
