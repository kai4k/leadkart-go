package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ErrAllocationOrder is returned when an allocation names an order that is not the cheque
// customer's (or does not exist): a cheque pays its own customer's orders only.
var ErrAllocationOrder = errors.New("orders cheque: allocation order is not this customer's order")

// ErrChequeOrderCancelled is a re-presentation of a bounced cheque allocated to an order that was cancelled since (409
// cheque_order_cancelled): its clearance would put money on the cancelled order that its cancel never settled. The
// person re-allocates the cheque first.
var ErrChequeOrderCancelled = errors.New("orders cheque: an order the cheque pays is cancelled; re-allocate the cheque before presenting it again")

// ErrFutureDate is returned when a cheque or slip step, a receipt or a credit application is dated after the
// company's business day. The cheque routes map it to HTTP 422 invalid_date; the receipt and credit routes to 422
// date_in_future on the date's field (F19).
var ErrFutureDate = errors.New("orders cheque: the date is after the business day")

// businessClock gives every money command (cheques, receipts, refunds, cancels and their settlement) the company's
// business date: dates are judged on it, never on the UTC date.
type businessClock struct {
	terms InvoiceTermsReader
	now   func() time.Time
}

func (c businessClock) today(ctx context.Context, tid tenant.ID) (time.Time, error) {
	day, _, err := c.businessDay(ctx, tid)
	return day, err
}

// businessDay is the company's business day and its UTC offset in minutes, from one read of the terms: a writer that
// also dates documents by the offset (an invoice's business day of issue) reads the policy once.
func (c businessClock) businessDay(ctx context.Context, tid tenant.ID) (day time.Time, offsetMinutes int, err error) {
	_, offset, err := c.terms.InvoiceTerms(ctx, tid)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("read the business day: %w", err)
	}
	return expiry.BusinessDay(c.now(), offset), offset, nil
}

// dayOr is d, or the business date when d is unset. A d after the business date is
// [ErrFutureDate]: a deposit, a return memo or a notice cannot happen tomorrow, and the cheque's
// date rules (not due, stale) and the Section 138 clocks are judged on these dates.
func (c businessClock) dayOr(ctx context.Context, tid tenant.ID, d time.Time) (time.Time, error) {
	today, err := c.today(ctx, tid)
	if err != nil {
		return time.Time{}, err
	}
	return notAfter(today, d)
}

// notAfter is [businessClock.dayOr] on a business day already read: d, or today when d is unset; a d after today is
// [ErrFutureDate].
func notAfter(today, d time.Time) (time.Time, error) {
	if d.IsZero() {
		return today, nil
	}
	if d.After(today) {
		return time.Time{}, fmt.Errorf("%w: %s is after %s", ErrFutureDate, d.Format(time.DateOnly), today.Format(time.DateOnly))
	}
	return d, nil
}

// notFuture refuses an optional date after the business date (nil passes).
func (c businessClock) notFuture(ctx context.Context, tid tenant.ID, d *time.Time) error {
	if d == nil {
		return nil
	}
	_, err := c.dayOr(ctx, tid, *d)
	return err
}

func newBusinessClock(terms InvoiceTermsReader, now func() time.Time) businessClock {
	if terms == nil {
		panic("command: cheque handlers need the invoice terms (business day)")
	}
	if now == nil {
		panic("newBusinessClock requires a clock")
	}
	return businessClock{terms: terms, now: now}
}

// chequeMoney runs a write of one cheque under its customer's money lock (P, plan 2 Task 3): the cheque is read unlocked for
// its customer (a cheque's customer never changes), P is taken, and only then is the cheque row locked (by the write's
// cheques.UpdateByID). A cheque write locks no order: a money write never waits for an order row (R3).
type chequeMoney struct {
	uow     pg.UnitOfWork
	money   MoneyLocker
	cheques cheque.Repository
}

func newChequeMoney(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository) chequeMoney {
	if uow == nil || money == nil || cheques == nil {
		panic("command: a cheque write needs the unit of work, the money lock and the cheques")
	}
	return chequeMoney{uow: uow, money: money, cheques: cheques}
}

// write runs fn in a unit of work that holds the money lock of cheque id's customer.
func (m chequeMoney) write(ctx context.Context, tid tenant.ID, id cheque.ID, fn func(ctx context.Context) error) error {
	return m.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		c, err := m.cheques.GetByID(ctx, tid, id)
		if err != nil {
			return err
		}
		if err := m.money.LockMoney(ctx, tid, c.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return fn(ctx)
	})
}

// update is [chequeMoney.write] of one cheques.UpdateByID; fn gets the transaction's ctx, so every read and write it makes
// joins the transaction (a second connection would wait for the cheque row this one holds).
func (m chequeMoney) update(ctx context.Context, tid tenant.ID, id cheque.ID, fn func(ctx context.Context, c *cheque.Cheque) (bool, error)) error {
	return m.write(ctx, tid, id, func(ctx context.Context) error {
		return m.cheques.UpdateByID(ctx, tid, id, func(c *cheque.Cheque) (bool, error) { return fn(ctx, c) })
	})
}

// AllocationInput names one order a cheque pays.
type AllocationInput struct {
	OrderID     string
	AmountPaise int64
}

