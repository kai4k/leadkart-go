package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// ReceivableLedger is the write side of the receivables projection that a person changes by
// hand: a due-date extension and a reminder. Every method joins the transaction on ctx. The
// projection is not an aggregate (invoices are append-only); the rules live in [receivable].
type ReceivableLedger interface {
	// DueDateOf locks the invoice's receivable row and returns the instant the invoice was
	// issued and its current due date, or [receivable.ErrNotFound].
	DueDateOf(ctx context.Context, tenantID tenant.ID, invoiceID string) (issuedAt, dueOn time.Time, err error)
	// ExtendDueDate sets the receivable's due date and appends the history row.
	ExtendDueDate(ctx context.Context, change DueDateChange) error
	// AddReminder appends a reminder-log row and stamps the receivable's last_reminded_at.
	AddReminder(ctx context.Context, r ReminderEntry) error
}

// DueDateChange is one extension of a due date.
type DueDateChange struct {
	ID        string
	TenantID  tenant.ID
	InvoiceID string
	From, To  time.Time
	Reason    string
	By        membership.ID
	At        time.Time
}

// ReminderEntry is one reminder sent to a customer.
type ReminderEntry struct {
	ID        string
	TenantID  tenant.ID
	InvoiceID string
	Channel   receivable.Channel
	Note      string
	By        membership.ID
	At        time.Time
}

// ChangeDueDateCommand moves an invoice's due date (orders.credit.manage). The printed due date
// on the invoice never changes; only the receivable's current one does, with its history.
type ChangeDueDateCommand struct {
	TenantID  tenant.ID
	InvoiceID string
	DueOn     time.Time
	Reason    string
	By        membership.ID
}

// ChangeDueDateHandler runs the extension in one transaction.
type ChangeDueDateHandler struct {
	uow    pg.UnitOfWork
	ledger ReceivableLedger
	terms  InvoiceTermsReader
	now    func() time.Time
	newID  func() string
}

// NewChangeDueDateHandler wires the handler.
func NewChangeDueDateHandler(uow pg.UnitOfWork, ledger ReceivableLedger, terms InvoiceTermsReader, now func() time.Time, newID func() string) ChangeDueDateHandler {
	if now == nil {
		panic("NewChangeDueDateHandler requires a clock")
	}
	return ChangeDueDateHandler{uow: uow, ledger: ledger, terms: terms, now: now, newID: newID}
}

// Handle validates against the invoice's own date, then writes. [receivable.ErrNotFound] and
// [receivable.ErrInvalid] are the caller's answers.
func (h ChangeDueDateHandler) Handle(ctx context.Context, cmd ChangeDueDateCommand) error {
	if cmd.TenantID == "" || cmd.InvoiceID == "" {
		return errors.New("orders change_due_date: tenant and invoice id required")
	}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		issuedAt, from, err := h.ledger.DueDateOf(ctx, cmd.TenantID, cmd.InvoiceID)
		if err != nil {
			return err
		}
		_, offset, err := h.terms.InvoiceTerms(ctx, cmd.TenantID)
		if err != nil {
			return fmt.Errorf("read the business day: %w", err)
		}
		reason, err := receivable.CheckDueDateChange(expiry.BusinessDay(issuedAt, offset), from, cmd.DueOn, cmd.Reason)
		if err != nil {
			return err
		}
		return h.ledger.ExtendDueDate(ctx, DueDateChange{
			ID: h.newID(), TenantID: cmd.TenantID, InvoiceID: cmd.InvoiceID, From: from, To: cmd.DueOn,
			Reason: reason, By: cmd.By, At: h.now().UTC(),
		})
	})
	if err != nil {
		return fmt.Errorf("orders change_due_date: %w", err)
	}
	return nil
}

// LogReminderCommand records that a customer was reminded about an invoice
// (orders.payments.record).
type LogReminderCommand struct {
	TenantID  tenant.ID
	InvoiceID string
	Channel   receivable.Channel
	Note      string
	By        membership.ID
}

// LogReminderHandler appends the log row and stamps the receivable.
type LogReminderHandler struct {
	uow    pg.UnitOfWork
	ledger ReceivableLedger
	now    func() time.Time
	newID  func() string
}

// NewLogReminderHandler wires the handler.
func NewLogReminderHandler(uow pg.UnitOfWork, ledger ReceivableLedger, now func() time.Time, newID func() string) LogReminderHandler {
	if now == nil {
		panic("NewLogReminderHandler requires a clock")
	}
	return LogReminderHandler{uow: uow, ledger: ledger, now: now, newID: newID}
}

// Handle returns the id of the new log row.
func (h LogReminderHandler) Handle(ctx context.Context, cmd LogReminderCommand) (string, error) {
	if cmd.TenantID == "" || cmd.InvoiceID == "" {
		return "", errors.New("orders log_reminder: tenant and invoice id required")
	}
	note, err := receivable.CheckReminder(cmd.Channel, cmd.Note)
	if err != nil {
		return "", fmt.Errorf("orders log_reminder: %w", err)
	}
	id := h.newID()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.ledger.AddReminder(ctx, ReminderEntry{
			ID: id, TenantID: cmd.TenantID, InvoiceID: cmd.InvoiceID, Channel: cmd.Channel, Note: note, By: cmd.By, At: h.now().UTC(),
		})
	})
	if err != nil {
		return "", fmt.Errorf("orders log_reminder: %w", err)
	}
	return id, nil
}
