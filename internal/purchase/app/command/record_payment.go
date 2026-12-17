package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// WarningCashOverLimit is returned (never an error) when cash paid to one supplier in a day goes above
// 10,000 rupees: Income Tax Act s.40A(3) disallows the expense, so the person is told, not stopped.
const WarningCashOverLimit = "cash_over_limit"

// RecordPaymentCommand is the input of POST /purchase/payments.
type RecordPaymentCommand struct {
	TenantID tenant.ID
	// Actor stamps the payment's creator and allocates its number (the membership of the token, as every purchase
	// document is stamped).
	Actor membership.ID
	// Author authors the applications made at entry: a member, or LeadKart's operator person inside an impersonation
	// session (the real author, as POST /credit-applications records it). Required when Applications are given.
	Author      creditapplication.Author
	SupplierID  string
	AmountPaise int64
	Method      payment.Method
	Reference   string
	PaidOn      time.Time
	// Applications set the payment against named bills and opening payables as it is entered; what is left is
	// an advance on account.
	Applications []creditapplication.Line
}

// RecordPaymentResult carries the payment's id, its number and any warning.
type RecordPaymentResult struct {
	PaymentID payment.ID
	Number    string
	Warnings  []string
}

// RecordPaymentHandler records a supplier payment: ONE tenant transaction under the supplier's money lock
// ([creditSettlement]; so two payments racing for one bill queue and cannot both take it). Every refusal is decided
// before its first write: the bills and opening payables it is applied to are refused from an unlocked read if they
// are not there or another supplier's, then checked under the lock as they stand; only then does it take the
// payment's number and write the payment row, then settle each target under its row lock in the order the request
// names them, then its applications (one batch, source the new payment, applied on the day it was paid, by the
// person who entered it).
type RecordPaymentHandler struct {
	uow       pg.TenantUnitOfWork
	money     MoneyLocker
	payments  payment.Repository
	apps      creditapplication.Repository
	settle    creditSettlement
	suppliers supplier.Repository
	cash      CashLedger
	numbers   docnumber.Allocator
	now       func() time.Time
	newID     func() payment.ID
	newAppID  func() creditapplication.ID
}

