package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// CompensateOrderCancellationCommand is the saga compensation for an order
// cancelled at/after invoicing (ADR 0063 §4): mint a cancellation note that
// financially reverses the invoice. Driven by the OrderCancelled subscriber.
type CompensateOrderCancellationCommand struct {
	TenantID           tenant.ID
	OrderID            order.ID
	PriorState         order.State
	Reason             string
	IssuedByMembership membership.ID
}

// CompensateOrderCancellationHandler looks up the order's invoice and mints a
// cancellation note for its grand total. Pre-invoice cancellations are a
// financial no-op (nothing issued yet). Post-delivery cancellations are NOT
// auto-reversed: per BRD §A-014 a post-delivery return is an operator-driven
// credit note (amount may be partial) — the subscriber logs and acks.
type CompensateOrderCancellationHandler struct {
	invoices    invoice.Repository
	creditNotes creditnote.Repository
	mint        MintCreditNoteHandler
}

// NewCompensateOrderCancellationHandler wires the handler.
func NewCompensateOrderCancellationHandler(invoices invoice.Repository, creditNotes creditnote.Repository, mint MintCreditNoteHandler) CompensateOrderCancellationHandler {
	return CompensateOrderCancellationHandler{invoices: invoices, creditNotes: creditNotes, mint: mint}
}

// CompensateOrderCancellationResult reports whether a note was minted this
// call (false on replays and on prior states needing no reversal).
type CompensateOrderCancellationResult struct {
	CreditNoteID creditnote.ID
	Minted       bool
}

// Handle mints the cancellation note. Idempotent: a replay surfaces
// [creditnote.ErrCancellationAlreadyExists] from the partial unique index and
// is treated as success (Minted=false).
func (h CompensateOrderCancellationHandler) Handle(ctx context.Context, cmd CompensateOrderCancellationCommand) (CompensateOrderCancellationResult, error) {
	if cmd.PriorState != order.StateInvoiced && cmd.PriorState != order.StateDispatched {
		// Pre-invoice cancel (nothing issued) or post-delivery cancel
		// (operator-driven return) — no automatic reversal.
		return CompensateOrderCancellationResult{}, nil
	}
	inv, err := h.invoices.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		// invoiced/dispatched implies the invoice row exists; retry until
		// visible (at-least-once redelivery handles transient lag).
		return CompensateOrderCancellationResult{}, fmt.Errorf("orders compensate_cancellation: load invoice: %w", err)
	}
	// The note reverses what the invoice still stands for: every line's taxable
	// value and heads less the credit notes already issued (an operator return
	// before the cancel), with what is left of the round-off. A replay finds
	// nothing left. A note minted between this read and the mint below fails the
	// mint's own line caps and the subscriber retries.
	existing, err := h.creditNotes.ListByInvoice(ctx, cmd.TenantID, inv.ID())
	if err != nil {
		return CompensateOrderCancellationResult{}, fmt.Errorf("orders compensate_cancellation: list notes: %w", err)
	}
	lines, err := creditnote.Remainder(inv, existing, salesTax)
	if err != nil {
		return CompensateOrderCancellationResult{}, fmt.Errorf("orders compensate_cancellation: %w", err)
	}
	if len(lines) == 0 {
		return CompensateOrderCancellationResult{}, nil // already fully reversed (replay)
	}
	res, err := h.mint.Handle(ctx, MintCreditNoteCommand{
		TenantID:           cmd.TenantID,
		InvoiceID:          inv.ID(),
		Kind:               invoicenumber.KindCancellationNote.String(),
		Reason:             cancellationNoteReason(cmd.Reason),
		Lines:              lines,
		IssuedByMembership: cmd.IssuedByMembership,
	})
	if err != nil {
		if errors.Is(err, creditnote.ErrCancellationAlreadyExists) {
			return CompensateOrderCancellationResult{}, nil // replay — note already minted
		}
		return CompensateOrderCancellationResult{}, fmt.Errorf("orders compensate_cancellation: %w", err)
	}
	return CompensateOrderCancellationResult{CreditNoteID: res.CreditNoteID, Minted: true}, nil
}

// cancellationNoteReason is the reason a cancellation note carries: a fixed
// prefix, then the cancel reason. The cancel route accepts a reason as long as
// the note's whole limit, so the composed text is clipped to
// [creditnote.MaxReasonChars] characters (runes, the unit of the column CHECK):
// an accepted cancel must always be able to reverse its invoice. The full
// reason stays on the order (orders.cancellation_reason).
func cancellationNoteReason(cancelReason string) string {
	r := []rune("order cancelled: " + cancelReason)
	if len(r) > creditnote.MaxReasonChars {
		r = r[:creditnote.MaxReasonChars]
	}
	return string(r)
}

// MintCreditNoteCommand allocates a gapless credit-note / cancellation-note
// number and mints the CreditNote against an invoice — one UoW tx (number +
// row commit together). Cancellation notes are minted by the order-cancel
// compensation subscriber (pre-delivery); credit notes by post-delivery
// returns (ADR 0063 §4, BRD §A-014).
type MintCreditNoteCommand struct {
	TenantID  tenant.ID
	InvoiceID invoice.ID
	Kind      string // "credit_note" | "cancellation_note"
	Reason    string
	// Lines are the invoice lines credited, by taxable value; the heads are worked out on the
	// invoice's basis by the sales tax rule (GOR-I6).
	Lines              []creditnote.LineRequest
	IssuedByMembership membership.ID
}

// MintCreditNoteResult returns the new credit-note ID + display number.
type MintCreditNoteResult struct {
	CreditNoteID  creditnote.ID
	NumberDisplay string
}