func toAllocations(in []AllocationInput) []cheque.Allocation {
	out := make([]cheque.Allocation, len(in))
	for i, a := range in {
		out[i] = cheque.Allocation{OrderID: a.OrderID, AmountPaise: a.AmountPaise}
	}
	return out
}

// checkAllocationOrders verifies every allocated order exists in the tenant, belongs to the cheque's
// customer and is not cancelled (a cancelled order is owed nothing: clearing a cheque would write a
// payment to it).
func checkAllocationOrders(ctx context.Context, orders order.Repository, tid tenant.ID, customerLeadID string, allocs []AllocationInput) error {
	if len(allocs) == 0 {
		return nil
	}
	ids := make([]order.ID, len(allocs))
	for i, a := range allocs {
		ids[i] = order.ID(a.OrderID)
	}
	found, err := orders.GetByIDs(ctx, tid, ids)
	if err != nil {
		return fmt.Errorf("read the orders of the allocations: %w", err)
	}
	known := make(map[order.ID]*order.Order, len(found))
	for _, o := range found {
		known[o.ID()] = o
	}
	for _, id := range ids {
		o, ok := known[id]
		if !ok || o.CustomerLeadID().String() != customerLeadID || o.State() == order.StateCancelled {
			return ErrAllocationOrder
		}
	}
	return nil
}

// RecordChequeCommand logs a cheque the day it arrives (orders.payments.record: a rep can log
// one in the field; only accounts deposit and clear it).
type RecordChequeCommand struct {
	TenantID       tenant.ID
	CustomerLeadID string
	Number         string
	DraweeBank     string
	DraweeIFSC     string
	DraweeMICR     string
	DrawerName     string
	AmountPaise    int64
	ChequeDate     time.Time
	ReceivedOn     time.Time // zero = the business date
	Notes          string
	Allocations    []AllocationInput
	By             membership.ID
}

// RecordChequeHandler records a cheque, under its customer's money lock.
type RecordChequeHandler struct {
	money  chequeMoney
	orders order.Repository
	clock  businessClock
	newID  func() cheque.ID
}

// NewRecordChequeHandler wires the handler.
func NewRecordChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, orders order.Repository, terms InvoiceTermsReader, now func() time.Time, newID func() cheque.ID) RecordChequeHandler {
	return RecordChequeHandler{money: newChequeMoney(uow, money, cheques), orders: orders, clock: newBusinessClock(terms, now), newID: newID}
}

// Handle returns the new cheque's id. [cheque.ErrDuplicate], [cheque.ErrInvalid] (and its
// siblings) and [ErrAllocationOrder] are the caller's answers.
func (h RecordChequeHandler) Handle(ctx context.Context, cmd RecordChequeCommand) (cheque.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders record_cheque: tenant id required")
	}
	received, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.ReceivedOn)
	if err != nil {
		return "", fmt.Errorf("orders record_cheque: %w", err)
	}
	c, err := cheque.New(cheque.NewInput{
		ID: h.newID(), TenantID: cmd.TenantID, CustomerLeadID: cmd.CustomerLeadID, Number: cmd.Number, DraweeBank: cmd.DraweeBank,
		DraweeIFSC: cmd.DraweeIFSC, DraweeMICR: cmd.DraweeMICR, DrawerName: cmd.DrawerName, AmountPaise: cmd.AmountPaise,
		ChequeDate: cmd.ChequeDate, ReceivedOn: received, Notes: cmd.Notes, Allocations: toAllocations(cmd.Allocations),
		CreatedBy: cmd.By, Now: h.clock.now().UTC(),
	})
	if err != nil {
		return "", fmt.Errorf("orders record_cheque: %w", err)
	}
	// the orders read unlocked before P: an order that is not there or not this customer's never will be, and a
	// cancelled one stays cancelled, so their refusal takes no lock
	if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, cmd.CustomerLeadID, cmd.Allocations); err != nil {
		return "", fmt.Errorf("orders record_cheque: %w", err)
	}
	if err := h.money.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.money.money.LockMoney(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		// and again under P (read unlocked): an order cancel holds its order and this customer's money lock from its
		// cheques-in-hand check to its commit, so a cancel this cheque queued behind is seen (F3b)
		if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, cmd.CustomerLeadID, cmd.Allocations); err != nil {
			return err
		}
		return h.money.cheques.Add(ctx, c)
	}); err != nil {
		return "", fmt.Errorf("orders record_cheque: %w", err)
	}
	return c.ID(), nil
}

// MaxSeriesCheques is how many post-dated cheques one series entry may log (two years of monthly PDCs).
const MaxSeriesCheques = 24

// SeriesCheque is one cheque of a series: its own number, date, amount and allocations.
type SeriesCheque struct {
	Number      string
	ChequeDate  time.Time
	AmountPaise int64
	Allocations []AllocationInput
}

// RecordChequeSeriesCommand logs several cheques of ONE drawer at once (a distributor's monthly PDCs,
// RCV-I14): the drawer, bank and received day are shared; each cheque has its own number, date, amount
// and allocations.
type RecordChequeSeriesCommand struct {
	TenantID       tenant.ID
	CustomerLeadID string
	DraweeBank     string
	DraweeIFSC     string
	DraweeMICR     string
	DrawerName     string
	ReceivedOn     time.Time // zero = the business date
	Notes          string
	Cheques        []SeriesCheque
	By             membership.ID
}

