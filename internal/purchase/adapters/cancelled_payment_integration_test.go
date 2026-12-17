//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — a cancelled payment's money counts in no statement, on real Postgres under RLS.

package adapters_test

import (
	"context"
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
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return payments.Add(ctx, p) }))
		if cancelled {
			require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
				return payments.UpdateByID(ctx, b.tid, p.ID(), func(p *payment.Payment) (bool, error) {
					return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
				})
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

// A cancelled payment stays in the payment list, newest first like any other, marked with when it was cancelled;
// a payment that stands has no cancelled_at.
func TestCancelledPayment_StaysInTheListMarkedCancelled(t *testing.T) {
	b := newOpeningBooks(t)
	ctx := t.Context()
	standing := b.paid(b.supplier, 1, 3_000, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	cancelled := b.paid(b.supplier, 2, 5_000, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	at := creditNow()
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return adapters.NewPaymentRepository(purchasePool(t), b.tx).UpdateByID(ctx, b.tid, cancelled, func(p *payment.Payment) (bool, error) {
			return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, at)
		})
	}))

	page, err := adapters.PaymentReader{Reader: b.reader}.ListPage(ctx, b.tid, "", query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, cancelled.String(), page.Items[0].ID)
	require.NotNil(t, page.Items[0].CancelledAt)
	require.True(t, at.Equal(*page.Items[0].CancelledAt), "cancelled at %s, read %s", at, page.Items[0].CancelledAt)
	require.Equal(t, standing.String(), page.Items[1].ID)
	require.Nil(t, page.Items[1].CancelledAt)
}

// AC3b item 3: the operator person who recorded a payment inside the company's operator scope round trips, and a member's
// payment has none.
func TestPayment_TheOperatorWhoRecordedItRoundTrips(t *testing.T) {
	b := newOpeningBooks(t)
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	paidOn := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	operator := ids.NewV7().String()
	record := func(seq int64, person string) *payment.Payment {
		actor := b.actor
		if person != "" {
			actor = "" // one author: the operator person, never the session membership
		}
		p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: actor,
			OperatorPersonID: person, SupplierID: b.supplier.String(), AmountPaise: 700000, Method: payment.MethodCash, PaidOn: paidOn, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return payments.Add(ctx, p) }))
		return p
	}
	staff, member := record(1, operator), record(2, "")
	for want, p := range map[string]*payment.Payment{operator: staff, "": member} {
		got, err := payments.GetByID(t.Context(), b.tid, p.ID())
		require.NoError(t, err)
		require.Equal(t, want, got.CreatedBy().OperatorPersonID)
		if want != "" {
			require.Empty(t, got.CreatedBy().MembershipID, "support recorded it: no membership author")
		}
	}
	_, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 3, Actor: "",
		OperatorPersonID: "not-a-uuid", SupplierID: b.supplier.String(), AmountPaise: 1, Method: payment.MethodCash, PaidOn: paidOn, Now: creditNow()})
	require.ErrorIs(t, err, payment.ErrInvalid)
}
