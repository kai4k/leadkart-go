package command_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

func quoteCommand(tid tenant.ID, actor membership.ID) command.CreateQuotationCommand {
	return command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	}
}

// RG2-M15: a wiring slip is a panic at construction, never a nil dereference on the first create.
func TestQuotationHandlers_PanicOnAMissingDependency(t *testing.T) {
	t.Parallel()
	quotes, orders, numbers := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository(), documentnumbertest.NewFakeAllocator()
	approvals, catalog, policy := approvaltest.NewFakeRepository(), quotationtest.NewFakeCatalog(), quotationtest.Policy{}
	states := quotationtest.SupplyStates{}
	qid := func() quotation.ID { return quotation.ID(uuid.NewString()) }
	oid := func() order.ID { return order.ID(uuid.NewString()) }
	for name, build := range map[string]func(){
		"create, no uow": func() {
			command.NewCreateQuotationHandler(nil, quotes, numbers, catalog, policy, states, std30(), nil, qid)
		},
		"create, no store": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, nil, numbers, catalog, policy, states, std30(), nil, qid)
		},
		"create, no numbers": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, nil, catalog, policy, states, std30(), nil, qid)
		},
		"create, no catalogue": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, nil, policy, states, std30(), nil, qid)
		},
		"create, no policy": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, catalog, nil, states, std30(), nil, qid)
		},
		"create, no supply states": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, catalog, policy, nil, std30(), nil, qid)
		},
		"revise, no supply states": func() {
			command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvals, catalog, policy, nil, std30(), nil)
		},
		"create, no terms": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, catalog, policy, states, nil, nil, qid)
		},
		"create, no ids": func() {
			command.NewCreateQuotationHandler(fakeUoW{}, quotes, numbers, catalog, policy, states, std30(), nil, nil)
		},
		"revise, no catalogue": func() {
			command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvals, nil, policy, states, std30(), nil)
		},
		"revise, no approvals": func() {
			command.NewReviseQuotationHandler(fakeUoW{}, quotes, nil, catalog, policy, states, std30(), nil)
		},
		"revise, no terms": func() {
			command.NewReviseQuotationHandler(fakeUoW{}, quotes, approvals, catalog, policy, states, nil, nil)
		},
		"approve, no uow": func() {
			command.NewApproveQuotationHandler(nil, quotes, orders, approvals, numbers, policy, noSellers, nil, oid)
		},
		"approve, no quotes": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, nil, orders, approvals, numbers, policy, noSellers, nil, oid)
		},
		"approve, no orders": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, nil, approvals, numbers, policy, noSellers, nil, oid)
		},
		"approve, no requests": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, nil, numbers, policy, noSellers, nil, oid)
		},
		"approve, no numbers": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvals, nil, policy, noSellers, nil, oid)
		},
		"approve, no policy": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvals, numbers, nil, noSellers, nil, oid)
		},
		"approve, no sellers": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvals, numbers, policy, nil, nil, oid)
		},
		"approve, no order id": func() {
			command.NewApproveQuotationHandler(fakeUoW{}, quotes, orders, approvals, numbers, policy, noSellers, nil, nil)
		},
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
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	quotes, orders := quotationtest.NewFakeRepository(), ordertest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	create := newCreateQuote(quotes, numbers)
	approve := newApproveQuote(quotes, orders, numbers)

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
	quotes := quotationtest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	numbers.Err = errors.New("sequence unavailable")
	create := newCreateQuote(quotes, numbers)
	_, err := create.Handle(t.Context(), quoteCommand(tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())))
	require.ErrorIs(t, err, numbers.Err)
	require.Empty(t, quotes.Store)
}