// RecordChequeSeriesHandler records a series in ONE transaction: a duplicate number, a bad allocation
// or any refused cheque refuses the whole series.
type RecordChequeSeriesHandler struct {
	uow     pg.UnitOfWork
	money   MoneyLocker
	cheques cheque.Repository
	orders  order.Repository
	clock   businessClock
	newID   func() cheque.ID
}

// NewRecordChequeSeriesHandler wires the handler.
func NewRecordChequeSeriesHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, orders order.Repository, terms InvoiceTermsReader, now func() time.Time, newID func() cheque.ID) RecordChequeSeriesHandler {
	if money == nil {
		panic("command: NewRecordChequeSeriesHandler needs the money lock")
	}
	return RecordChequeSeriesHandler{uow: uow, money: money, cheques: cheques, orders: orders, clock: newBusinessClock(terms, now), newID: newID}
}

// RecordChequeSeriesResult names the cheques a series logged, in the order given.
type RecordChequeSeriesResult struct {
	ChequeIDs []cheque.ID
}

// Handle logs the series. [cheque.ErrDuplicate] (one of the numbers is in play, or the series repeats
// one), [cheque.ErrInvalid] and [ErrAllocationOrder] refuse the whole series.
func (h RecordChequeSeriesHandler) Handle(ctx context.Context, cmd RecordChequeSeriesCommand) (RecordChequeSeriesResult, error) {
	if cmd.TenantID == "" {
		return RecordChequeSeriesResult{}, errors.New("orders record_cheque_series: tenant id required")
	}
	if n := len(cmd.Cheques); n == 0 || n > MaxSeriesCheques {
		return RecordChequeSeriesResult{}, fmt.Errorf("orders record_cheque_series: %w: a series holds 1 to %d cheques", cheque.ErrInvalid, MaxSeriesCheques)
	}
	received, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.ReceivedOn)
	if err != nil {
		return RecordChequeSeriesResult{}, fmt.Errorf("orders record_cheque_series: %w", err)
	}
	var all []AllocationInput
	for _, s := range cmd.Cheques {
		all = append(all, s.Allocations...)
	}
	// the orders read unlocked before P (their customer and existence never change, a cancel is final), then again under P
	if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, cmd.CustomerLeadID, all); err != nil {
		return RecordChequeSeriesResult{}, fmt.Errorf("orders record_cheque_series: %w", err)
	}
	ids := make([]cheque.ID, 0, len(cmd.Cheques))
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		// under P, so an order cancel this series queued behind is seen (F3b)
		if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, cmd.CustomerLeadID, all); err != nil {
			return err
		}
		for i, s := range cmd.Cheques {
			c, err := cheque.New(cheque.NewInput{
				ID: h.newID(), TenantID: cmd.TenantID, CustomerLeadID: cmd.CustomerLeadID, Number: s.Number, DraweeBank: cmd.DraweeBank,
				DraweeIFSC: cmd.DraweeIFSC, DraweeMICR: cmd.DraweeMICR, DrawerName: cmd.DrawerName, AmountPaise: s.AmountPaise,
				ChequeDate: s.ChequeDate, ReceivedOn: received, Notes: cmd.Notes, Allocations: toAllocations(s.Allocations),
				CreatedBy: cmd.By, Now: h.clock.now().UTC(),
			})
			if err != nil {
				return fmt.Errorf("cheque %d of the series: %w", i+1, err)
			}
			if err := h.cheques.Add(ctx, c); err != nil {
				return fmt.Errorf("cheque %d of the series: %w", i+1, err)
			}
			ids = append(ids, c.ID())
		}
		return nil
	})
	if err != nil {
		return RecordChequeSeriesResult{}, fmt.Errorf("orders record_cheque_series: %w", err)
	}
	return RecordChequeSeriesResult{ChequeIDs: ids}, nil
}

// SetChequeAllocationsCommand replaces the orders a cheque pays (orders.payments.record). By is the
// member making the change (stamped on the lines it adds or changes).
type SetChequeAllocationsCommand struct {
	TenantID    tenant.ID
	ChequeID    cheque.ID
	Allocations []AllocationInput
	By          membership.ID
}

// SetChequeAllocationsHandler replaces a cheque's allocations. On a CLEARED cheque only the unallocated
// rest can be allocated, and the payment of each new line is written in the same transaction (RCV-I1):
// the money is already in the bank.
type SetChequeAllocationsHandler struct {
	money  chequeMoney
	orders order.Repository
	pay    clearanceWriter
	clock  businessClock
}

// NewSetChequeAllocationsHandler wires the handler.
func NewSetChequeAllocationsHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, payments payment.Repository, orders order.Repository, events OutboxEnqueuer, terms InvoiceTermsReader, now func() time.Time, newPaymentID func() payment.ID) SetChequeAllocationsHandler {
	return SetChequeAllocationsHandler{
		money: newChequeMoney(uow, money, cheques), orders: orders,
		pay: newClearanceWriter(payments, events, newPaymentID), clock: newBusinessClock(terms, now),
	}
}

