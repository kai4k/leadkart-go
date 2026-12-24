package command_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeMoneyLock records the customers whose money lock a handler took, in the order taken.
type fakeMoneyLock struct{ locked []string }

func (f *fakeMoneyLock) LockMoney(_ context.Context, _ tenancy.ID, lead string) error {
	f.locked = append(f.locked, lead)
	return nil
}

func (f *fakeMoneyLock) LockMoneyOfMany(_ context.Context, _ tenancy.ID, leads []string) error {
	sorted := slices.Clone(leads)
	slices.Sort(sorted)
	f.locked = append(f.locked, slices.Compact(sorted)...)
	return nil
}

// hookedLock is a money lock that runs then once, the moment a handler takes it: the commit of another writer this one
// queued behind on the customer's money lock.
type hookedLock struct {
	*fakeMoneyLock
	then func()
}

func (l *hookedLock) LockMoney(ctx context.Context, tid tenancy.ID, lead string) error {
	if then := l.then; then != nil {
		l.then = nil
		then()
	}
	return l.fakeMoneyLock.LockMoney(ctx, tid, lead)
}

// noOrderLocks is an order repository a money write may read but never lock: a row lock of an order under the
// customer's money lock is the wait the lock rules forbid (R3).
type noOrderLocks struct {
	*ordertest.FakeRepository
	t *testing.T
}

func (r noOrderLocks) UpdateByID(context.Context, tenancy.ID, order.ID, func(*order.Order) (bool, error)) error {
	r.t.Helper()
	r.t.Fatal("a money write locked an order row (orders.UpdateByID)")
	return nil
}

// Plan 2 T3: a write-off is a money write. It takes the customer's money lock (P) for the order's customer, read
// unlocked from the order, and never the order's row lock.
func TestPostWriteOff_TakesTheMoneyLockNotTheOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	oid := w.order()
	o, err := w.orders.GetByID(t.Context(), w.tid, oid)
	require.NoError(t, err)
	money := &fakeMoneyLock{}
	res, err := command.NewPostWriteOffHandler(fakeUoW{}, money, noOrderLocks{FakeRepository: w.orders, t: t}, w.writeOffs, w.approvals, w.balances,
		w.numbers, w.policy, now, func() writeoff.ID { return writeoff.ID(uuid.NewString()) }, func() approval.ID { return approval.ID(uuid.NewString()) }).
		Handle(t.Context(), command.PostWriteOffCommand{TenantID: w.tid, OrderID: oid, AmountPaise: 50000, Reason: "short payment on delivery", PostedBy: caller(accManager, 20)})
	require.NoError(t, err)
	require.True(t, res.Posted)
	require.Equal(t, []string{o.CustomerLeadID().String()}, money.locked, "the customer's money lock, once")
}

// Plan 2 T3: issuing an invoice records one orders.invoice_issued.v1 naming the order's customer, the invoice and the
// issuer pair as the command gave it: a member's membership, or an operator's person with no membership.
func TestInvoiceOrder_PublishesInvoiceIssued(t *testing.T) {
	t.Parallel()
	member := memberid.ID(uuid.NewString())
	operator := uuid.NewString()
	for name, author := range map[string]invoice.Issuer{
		"a member":    {MembershipID: member},
		"an operator": {OperatorPersonID: operator},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			orders, tid, orderID, _, lead := packedOrder(t)
			o, err := orders.GetByID(t.Context(), tid, orderID)
			require.NoError(t, err)
			events := &fakeEnqueuer{}
			deps := invoiceDeps(stockFresh(), orders)
			deps.Events = events
			invoices := invoicetest.NewFakeRepository()
			res, err := command.NewInvoiceOrderHandler(fakeUoW{}, orders, invoices, invoicenumbertest.NewFakeAllocator(), deps, now, invID).
				Handle(t.Context(), command.InvoiceOrderCommand{TenantID: tid, OrderID: orderID, IssuedByMembership: member, Author: author})
			require.NoError(t, err)
			var issued []integrationevents.InvoiceIssuedV1
			for _, e := range events.events {
				if ev, ok := e.(integrationevents.InvoiceIssuedV1); ok {
					issued = append(issued, ev)
				}
			}
			require.Len(t, issued, 1, "one event per issue")
			e := issued[0]
			require.Equal(t, res.InvoiceID.String(), e.InvoiceID)
			require.Equal(t, tid.String(), e.TenantIDClaim.String())
			require.Equal(t, orderID.String(), e.OrderID)
			require.Equal(t, lead, e.CustomerLeadID)
			require.Equal(t, res.NumberDisplay, e.Number)
			require.Equal(t, o.Totals().GrandTotalPaise, e.GrandTotalPaise)
			require.Equal(t, author.MembershipID.String(), e.IssuedByMembershipID)
			require.Equal(t, author.OperatorPersonID, e.IssuedByOperatorPersonID)
			inv, err := invoices.GetByID(t.Context(), tid, res.InvoiceID)
			require.NoError(t, err)
			require.Equal(t, author, inv.Issuer(), "the invoice stores the pair")
			require.Positive(t, e.EwayValuePaise)
			require.Equal(t, inv.EwayValuePaise(), e.EwayValuePaise)
		})
	}
}

// fakeReceivables records each refresh, and whether the customer's money lock was taken before it.
type fakeReceivables struct {
	money     *fakeMoneyLock
	refreshed []order.ID
	unlocked  int
}

func (f *fakeReceivables) RefreshReceivable(_ context.Context, _ tenancy.ID, oid order.ID) error {
	if len(f.money.locked) == 0 {
		f.unlocked++
	}
	f.refreshed = append(f.refreshed, oid)
	return nil
}

// Plan 2 T3: the invoice's money step takes the customer's money lock, then recomputes the receivable; a malformed event
// (no customer, or an invoice that is not there) is refused before any lock.
func TestOpenInvoiceReceivable_LocksTheCustomerBeforeTheRefresh(t *testing.T) {
	t.Parallel()
	r := newTokenRig(t)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.RecordToken(receiptToken(), r.by, now())
	}))
	inv := r.issue(t, invoice.Issuer{MembershipID: r.by})
	money := &fakeMoneyLock{}
	recv := &fakeReceivables{money: money}
	h := command.NewOpenInvoiceReceivableHandler(fakeUoW{}, money, recv, r.tokens())
	cmd := command.OpenInvoiceReceivableCommand{TenantID: r.tid, InvoiceID: inv, OrderID: r.orderID, CustomerLeadID: r.lead}
	require.NoError(t, h.Handle(t.Context(), cmd))
	require.Equal(t, []string{r.lead}, money.locked)
	require.Equal(t, []order.ID{r.orderID}, recv.refreshed)
	require.Zero(t, recv.unlocked, "the refresh ran under the lock")

	bad := cmd
	bad.CustomerLeadID = ""
	require.ErrorIs(t, h.Handle(t.Context(), bad), invoice.ErrInvalid)
	missing := cmd
	missing.InvoiceID = invoice.ID(uuid.NewString())
	require.ErrorIs(t, h.Handle(t.Context(), missing), invoice.ErrNotFound)
	require.Len(t, money.locked, 1, "a malformed event takes no lock")
}

var _ pg.UnitOfWork = fakeUoW{}
