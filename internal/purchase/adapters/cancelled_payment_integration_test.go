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
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// A cancelled payment keeps its number but its money no longer counts: the statement shows it and its reversal
// (so it still agrees with the balance) and the cash paid that draws the s.40A(3) warning leaves it out.
func TestCancelledPayment_IsReversedOnTheStatement(t *testing.T) {
	t.Parallel()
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
	var paid int64
	for _, r := range ledger.Items {
		docs = append(docs, r.Kind+" "+r.DocID)
		paid += r.DebitPaise - r.CreditPaise
	}
	require.ElementsMatch(t, []string{"payment " + live, "payment " + cancelled, "payment_cancellation " + cancelled}, docs)
	require.Equal(t, int64(700000), paid, "only the live payment counts")
}

// A cancelled payment stays in the payment list, newest first like any other, marked with when it was cancelled;
// a payment that stands has no cancelled_at.
func TestCancelledPayment_StaysInTheListMarkedCancelled(t *testing.T) {
	t.Parallel()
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

	scan, err := adapters.PaymentReader{Reader: b.reader}.ListPage(ctx, b.tid, query.PaymentFilter{}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	rows := scan.Rows
	require.Len(t, rows, 2)
	byID := map[string]query.PaymentRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	gone, kept := byID[cancelled.String()], byID[standing.String()]
	require.NotNil(t, gone.CancelledAt, "a cancelled payment stays listed")
	require.True(t, at.Equal(*gone.CancelledAt), "cancelled at %s, read %s", at, gone.CancelledAt)
	require.Equal(t, standing.String(), kept.ID)
	require.Nil(t, kept.CancelledAt)
}

// AC3b item 3: the operator person who recorded a payment inside the company's operator scope round trips, and a member's
// payment has none.
func TestPayment_TheOperatorWhoRecordedItRoundTrips(t *testing.T) {
	t.Parallel()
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

// AC3b item 15: every status a list can filter by is read from the stored state of the payment, so a payment in each state
// answers to its own status and to no other (cancelled beats the rest).
func TestPaymentList_EveryStatusMapsFromItsStoredState(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	payments := adapters.NewPaymentRepository(purchasePool(t), b.tx)
	record := func(seq, applied int64) *payment.Payment {
		p, err := payment.New(payment.NewInput{ID: payment.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), AmountPaise: 10_000, Method: payment.MethodNEFT, PaidOn: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			AppliedPaise: applied, Now: creditNow()})
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return payments.Add(ctx, p) }))
		return p
	}
	applied, unapplied, partly, cancelled := record(1, 10_000), record(2, 0), record(3, 4_000), record(4, 0)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error {
		return payments.UpdateByID(ctx, b.tid, cancelled.ID(), func(p *payment.Payment) (bool, error) {
			return true, p.Cancel("keyed twice", creditapplication.Author{MembershipID: b.actor}, creditNow())
		})
	}))
	for status, want := range map[string]*payment.Payment{"applied": applied, "unapplied": unapplied, "partly_applied": partly, "cancelled": cancelled} {
		scan, err := adapters.PaymentReader{Reader: b.reader}.ListPage(ctx, b.tid, query.PaymentFilter{Statuses: []string{status}}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 50)
		require.NoError(t, err, status)
		rows := scan.Rows
		require.Len(t, rows, 1, status)
		require.Equal(t, want.ID().String(), rows[0].ID, status)
	}
}