// Handle checks the orders belong to the cheque's customer, then replaces the allocations.
// [cheque.ErrClearedLineFixed] when a cleared line would change.
func (h SetChequeAllocationsHandler) Handle(ctx context.Context, cmd SetChequeAllocationsCommand) error {
	err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context, c *cheque.Cheque) (bool, error) {
		if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, c.CustomerLeadID(), cmd.Allocations); err != nil {
			return false, err
		}
		before := c.Allocations()
		if err := c.Allocate(toAllocations(cmd.Allocations), cmd.By); err != nil {
			return false, err
		}
		if c.State() != cheque.StateCleared {
			return true, nil
		}
		return true, h.payAddedLines(ctx, cmd, c, before)
	})
	if err != nil {
		return fmt.Errorf("orders set_cheque_allocations: %w", err)
	}
	return nil
}

// payAddedLines writes the payments of the lines a cleared cheque's rest was just allocated to, on the
// presentation that cleared and dated the day it cleared, under the customer's money lock the caller holds: no order is
// locked (the payment inserts take only their foreign keys' KEY SHARE lock).
func (h SetChequeAllocationsHandler) payAddedLines(ctx context.Context, cmd SetChequeAllocationsCommand, c *cheque.Cheque, before []cheque.Allocation) error {
	added := c.AddedLines(before)
	if len(added) == 0 {
		return nil
	}
	now := h.clock.now().UTC()
	received := now
	if on := c.ClearedOn(); on != nil && on.Before(now) {
		received = *on
	}
	return h.pay.write(ctx, cmd.TenantID, c, added, cmd.By, received, now)
}

// ChequeDayCommand is a lifecycle step that happens on a day (zero = the business date).
type ChequeDayCommand struct {
	TenantID tenant.ID
	ChequeID cheque.ID
	On       time.Time
	// By is the member who records the step (a settlement or re-presentation closes the bounce's
	// follow-up tasks in their name).
	By membership.ID
}

// OpenSlipReader answers whether a cheque is on a draft deposit slip (it is on at most one).
type OpenSlipReader interface {
	// OpenSlipOf returns the draft slip's number (DS-0007) and true, or false when the cheque is on none.
	OpenSlipOf(ctx context.Context, tenantID tenant.ID, chequeID cheque.ID) (string, bool, error)
}

// ChequeOnOpenSlipError refuses a single-cheque deposit or hand-back of a cheque on a draft slip: it
// would leave the slip undepositable (RCV-I6). It is [depositslip.ErrChequeOnOpenSlip]. Map to 409.
type ChequeOnOpenSlipError struct{ SlipNumber string }

// Error implements error.
func (e *ChequeOnOpenSlipError) Error() string {
	return "orders cheque: the cheque is on draft deposit slip " + e.SlipNumber
}

// Is makes the error match [depositslip.ErrChequeOnOpenSlip].
func (e *ChequeOnOpenSlipError) Is(target error) bool {
	return target == depositslip.ErrChequeOnOpenSlip
}

// notOnOpenSlip refuses a step on a cheque that a draft slip holds. The caller holds the cheque's row
// lock, and a slip takes it before it adds the cheque, so the answer stands for the transaction.
func notOnOpenSlip(ctx context.Context, slips OpenSlipReader, tid tenant.ID, id cheque.ID) error {
	number, on, err := slips.OpenSlipOf(ctx, tid, id)
	if err != nil {
		return fmt.Errorf("read the cheque's open slip: %w", err)
	}
	if on {
		return &ChequeOnOpenSlipError{SlipNumber: number}
	}
	return nil
}

// DepositChequeHandler puts an in-hand cheque to the bank (orders.cheques.reconcile).
type DepositChequeHandler struct {
	money chequeMoney
	slips OpenSlipReader
	clock businessClock
}

// NewDepositChequeHandler wires the handler.
func NewDepositChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, slips OpenSlipReader, terms InvoiceTermsReader, now func() time.Time) DepositChequeHandler {
	if slips == nil {
		panic("command: NewDepositChequeHandler needs the open-slip reader")
	}
	return DepositChequeHandler{money: newChequeMoney(uow, money, cheques), slips: slips, clock: newBusinessClock(terms, now)}
}

// Handle deposits the cheque: [cheque.ErrNotDue] before its date, [cheque.ErrStale] after three months,
// a [*ChequeOnOpenSlipError] while a draft slip holds it (deposit the slip instead).
func (h DepositChequeHandler) Handle(ctx context.Context, cmd ChequeDayCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders deposit_cheque: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context, c *cheque.Cheque) (bool, error) {
		if err := notOnOpenSlip(ctx, h.slips, cmd.TenantID, cmd.ChequeID); err != nil {
			return false, err
		}
		return true, c.Deposit(on)
	}); err != nil {
		return fmt.Errorf("orders deposit_cheque: %w", err)
	}
	return nil
}

