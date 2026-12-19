package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// LF-SB-2 (I1): the lists whose cursor this package mints over a reader the test injects (the handler is the mint, the reader only supplies rows)
// each issue a next_cursor that opens under their own list key and the caller's tenant: a handler that minted another list's key, or another
// scope, would answer 400 on its second page and no unit test of one page would see it.

type twoCheques struct{ fakeChequeReader }

func (*twoCheques) ListCheques(_ context.Context, tid tenant.ID, _ query.ChequeFilter, _ pagination.Cursor, _ int) ([]*cheque.Cheque, error) {
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	mk := func(back time.Duration) *cheque.Cheque {
		return cheque.UnmarshalFromDB(cheque.Snapshot{ID: cheque.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: uuid.NewString(), Number: "004701",
			AmountPaise: 100, ChequeDate: at.Add(-back), ReceivedOn: at, State: cheque.StateInHand})
	}
	return []*cheque.Cheque{mk(0), mk(time.Hour)}, nil
}

func TestListChequesPage_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	h := query.NewListChequesPageHandler(&twoCheques{}, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}), query.WithClock(func() time.Time { return receiptsClock }))
	page, err := h.Handle(t.Context(), query.ListChequesPageQuery{TenantID: recTenant, Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCheques, recTenant), "cheque_date:asc", pagination.ValueTime)
}

func TestListReceivablesPage_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	rows := &fakeReceivables{rows: []query.ReceivableView{{InvoiceID: uuid.NewString(), DocumentID: uuid.NewString(), DueOn: d("2026-12-09"), OutstandingPaise: 100}, {InvoiceID: uuid.NewString(), DocumentID: uuid.NewString(), DueOn: d("2026-12-10"), OutstandingPaise: 100}}}
	h := query.NewListReceivablesPageHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{soon: 3}), query.WithClock(func() time.Time { return receiptsClock }))
	page, err := h.Handle(t.Context(), query.ListReceivablesPageQuery{TenantID: recTenant, Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersReceivables, recTenant), "due:asc", pagination.ValueTime)
}

func TestListCustomerAccounts_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	rows := &accountsListFake{rows: []query.CustomerAccountRow{{CustomerLeadID: uuid.NewString(), OutstandingPaise: 500, SortDueOn: receiptsClock}, {CustomerLeadID: uuid.NewString(), OutstandingPaise: 400, SortDueOn: receiptsClock}}}
	h := query.NewListCustomerAccountsHandler(rows, &leadsFake{}, query.WithPolicy(fixedPolicy{offset: 330}))
	page, err := h.Handle(t.Context(), query.ListCustomerAccountsQuery{TenantID: scopeTenant, PageSize: 1, Scope: leadscope.All()})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCustomerAccounts, scopeTenant), "oldest_due:asc", pagination.ValueTime)
}

type twoWriteOffs struct{ order *order.Order }

func (w twoWriteOffs) GetByID(context.Context, tenant.ID, order.ID) (*order.Order, error) {
	return w.order, nil
}

func (twoWriteOffs) ListByOrder(_ context.Context, tid tenant.ID, orderID string, _ pagination.Cursor, _ int) ([]*writeoff.WriteOff, error) {
	at := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	mk := func(seq int64) *writeoff.WriteOff {
		return writeoff.UnmarshalFromDB(writeoff.Snapshot{ID: writeoff.ID(uuid.NewString()), TenantID: tid, OrderID: orderID, InvoiceID: uuid.NewString(), NumberSeq: seq,
			AmountPaise: 100, Reason: "a reason that is long enough", IssuedBy: membership.ID(uuid.NewString()), IssuedAt: at.Add(time.Duration(seq) * time.Hour)})
	}
	return []*writeoff.WriteOff{mk(1), mk(2)}, nil
}

func TestListWriteOffsByOrder_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: membership.ID(uuid.NewString()), Now: receiptsClock, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	w := twoWriteOffs{order: o}
	h := query.NewListWriteOffsByOrderHandler(w, w, &leadsFake{})
	page, err := h.Handle(t.Context(), query.ListWriteOffsByOrderQuery{TenantID: tid, OrderID: o.ID(), Scope: leadscope.All(), PageSize: 1})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.Opens(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersWriteOffs, tid))
}