// MintCreditNoteHandler runs the credit-note minting flow: a money write under the customer's money lock (P), never
// the order's row lock.
type MintCreditNoteHandler struct {
	uow    pg.UnitOfWork
	money  MoneyLocker
	orders order.Repository
	deps   MintCreditNoteDeps
}

// MintCreditNoteDeps are what [mintCreditNoteInTx] writes with: any money transaction that holds the invoice
// customer's money lock can run the step (the order cancel's settlement, plan 2 Task 10).
type MintCreditNoteDeps struct {
	CreditNotes     creditnote.Repository
	Invoices        invoice.Repository
	Allocator       invoicenumber.Allocator
	Now             func() time.Time
	NewCreditNoteID func() creditnote.ID
}

// NewMintCreditNoteHandler wires the handler. orders answers whose the invoice's order is (unlocked: an order's
// customer never changes).
func NewMintCreditNoteHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, deps MintCreditNoteDeps) MintCreditNoteHandler {
	if uow == nil || money == nil || orders == nil || deps.CreditNotes == nil || deps.Invoices == nil || deps.Allocator == nil || deps.NewCreditNoteID == nil {
		panic("command: NewMintCreditNoteHandler: every dependency is required")
	}
	if deps.Now == nil {
		panic("NewMintCreditNoteHandler requires a clock")
	}
	return MintCreditNoteHandler{uow: uow, money: money, orders: orders, deps: deps}
}

// Handle mints the credit note atomically. Returns
// [creditnote.ErrCancellationAlreadyExists] when a cancellation note already
// exists for the invoice (idempotent compensation replay), and
// [creditnote.ErrExceedsInvoice] when the notes on the invoice, this one
// included, would pass its grand total. The customer's money lock is taken
// first (the invoice and its order are read unlocked: neither changes whose it
// is), so two concurrent notes on one invoice queue and the second counts the
// first.
func (h MintCreditNoteHandler) Handle(ctx context.Context, cmd MintCreditNoteCommand) (MintCreditNoteResult, error) {
	if err := checkMintKind(cmd.Kind); err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("orders mint_credit_note: %w", err)
	}
	if cmd.TenantID == "" {
		return MintCreditNoteResult{}, errors.New("orders mint_credit_note: tenant id required")
	}
	var result MintCreditNoteResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		inv, err := h.deps.Invoices.GetByID(ctx, cmd.TenantID, cmd.InvoiceID)
		if err != nil {
			return fmt.Errorf("load invoice: %w", err)
		}
		o, err := h.orders.GetByID(ctx, cmd.TenantID, inv.OrderID())
		if err != nil {
			return fmt.Errorf("load the invoice's order: %w", err)
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		result, err = mintCreditNoteInTx(ctx, h.deps, cmd, inv)
		return err
	})
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("orders mint_credit_note: %w", err)
	}
	return result, nil
}

// checkMintKind refuses a kind other than a credit note or a cancellation note.
func checkMintKind(kind string) error {
	if k := invoicenumber.Kind(kind); k != invoicenumber.KindCreditNote && k != invoicenumber.KindCancellationNote {
		return fmt.Errorf("kind %q must be credit_note or cancellation_note", kind)
	}
	return nil
}

// mintCreditNoteInTx mints a credit or cancellation note on inv (cmd.InvoiceID, read by the caller: an issued invoice
// never changes, so the read that named the customer to lock is the one the note is priced against) inside the
// transaction on ctx, which holds the invoice customer's money lock: the notes it lists include every one committed
// before the lock, so each line and the whole note are judged against what the invoice still stands for. The number is
// allocated after every check.
func mintCreditNoteInTx(ctx context.Context, d MintCreditNoteDeps, cmd MintCreditNoteCommand, inv *invoice.Invoice) (MintCreditNoteResult, error) {
	if err := checkMintKind(cmd.Kind); err != nil {
		return MintCreditNoteResult{}, err
	}
	kind := invoicenumber.Kind(cmd.Kind)
	if inv.ID() != cmd.InvoiceID {
		return MintCreditNoteResult{}, fmt.Errorf("credit note for invoice %s priced against invoice %s", cmd.InvoiceID, inv.ID())
	}
	now := d.Now().UTC()
	existing, err := d.CreditNotes.ListByInvoice(ctx, cmd.TenantID, inv.ID())
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("list notes: %w", err)
	}
	// each line within what it still stands for, in value and by head; then the whole note
	// within what the invoice still stands for
	credit, err := creditnote.Price(inv, existing, cmd.Lines, salesTax)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	if err := creditnote.CheckWithinInvoice(inv.GrandTotalPaise(), existing, credit.AmountPaise); err != nil {
		return MintCreditNoteResult{}, err
	}
	if kind == invoicenumber.KindCreditNote {
		if err := creditnote.CheckCreditNoteCount(existing); err != nil {
			return MintCreditNoteResult{}, err
		}
	}
	num, err := d.Allocator.Allocate(ctx, cmd.TenantID, invoicenumber.FromDate(now), kind)
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("allocate number: %w", err)
	}
	cn, err := creditnote.New(creditnote.NewInput{
		ID:                 d.NewCreditNoteID(),
		TenantID:           cmd.TenantID,
		InvoiceID:          cmd.InvoiceID,
		Number:             num,
		Kind:               kind,
		Reason:             cmd.Reason,
		Credit:             credit,
		IssuedAt:           now,
		IssuedByMembership: cmd.IssuedByMembership,
	})
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("construct credit note: %w", err)
	}
	if err := d.CreditNotes.Add(ctx, cn); err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("add credit note: %w", err)
	}
	return MintCreditNoteResult{CreditNoteID: cn.ID(), NumberDisplay: num.String()}, nil
}