// ClearChequeHandler marks a deposited cheque as money: it writes one payment per allocation in
// the same transaction as the state change (orders.cheques.reconcile).
//
// A money write moves no order (one aggregate per transaction, owner 2026-12-15): every cleared line is a full
// payment, and the transaction records one orders.order_paid_by_cheque.v1 per line. An order still waiting for its
// token takes the line as its token in its own transaction ([TakeChequeTokenHandler]).
type ClearChequeHandler struct {
	money chequeMoney
	pay   clearanceWriter
	clock businessClock
}

// NewClearChequeHandler wires the handler.
func NewClearChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, payments payment.Repository, events OutboxEnqueuer, terms InvoiceTermsReader, now func() time.Time, newPaymentID func() payment.ID) ClearChequeHandler {
	return ClearChequeHandler{money: newChequeMoney(uow, money, cheques), pay: newClearanceWriter(payments, events, newPaymentID), clock: newBusinessClock(terms, now)}
}

// clearanceWriter writes the payments a cleared cheque makes: one full payment per allocated line, each with its
// orders.order_paid_by_cheque.v1.
type clearanceWriter struct {
	payments payment.Repository
	events   OutboxEnqueuer
	newPayID func() payment.ID
}

func newClearanceWriter(payments payment.Repository, events OutboxEnqueuer, newPaymentID func() payment.ID) clearanceWriter {
	if events == nil {
		panic("command: the cheque clearance needs the outbox (the paid events)")
	}
	return clearanceWriter{payments: payments, events: events, newPayID: newPaymentID}
}

// write writes the payments of lines of cheque c (all its lines when it just cleared; the lines added to
// its unallocated rest after clearance), orders in id order so two cheques over the same orders queue
// instead of deadlocking, and records one paid event per line in the same transaction.
func (h clearanceWriter) write(ctx context.Context, tid tenant.ID, c *cheque.Cheque, lines []cheque.Allocation, by membership.ID, received, now time.Time) error {
	tenantUUID, err := uuid.Parse(tid.String())
	if err != nil {
		return fmt.Errorf("parse the tenant id: %w", err)
	}
	allocs := slices.Clone(lines)
	slices.SortFunc(allocs, func(a, b cheque.Allocation) int { return strings.Compare(a.OrderID, b.OrderID) })
	for _, a := range allocs {
		p, err := payment.New(payment.NewInput{
			ID: h.newPayID(), TenantID: tid, OrderID: order.ID(a.OrderID), Kind: payment.KindFull,
			Method: payment.MethodCheque, AmountPaise: a.AmountPaise, Notes: "Cheque " + c.Number() + ", " + c.DraweeBank(),
			ReceivedAt: received, RecordedAt: now, RecordedByMembership: by, ChequeID: c.ID().String(), ChequePresentation: c.Presentations(),
		})
		if err != nil {
			return err
		}
		if err := h.payments.Add(ctx, p); err != nil {
			return err
		}
		if err := h.events.EnqueueInTx(ctx, integrationevents.OrderPaidByChequeV1{
			TenantIDClaim: tenantUUID, OrderID: a.OrderID, PaymentID: p.ID().String(), ChequeID: c.ID().String(),
			Presentation: c.Presentations(), AmountPaise: a.AmountPaise, ByMembershipID: by.String(), PaidAtUTC: now,
		}); err != nil {
			return fmt.Errorf("record the paid cheque line: %w", err)
		}
	}
	return nil
}

// ClearChequeCommand clears a cheque. By is the membership that reconciles it.
type ClearChequeCommand struct {
	TenantID tenant.ID
	ChequeID cheque.ID
	On       time.Time
	By       membership.ID
}

// Handle clears the cheque and records its receipts atomically.
func (h ClearChequeHandler) Handle(ctx context.Context, cmd ClearChequeCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders clear_cheque: %w", err)
	}
	err = h.money.write(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context) error {
		return h.clearOne(ctx, cmd.TenantID, cmd.ChequeID, on, cmd.By, false)
	})
	if err != nil {
		return fmt.Errorf("orders clear_cheque: %w", err)
	}
	return nil
}

// clearOne clears one cheque and writes its payments inside the transaction on ctx, which holds the cheque customer's
// money lock; a deposit slip's clearance runs it for every cheque on the slip in ONE transaction. onlyDeposited skips (writes
// nothing for) a cheque that is no longer deposited, such as one the accountant already bounced.
func (h ClearChequeHandler) clearOne(ctx context.Context, tid tenant.ID, id cheque.ID, on time.Time, by membership.ID, onlyDeposited bool) error {
	return h.money.cheques.UpdateByID(ctx, tid, id, func(c *cheque.Cheque) (bool, error) {
		if onlyDeposited && c.State() != cheque.StateDeposited {
			return false, nil
		}
		if err := c.Clear(on); err != nil {
			return false, err
		}
		now := h.clock.now().UTC()
		received := on
		if received.After(now) {
			received = now
		}
		if err := h.pay.write(ctx, tid, c, c.Allocations(), by, received, now); err != nil {
			return false, err
		}
		return true, nil
	})
}

