package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func quoteCommand(tid tenant.ID, actor membership.ID) command.CreateQuotationCommand {
	return command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.CreateQuotationLineItem{sampleItem()}, CreatedByMembershipID: actor,
	}
}

// RG2-M15: a wiring slip is a panic at construction, never a nil dereference on the first create.
func TestQuotationHandlers_PanicOnAMissingDependency(t *testing.T) {
	t.Parallel()
	quotes, orders, numbers := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(), documentnumbertest.NewFakeAllocator()
	qid := func() quotation.ID { return quotation.ID(uuid.NewString()) }
	oid := func() order.ID { return order.ID(uuid.NewString()) }
	for name, build := range map[string]func(){
		"create, no uow":       func() { command.NewCreateQuotationHandler(nil, quotes, numbers, nil, qid) },
		"create, no store":     func() { command.NewCreateQuotationHandler(fakeUoW{}, nil, numbers, nil, qid) },
		"create, no numbers":   func() { command.NewCreateQuotationHandler(fakeUoW{}, quotes, nil, nil, qid) },
		"create, no ids":       func() { command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, nil, nil) },
		"approve, no uow":      func() { command.NewApproveQuotationHandler(nil, quotes, orders, numbers, noSellers, nil, oid) },
		"approve, no quotes":   func() { command.NewApproveQuotationHandler(fakeUoW{}, nil, orders, numbers, noSellers, nil, oid) },
		"approve, no orders":   func() { command.NewApproveQuotationHandler(fakeUoW{}, quotes, nil, numbers, noSellers, nil, oid) },
		"approve, no numbers":  func() { command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, nil, noSellers, nil, oid) },
		"approve, no sellers":  func() { command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, numbers, nil, nil, oid) },
		"approve, no order id": func() { command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, numbers, noSellers, nil, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Panics(t, build)
		})
	}
}

// LB-8: quotations and sales orders are numbered in their own sequences, one step at a time.
func TestDocumentNumbers_QuotationsAndOrdersCountSeparately(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC) }
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	quotes, orders := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, now, func() quotation.ID { return quotation.ID(uuid.NewString()) })
	approve := command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, numbers, noSellers, now, func() order.ID { return order.ID(uuid.NewString()) })

	first, err := create.Handle(t.Context(), quoteCommand(tid, actor))
	require.NoError(t, err)
	second, err := create.Handle(t.Context(), quoteCommand(tid, actor))
	require.NoError(t, err)
	res, err := approve.Handle(t.Context(), command.ApproveQuotationCommand{TenantID: tid, QuotationID: second, ApprovedByMembership: actor})
	require.NoError(t, err)

	q1, _ := quotes.GetByID(t.Context(), tid, first)
	q2, _ := quotes.GetByID(t.Context(), tid, second)
	o, _ := orders.GetByID(t.Context(), tid, res.OrderID)
	require.EqualValues(t, 1, q1.NumberSeq())
	require.EqualValues(t, 2, q2.NumberSeq())
	require.EqualValues(t, 1, o.NumberSeq(), "the first sales order is SO-0001 whatever number its quotation had")
}

func TestDocumentNumbers_AFailedAllocationStoresNothing(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC) }
	quotes := quotationtest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	numbers.Err = errors.New("sequence unavailable")
	create := command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, now, func() quotation.ID { return quotation.ID(uuid.NewString()) })
	_, err := create.Handle(t.Context(), quoteCommand(tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())))
	require.ErrorIs(t, err, numbers.Err)
	require.Empty(t, quotes.Store)
}
