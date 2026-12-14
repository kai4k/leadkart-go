//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — a cancelled payment's money counts in no statement, on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// A cancelled payment keeps its number but its money no longer counts: not in the statement (which must agree
// with the balance) and not in the cash paid that draws the s.40A(3) warning.
func TestCancelledPayment_CountsInNoStatement(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	paidOn := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	record := func(seq int64, cancelled bool) string {
		p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), AmountPaise: 700000, Method: payment.MethodCash, PaidOn: paidOn, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, payments.Add(ctx, p))
		if cancelled {
			require.NoError(t, payments.UpdateByID(ctx, b.tid, p.ID(), func(p *payment.Payment) (bool, error) {
				return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
			}))
		}
		return p.ID().String()
	}
	live, cancelled := record(1, false), record(2, true)

	cash, err := adapters.PaymentReader{Reader: b.reader}.CashPaidOn(ctx, b.tid, b.supplier.String(), paidOn)
	require.NoError(t, err)
	require.Equal(t, int64(700000), cash, "only the live payment's cash counts")

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(ctx, b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	var docs []string
	for _, r := range ledger.Items {
		docs = append(docs, r.DocID)
	}
	require.Equal(t, []string{live}, docs, "the cancelled payment %s is not on the statement", cancelled)
}