// BounceChequeCommand records the bank's return memo (orders.cheques.reconcile).
type BounceChequeCommand struct {
	TenantID        tenant.ID
	ChequeID        cheque.ID
	On              time.Time // zero = the business date
	Reason          cheque.ReturnReason
	MemoReceivedOn  time.Time // zero = On
	BankChargePaise int64
	// CustomerChargePaise is the charge owed by the customer; nil = the company's
	// payment.cheque_bounce_charge_paise.
	CustomerChargePaise *int64
	// ChargedOrderID names the order that owes the charge; "" = the first (by id) of the cheque's
	// allocated orders that is invoiced, else the first allocated order. A cheque that pays no order
	// needs one named (any order of its customer) when there is a charge.
	ChargedOrderID string
	// By recorded the return memo; Tasks gives the follow-up to them.
	By membership.ID
}

// ChequePolicyReader is the company rules the cheque handlers read: the business day (through
// [InvoiceTermsReader]) and the bounce charge the company passes to a customer.
type ChequePolicyReader interface {
	InvoiceTermsReader
	// ChequeBounceCharge is payment.cheque_bounce_charge_paise (0 = none).
	ChequeBounceCharge(ctx context.Context, tenantID tenant.ID) (int64, error)
}

// BounceChequeHandler records a bounce. A cheque that had already CLEARED (a late return memo) has its
// money taken back in the same transaction: one cheque_return payment per allocation reverses the
// payment the clearance wrote.
type BounceChequeHandler struct {
	money    chequeMoney
	payments payment.Repository
	orders   order.Repository
	events   OutboxEnqueuer
	policy   ChequePolicyReader
	clock    businessClock
	newPayID func() payment.ID
}

// NewBounceChequeHandler wires the handler.
func NewBounceChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, payments payment.Repository, orders order.Repository, events OutboxEnqueuer, policy ChequePolicyReader, now func() time.Time, newPaymentID func() payment.ID) BounceChequeHandler {
	if events == nil {
		panic("command: the cheque bounce needs the outbox (the returned events)")
	}
	return BounceChequeHandler{money: newChequeMoney(uow, money, cheques), payments: payments, orders: orders, events: events, policy: policy, clock: newBusinessClock(policy, now), newPayID: newPaymentID}
}

