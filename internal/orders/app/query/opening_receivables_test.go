package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

type fakeOpeningFigures map[openingreceivable.ID]query.OpeningFigures

func (f fakeOpeningFigures) OpeningFigures(_ context.Context, _ tenant.ID, id openingreceivable.ID) (query.OpeningFigures, error) {
	got, ok := f[id]
	if !ok {
		return query.OpeningFigures{}, openingreceivable.ErrNotFound
	}
	return got, nil
}

// One opening receivable: its imported values, what is received and still owed (after the cover of
// the customer's opening credits), the due status on the business date, and its payments. Outside the
// caller's lead scope it is not found, as an unknown one is.
func TestGetOpeningReceivable_FiguresStatusAndPayments(t *testing.T) {
	t.Parallel()
	openings, payments := openingreceivabletest.NewFakeRepository(), paymenttest.NewFakeRepository()
	now := time.Date(2026, 6, 20, 6, 0, 0, 0, time.UTC)
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: recTenant, CustomerLeadID: uuid.NewString(),
		Kind: openingreceivable.KindBill, Number: "OLD-7", BillDate: d("2026-04-10"), DueOn: d("2026-05-10"),
		OpenPaise: 80000, ImportID: uuid.NewString(), Actor: membership.ID(uuid.NewString()), Now: now,
	})
	require.NoError(t, err)
	require.NoError(t, openings.AddMany(t.Context(), recTenant, []*openingreceivable.OpeningReceivable{o}))
	p, err := payment.New(payment.NewInput{
		ID: payment.ID(uuid.NewString()), TenantID: recTenant, OpeningReceivableID: o.ID(), Kind: payment.KindFull,
		Method: "upi", AmountPaise: 30000, ReceivedAt: now, RecordedAt: now, RecordedByMembership: membership.ID(uuid.NewString()),
	})
	require.NoError(t, err)
	require.NoError(t, payments.Add(t.Context(), p))
	figures := fakeOpeningFigures{o.ID(): {ReceivedPaise: 30000, OutstandingPaise: 50000, CreditAppliedPaise: 10000}}
	h := query.NewGetOpeningReceivableHandler(openings, figures, payments, &leadsFake{},
		query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return now }))

	v, err := h.Handle(t.Context(), query.GetOpeningReceivableQuery{TenantID: recTenant, ID: o.ID(), Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, "OLD-7", v.Number)
	require.Equal(t, int64(80000), v.OpenPaise)
	require.Equal(t, int64(30000), v.ReceivedPaise)
	require.Equal(t, int64(10000), v.CreditAppliedPaise)
	require.Equal(t, int64(40000), v.OutstandingPaise, "what is left after the credits' cover")
	require.Equal(t, receivable.StatusOverdue, v.Status)
	require.Equal(t, 41, v.DaysPastDue)
	require.Equal(t, receivable.Bucket31to60, v.Bucket)
	require.Len(t, v.Payments, 1)
	require.Equal(t, p.ID().String(), v.Payments[0].ID)
	require.Equal(t, o.ID().String(), v.Payments[0].OpeningReceivableID)

	for name, q := range map[string]query.GetOpeningReceivableQuery{
		"unknown":         {TenantID: recTenant, ID: openingreceivable.ID(uuid.NewString()), Scope: leadscope.All()},
		"out of scope":    {TenantID: recTenant, ID: o.ID()},
		"another company": {TenantID: tenant.ID(uuid.NewString()), ID: o.ID(), Scope: leadscope.All()},
	} {
		_, err := h.Handle(t.Context(), q)
		require.ErrorIs(t, err, openingreceivable.ErrNotFound, name)
		require.ErrorIs(t, h.InScope(t.Context(), q), openingreceivable.ErrNotFound, name)
	}
	require.NoError(t, h.InScope(t.Context(), query.GetOpeningReceivableQuery{TenantID: recTenant, ID: o.ID(), Scope: leadscope.All()}))
}

// Lane OA round 1: a bill imported without a number names its gap (missing_fields, filled in the product),
// and an on-account receipt reads as one (status on_account, review M-2), never as a paid bill.
func TestGetOpeningReceivable_NamesTheGapAndAnOnAccountReceipt(t *testing.T) {
	t.Parallel()
	openings, payments := openingreceivabletest.NewFakeRepository(), paymenttest.NewFakeRepository()
	now := time.Date(2026, 6, 20, 6, 0, 0, 0, time.UTC)
	post := func(kind openingreceivable.Kind, number string, open int64) *openingreceivable.OpeningReceivable {
		o, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(uuid.NewString()), TenantID: recTenant, CustomerLeadID: uuid.NewString(),
			Kind: kind, Number: number, BillDate: d("2026-04-10"), OpenPaise: open, ImportID: uuid.NewString(),
			Actor: membership.ID(uuid.NewString()), Now: now,
		})
		require.NoError(t, err)
		require.NoError(t, openings.AddMany(t.Context(), recTenant, []*openingreceivable.OpeningReceivable{o}))
		return o
	}
	gap, numbered, onAccount := post(openingreceivable.KindBill, "", 80000), post(openingreceivable.KindBill, "OLD-8", 80000),
		post(openingreceivable.KindOnAccount, "", -20000)
	figures := fakeOpeningFigures{
		gap.ID(): {OutstandingPaise: 80000}, numbered.ID(): {OutstandingPaise: 80000}, onAccount.ID(): {OutstandingPaise: -20000},
	}
	h := query.NewGetOpeningReceivableHandler(openings, figures, payments, &leadsFake{},
		query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return now }))
	get := func(o *openingreceivable.OpeningReceivable) query.OpeningReceivableView {
		v, err := h.Handle(t.Context(), query.GetOpeningReceivableQuery{TenantID: recTenant, ID: o.ID(), Scope: leadscope.All()})
		require.NoError(t, err)
		return v
	}

	require.Equal(t, []string{openingreceivable.FieldBillNumber}, get(gap).MissingFields)
	require.Equal(t, []string{}, get(numbered).MissingFields, "never nil")
	v := get(onAccount)
	require.Equal(t, receivable.StatusOnAccount, v.Status)
	require.Equal(t, []string{}, v.MissingFields, "an on-account receipt's number is optional, never a gap")
}