// NewRecordPaymentHandler wires the handler; now, newID and newAppID are required.
func NewRecordPaymentHandler(uow pg.TenantUnitOfWork, money MoneyLocker, targets TargetReader, payments payment.Repository, apps creditapplication.Repository, bills bill.Repository, openings openingpayable.Repository, suppliers supplier.Repository, cash CashLedger, numbers docnumber.Allocator, now func() time.Time, newID func() payment.ID, newAppID func() creditapplication.ID) RecordPaymentHandler {
	if targets == nil {
		panic("command: NewRecordPaymentHandler parties is required")
	}
	if newID == nil || newAppID == nil {
		panic("command: NewRecordPaymentHandler newID and newAppID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return RecordPaymentHandler{uow: uow, money: money, payments: payments, apps: apps, settle: creditSettlement{bills: bills, openings: openings, parties: targets, balances: targets},
		suppliers: suppliers, cash: cash, numbers: numbers, now: now, newID: newID, newAppID: newAppID}
}

// Handle records the payment. A supplier switched off can still be paid: what is owed stays owed. Refusals, the first
// met answering (one contract with the customer's receipt in orders; a refusal writes nothing and takes no number):
//
//  1. decided by the command alone, before any row is read: creditapplication.ErrInvalid (the applications' shape),
//     so it answers even for a supplier that is not there; payment.ErrInvalid (the payment's own fields, or
//     applications above its amount: [payment.CheckNew]);
//  2. immutable facts, from an unlocked read before the supplier's money lock: supplier.ErrNotFound; then each
//     target in request order, not there, then another supplier's (a *settlement.LineError on target_id,
//     [creditSettlement.refuseOtherTargets]);
//  3. under the lock, each line in request order against its target as it stands: target_not_open,
//     applied_before_document, exceeds_outstanding ([creditSettlement.check], every target's balance in one read);
//  4. last, payment.ErrDuplicateReference: a non-empty reference a live payment of the company already carries,
//     which only the payment's insert can tell (the rollback gives the number back).
func (h RecordPaymentHandler) Handle(ctx context.Context, cmd RecordPaymentCommand) (RecordPaymentResult, error) {
	if err := requireTenant("record payment", cmd.TenantID); err != nil {
		return RecordPaymentResult{}, err
	}
	id, now := h.newID(), h.now()
	var batch *creditapplication.Batch // none when the payment is applied to nothing yet
	var applied int64
	if len(cmd.Applications) > 0 {
		var err error
		if batch, err = h.applications(cmd, id, now); err != nil {
			return RecordPaymentResult{}, err
		}
		applied = batch.TotalPaise()
	}
	in := payment.NewInput{ID: id, TenantID: cmd.TenantID, Actor: authorMember(cmd.Actor, cmd.Author), SupplierID: cmd.SupplierID, AmountPaise: cmd.AmountPaise,
		Method: cmd.Method, Reference: cmd.Reference, PaidOn: cmd.PaidOn, AppliedPaise: applied, OperatorPersonID: cmd.Author.OperatorPersonID, Now: now}
	if err := payment.CheckNew(in); err != nil {
		return RecordPaymentResult{}, err
	}
	var out RecordPaymentResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if _, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(cmd.SupplierID)); err != nil {
			return err
		}
		if err := h.settle.refuseOtherTargets(ctx, cmd.TenantID, cmd.SupplierID, cmd.Applications); err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.SupplierID); err != nil {
			return err
		}
		if err := h.settle.check(ctx, cmd.TenantID, cmd.PaidOn, cmd.Applications); err != nil {
			return err
		}
		warnings, err := h.cashWarning(ctx, cmd)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindPayment)
		if err != nil {
			return fmt.Errorf("record payment: %w", err)
		}
		in.NumberSeq = seq
		p, err := payment.New(in)
		if err != nil {
			return err
		}
		// the payment first, so its fact reaches the outbox before the bills it pays (cause, then effect); the lines
		// were checked above, so a refusal of the insert is the only one left to meet here
		if err := h.payments.Add(ctx, p); err != nil {
			return err
		}
		if err := h.settle.apply(ctx, cmd.TenantID, false, cmd.PaidOn, cmd.Applications, now); err != nil {
			return err
		}
		if batch != nil {
			if err := h.apps.Add(ctx, batch); err != nil {
				return err
			}
		}
		out = RecordPaymentResult{PaymentID: p.ID(), Number: docnumber.Format(docnumber.KindPayment, seq), Warnings: warnings}
		return nil
	})
	return out, err
}

// applications is the batch of the payment's applications at entry, shaped before any row is touched: source the
// new payment, applied on the day it was paid, by its author (cmd.Author).
func (h RecordPaymentHandler) applications(cmd RecordPaymentCommand, id payment.ID, now time.Time) (*creditapplication.Batch, error) {
	return creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: cmd.SupplierID,
		SourceKind: creditapplication.SourcePayment, SourceID: id.String(), AppliedOn: cmd.PaidOn, Lines: cmd.Applications,
		Author: cmd.Author, Now: now, NewID: h.newAppID})
}

// cashWarning names the s.40A(3) warning when this payment takes the day's cash to one supplier over the limit.
func (h RecordPaymentHandler) cashWarning(ctx context.Context, cmd RecordPaymentCommand) ([]string, error) {
	if cmd.Method != payment.MethodCash {
		return nil, nil
	}
	already, err := h.cash.CashPaidOn(ctx, cmd.TenantID, cmd.SupplierID, cmd.PaidOn)
	if err != nil {
		return nil, fmt.Errorf("record payment: cash paid today: %w", err)
	}
	if already+cmd.AmountPaise > payment.CashWarningPaise {
		return []string{WarningCashOverLimit}, nil
	}
	return nil, nil
}

// authorMember is the member who authors a document: the session membership (which also allocates its number), or none when
// LeadKart's operator person authored it (the document has exactly one author; the session membership is never stored as it).
func authorMember(session membership.ID, author creditapplication.Author) membership.ID {
	if author.OperatorPersonID != "" {
		return ""
	}
	return session
}