// Handle records the return facts; the legal clock is derived from them on read.
func (h BounceChequeHandler) Handle(ctx context.Context, cmd BounceChequeCommand) error {
	err := h.money.write(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context) error {
		on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
		if err != nil {
			return err
		}
		memo := cmd.MemoReceivedOn
		if memo.IsZero() {
			memo = on
		} else if err := h.clock.notFuture(ctx, cmd.TenantID, &memo); err != nil {
			return err
		}
		charge, err := h.customerCharge(ctx, cmd)
		if err != nil {
			return err
		}
		return h.money.cheques.UpdateByID(ctx, cmd.TenantID, cmd.ChequeID, func(c *cheque.Cheque) (bool, error) {
			wasCleared := c.State() == cheque.StateCleared
			presentation := c.Presentations()
			allocs := c.Allocations()
			now := h.clock.now().UTC()
			chargedOrder, err := h.chargedOrder(ctx, cmd, c, charge)
			if err != nil {
				return false, err
			}
			if err := c.Bounce(cheque.BounceInput{
				On: on, Reason: cmd.Reason, MemoReceivedOn: memo, BankChargePaise: cmd.BankChargePaise,
				CustomerChargePaise: charge, ChargedOrderID: chargedOrder, Now: now, By: cmd.By,
			}); err != nil {
				return false, err
			}
			if wasCleared {
				if err := h.reverseClearance(ctx, cmd, c, allocs, presentation, on, now); err != nil {
					return false, err
				}
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders bounce_cheque: %w", err)
	}
	return nil
}

// chargedOrder fixes, at the bounce, the order that owes the customer charge (RCV-I3): the one named,
// else the first allocated order that already has an invoice (so the charge is owed at once), else the
// first allocated order. A named order on a cheque that pays none must be an open order of its customer.
func (h BounceChequeHandler) chargedOrder(ctx context.Context, cmd BounceChequeCommand, c *cheque.Cheque, charge int64) (string, error) {
	if charge == 0 {
		return "", nil
	}
	allocs := c.Allocations()
	if cmd.ChargedOrderID != "" {
		if len(allocs) == 0 {
			if err := checkAllocationOrders(ctx, h.orders, cmd.TenantID, c.CustomerLeadID(), []AllocationInput{{OrderID: cmd.ChargedOrderID}}); err != nil {
				return "", err
			}
		}
		return cmd.ChargedOrderID, nil
	}
	if len(allocs) == 0 {
		return "", nil // the domain refuses a charge with no order
	}
	ids := make([]order.ID, len(allocs))
	for i, a := range allocs {
		ids[i] = order.ID(a.OrderID)
	}
	paid, err := h.orders.GetByIDs(ctx, cmd.TenantID, ids) // id order
	if err != nil {
		return "", fmt.Errorf("read the orders the cheque pays: %w", err)
	}
	for _, o := range paid {
		if o.InvoiceID() != "" {
			return o.ID().String(), nil
		}
	}
	slices.Sort(ids)
	return ids[0].String(), nil
}

func (h BounceChequeHandler) customerCharge(ctx context.Context, cmd BounceChequeCommand) (int64, error) {
	if cmd.CustomerChargePaise != nil {
		return *cmd.CustomerChargePaise, nil
	}
	charge, err := h.policy.ChequeBounceCharge(ctx, cmd.TenantID)
	if err != nil {
		return 0, fmt.Errorf("read the bounce charge: %w", err)
	}
	return charge, nil
}

// reverseClearance writes one cheque_return payment per allocation of the presentation that cleared,
// in order id order (the clearance's own order), and records one orders.cheque_payment_returned.v1 per line naming
// the cleared payment it takes back: an order whose token that payment paid gives it back in its own transaction
// ([ReturnChequeTokenHandler]). The money write moves no order.
func (h BounceChequeHandler) reverseClearance(ctx context.Context, cmd BounceChequeCommand, c *cheque.Cheque, allocs []cheque.Allocation, presentation int, on, now time.Time) error {
	tenantUUID, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("parse the tenant id: %w", err)
	}
	slices.SortFunc(allocs, func(a, b cheque.Allocation) int { return strings.Compare(a.OrderID, b.OrderID) })
	received := on
	if received.After(now) {
		received = now
	}
	for _, a := range allocs {
		cleared, err := h.clearedPayment(ctx, cmd.TenantID, order.ID(a.OrderID), c.ID(), presentation)
		if err != nil {
			return err
		}
		p, err := payment.New(payment.NewInput{
			ID: h.newPayID(), TenantID: cmd.TenantID, OrderID: order.ID(a.OrderID), Kind: payment.KindChequeReturn,
			Method: payment.MethodCheque, AmountPaise: a.AmountPaise, Notes: "Cheque " + c.Number() + " returned after clearance",
			ReceivedAt: received, RecordedAt: now, RecordedByMembership: cmd.By, ChequeID: c.ID().String(), ChequePresentation: presentation,
		})
		if err != nil {
			return err
		}
		if err := h.payments.Add(ctx, p); err != nil {
			return err
		}
		if err := h.events.EnqueueInTx(ctx, integrationevents.ChequePaymentReturnedV1{
			TenantIDClaim: tenantUUID, OrderID: a.OrderID, PaymentID: cleared.String(), ChequeID: c.ID().String(),
			Presentation: presentation, ByMembershipID: cmd.By.String(), ReturnedAtUTC: now,
		}); err != nil {
			return fmt.Errorf("record the returned cheque line: %w", err)
		}
	}
	return nil
}

// clearedPayment is the payment the cleared presentation of cheque id wrote to the order (one per order: a cheque
// allocates an order once). None is a broken ledger, never a refusal.
func (h BounceChequeHandler) clearedPayment(ctx context.Context, tid tenant.ID, oid order.ID, id cheque.ID, presentation int) (payment.ID, error) {
	paid, err := h.payments.ListByOrder(ctx, tid, oid)
	if err != nil {
		return "", fmt.Errorf("read the payments a cheque made: %w", err)
	}
	for _, p := range paid {
		if p.ChequeID() == id.String() && p.ChequePresentation() == presentation && p.Kind() != payment.KindChequeReturn {
			return p.ID(), nil
		}
	}
	return "", fmt.Errorf("orders cheque: the cleared payment of cheque %s presentation %d on order %s is missing", id, presentation, oid)
}

// RepresentChequeHandler takes a bounced cheque back into hand (orders.cheques.reconcile).
type RepresentChequeHandler struct {
	money  chequeMoney
	orders order.Repository
	clock  businessClock
}

// NewRepresentChequeHandler wires the handler.
func NewRepresentChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, orders order.Repository, terms InvoiceTermsReader,
	now func() time.Time) RepresentChequeHandler {
	if orders == nil {
		panic("command: NewRepresentChequeHandler needs the orders")
	}
	return RepresentChequeHandler{money: newChequeMoney(uow, money, cheques), orders: orders, clock: newBusinessClock(terms, now)}
}

// Handle re-presents the cheque unless it has gone stale, or an order it pays was cancelled since it bounced
// ([ErrChequeOrderCancelled]). That is read under the customer's money lock, which an order cancel holds from its
// cheques-in-hand check to its commit: a cancel that committed first is seen here, and one that waited sees the cheque in
// hand and refuses. So a re-presented cheque never brings money onto an order its cancel has settled.
func (h RepresentChequeHandler) Handle(ctx context.Context, cmd ChequeDayCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders represent_cheque: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context, c *cheque.Cheque) (bool, error) {
		if err := c.Represent(on, cmd.By); err != nil {
			return false, err
		}
		return true, h.noCancelledOrder(ctx, cmd.TenantID, c.Allocations())
	}); err != nil {
		return fmt.Errorf("orders represent_cheque: %w", err)
	}
	return nil
}

// noCancelledOrder refuses ([ErrChequeOrderCancelled]) while an order of allocs is cancelled, read in the caller's
// transaction without a lock on the order (R3).
func (h RepresentChequeHandler) noCancelledOrder(ctx context.Context, tid tenant.ID, allocs []cheque.Allocation) error {
	if len(allocs) == 0 {
		return nil
	}
	ids := make([]order.ID, len(allocs))
	for i, a := range allocs {
		ids[i] = order.ID(a.OrderID)
	}
	orders, err := h.orders.GetByIDs(ctx, tid, ids)
	if err != nil {
		return fmt.Errorf("read the orders the cheque pays: %w", err)
	}
	for _, o := range orders {
		if o.State() == order.StateCancelled {
			return fmt.Errorf("%w: order %s", ErrChequeOrderCancelled, o.ID())
		}
	}
	return nil
}

// ReturnChequeCommand hands an in-hand cheque back to the drawer.
type ReturnChequeCommand struct {
	TenantID tenant.ID
	ChequeID cheque.ID
	On       time.Time
	Reason   string
}

// ReturnChequeHandler hands a cheque back (orders.cheques.reconcile).
type ReturnChequeHandler struct {
	money chequeMoney
	slips OpenSlipReader
	clock businessClock
}

// NewReturnChequeHandler wires the handler.
func NewReturnChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, slips OpenSlipReader, terms InvoiceTermsReader, now func() time.Time) ReturnChequeHandler {
	if slips == nil {
		panic("command: NewReturnChequeHandler needs the open-slip reader")
	}
	return ReturnChequeHandler{money: newChequeMoney(uow, money, cheques), slips: slips, clock: newBusinessClock(terms, now)}
}

// Handle returns the cheque to its drawer, with a reason; a [*ChequeOnOpenSlipError] while a draft
// slip holds it (take it off the slip first).
func (h ReturnChequeHandler) Handle(ctx context.Context, cmd ReturnChequeCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders return_cheque: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context, c *cheque.Cheque) (bool, error) {
		if err := notOnOpenSlip(ctx, h.slips, cmd.TenantID, cmd.ChequeID); err != nil {
			return false, err
		}
		return true, c.ReturnToDrawer(on, cmd.Reason)
	}); err != nil {
		return fmt.Errorf("orders return_cheque: %w", err)
	}
	return nil
}

// ChequeNoticeCommand records the Section 138 demand notice (orders.cheques.reconcile).
type ChequeNoticeCommand struct {
	TenantID tenant.ID
	ChequeID cheque.ID
	SentOn   time.Time  // zero = the business date
	ServedOn *time.Time // when known; the 15 days run from it
	By       membership.ID
}

// ChequeNoticeHandler records a notice.
type ChequeNoticeHandler struct {
	money chequeMoney
	clock businessClock
}

// NewChequeNoticeHandler wires the handler.
func NewChequeNoticeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, terms InvoiceTermsReader, now func() time.Time) ChequeNoticeHandler {
	return ChequeNoticeHandler{money: newChequeMoney(uow, money, cheques), clock: newBusinessClock(terms, now)}
}

// Handle stores the notice dates on the open return.
func (h ChequeNoticeHandler) Handle(ctx context.Context, cmd ChequeNoticeCommand) error {
	sent, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.SentOn)
	if err != nil {
		return fmt.Errorf("orders cheque_notice: %w", err)
	}
	if err := h.clock.notFuture(ctx, cmd.TenantID, cmd.ServedOn); err != nil {
		return fmt.Errorf("orders cheque_notice: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(_ context.Context, c *cheque.Cheque) (bool, error) {
		return true, c.SendNotice(sent, cmd.ServedOn, cmd.By)
	}); err != nil {
		return fmt.Errorf("orders cheque_notice: %w", err)
	}
	return nil
}

// FileChequeComplaintHandler records the day the Section 138 complaint was filed
// (orders.cheques.reconcile); the command's On is the filing day (zero = the business date).
type FileChequeComplaintHandler struct {
	money chequeMoney
	clock businessClock
}

// NewFileChequeComplaintHandler wires the handler.
func NewFileChequeComplaintHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, terms InvoiceTermsReader, now func() time.Time) FileChequeComplaintHandler {
	return FileChequeComplaintHandler{money: newChequeMoney(uow, money, cheques), clock: newBusinessClock(terms, now)}
}

// Handle stores the filing day on the open return: the legal clock reads "complaint filed".
func (h FileChequeComplaintHandler) Handle(ctx context.Context, cmd ChequeDayCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders file_cheque_complaint: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(_ context.Context, c *cheque.Cheque) (bool, error) {
		return true, c.FileComplaint(on, cmd.By)
	}); err != nil {
		return fmt.Errorf("orders file_cheque_complaint: %w", err)
	}
	return nil
}

// SettleChequeHandler records that the drawer paid after the bounce (orders.cheques.reconcile).
type SettleChequeHandler struct {
	money chequeMoney
	clock businessClock
}

// NewSettleChequeHandler wires the handler.
func NewSettleChequeHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, terms InvoiceTermsReader, now func() time.Time) SettleChequeHandler {
	return SettleChequeHandler{money: newChequeMoney(uow, money, cheques), clock: newBusinessClock(terms, now)}
}

// Handle stops the legal clock.
func (h SettleChequeHandler) Handle(ctx context.Context, cmd ChequeDayCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders settle_cheque: %w", err)
	}
	if err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(_ context.Context, c *cheque.Cheque) (bool, error) {
		return true, c.Settle(on, cmd.By)
	}); err != nil {
		return fmt.Errorf("orders settle_cheque: %w", err)
	}
	return nil
}
