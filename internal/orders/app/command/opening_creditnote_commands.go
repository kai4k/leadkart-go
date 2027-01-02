package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// Refusals of a return against an opening bill.
var (
	// ErrOpeningNotBill: only a bill the customer owes takes a return, never a difference, an on-account amount or a
	// credit.
	ErrOpeningNotBill = errors.New("orders: only an opening bill takes a credit note")
	// ErrOpeningNumberMissing: a credit note names the document it reverses, so the bill's number must be filled in.
	ErrOpeningNumberMissing = errors.New("orders: the opening bill has no number yet")
)

// BatchProductReader answers which product a batch of the company is of (bound to the stock module's read).
type BatchProductReader interface {
	ProductOfBatch(ctx context.Context, tenantID tenancy.ID, batchID string) (productID string, found bool, err error)
}

// OpeningReturnLine is the caller's say on one batch returned against an opening bill.
type OpeningReturnLine struct {
	ProductID        string
	Return           creditnote.Return
	UnitTaxablePaise int64
	// GSTRateBps is the rate the goods were billed at: an old bill's rate may differ from the product's today.
	GSTRateBps int32
}

// MintOpeningCreditNoteCommand issues a credit note for goods billed before the books began here.
type MintOpeningCreditNoteCommand struct {
	TenantID            tenancy.ID
	OpeningReceivableID openingreceivable.ID
	Reason              string
	Lines               []OpeningReturnLine
	IssuedByMembership  memberid.ID
}

// MintOpeningCreditNoteDeps are the handler's dependencies.
type MintOpeningCreditNoteDeps struct {
	UOW             pg.UnitOfWork
	Money           MoneyLocker
	Openings        openingreceivable.Repository
	CreditNotes     creditnote.Repository
	Allocator       invoicenumber.Allocator
	Catalog         CatalogReader
	Batches         BatchProductReader
	SupplyStates    SupplyStatesReader
	Parties         InvoicePartiesReader
	Terms           InvoiceTermsReader
	Events          OutboxEnqueuer
	Now             func() time.Time
	NewCreditNoteID func() creditnote.ID
}

// MintOpeningCreditNoteHandler issues the note under the customer's money lock: the notes on one bill never pass the
// amount it was billed at. An opening bill has no lines, so the returned quantities are bounded by that money only.
type MintOpeningCreditNoteHandler struct{ d MintOpeningCreditNoteDeps }

// NewMintOpeningCreditNoteHandler wires the handler; every dependency is required.
func NewMintOpeningCreditNoteHandler(d MintOpeningCreditNoteDeps) MintOpeningCreditNoteHandler {
	if d.UOW == nil || d.Money == nil || d.Openings == nil || d.CreditNotes == nil || d.Allocator == nil || d.Catalog == nil ||
		d.Batches == nil || d.SupplyStates == nil || d.Parties == nil || d.Terms == nil || d.Events == nil || d.Now == nil || d.NewCreditNoteID == nil {
		panic("command: NewMintOpeningCreditNoteHandler: every dependency is required")
	}
	return MintOpeningCreditNoteHandler{d: d}
}

// Handle mints the note. A refused line is a [creditnote.LineError]; a note past the bill is
// [creditnote.ErrExceedsInvoice].
func (h MintOpeningCreditNoteHandler) Handle(ctx context.Context, cmd MintOpeningCreditNoteCommand) (MintCreditNoteResult, error) {
	res, err := h.mint(ctx, cmd)
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("orders mint_opening_credit_note: %w", err)
	}
	return res, nil
}

func (h MintOpeningCreditNoteHandler) mint(ctx context.Context, cmd MintOpeningCreditNoteCommand) (MintCreditNoteResult, error) {
	bill, err := h.d.Openings.GetByID(ctx, cmd.TenantID, cmd.OpeningReceivableID)
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("load the opening bill: %w", err)
	}
	if bill.Kind() != openingreceivable.KindBill || bill.IsCredit() {
		return MintCreditNoteResult{}, ErrOpeningNotBill
	}
	if bill.Number() == "" {
		return MintCreditNoteResult{}, ErrOpeningNumberMissing
	}
	// every read of another module happens before the transaction: an opening bill's figures never change
	credit, err := h.price(ctx, cmd, bill)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	day, _, err := newBusinessClock(h.d.Terms, h.d.Now).businessDay(ctx, cmd.TenantID)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	parties, err := readParties(ctx, h.d.Parties, cmd.TenantID, bill.CustomerLeadID(), day)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	billed := bill.OpenPaise()
	if p := bill.BillAmountPaise(); p != nil {
		billed = *p
	}
	var result MintCreditNoteResult
	err = h.d.UOW.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.d.Money.LockMoney(ctx, cmd.TenantID, bill.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		// a cancel takes the same lock, so this read is the last word on it
		current, err := h.d.Openings.GetByID(ctx, cmd.TenantID, cmd.OpeningReceivableID)
		if err != nil {
			return fmt.Errorf("reload the opening bill: %w", err)
		}
		if !current.CancelledAt().IsZero() {
			return openingreceivable.ErrCancelled
		}
		existing, err := h.d.CreditNotes.ListByOpeningReceivable(ctx, cmd.TenantID, cmd.OpeningReceivableID)
		if err != nil {
			return fmt.Errorf("list notes: %w", err)
		}
		if err := creditnote.CheckWithinInvoice(billed, existing, credit.AmountPaise); err != nil {
			return err
		}
		if err := creditnote.CheckCreditNoteCount(existing); err != nil {
			return err
		}
		now := h.d.Now().UTC()
		num, err := h.d.Allocator.Allocate(ctx, cmd.TenantID, now, invoicenumber.KindCreditNote)
		if err != nil {
			return fmt.Errorf("allocate number: %w", err)
		}
		cn, err := creditnote.New(creditnote.NewInput{
			ID: h.d.NewCreditNoteID(), TenantID: cmd.TenantID, OpeningReceivableID: cmd.OpeningReceivableID, Number: num,
			Kind: invoicenumber.KindCreditNote, Reason: cmd.Reason, Credit: credit, IssuedAt: now, IssuedByMembership: cmd.IssuedByMembership,
			Parties: parties,
		})
		if err != nil {
			return fmt.Errorf("construct credit note: %w", err)
		}
		if err := h.d.CreditNotes.Add(ctx, cn); err != nil {
			return fmt.Errorf("add credit note: %w", err)
		}
		result = MintCreditNoteResult{CreditNoteID: cn.ID(), NumberDisplay: num.String()}
		ev, err := creditNoteIssued(cn, bill.CustomerLeadID(), "", "", "")
		if err != nil {
			return err
		}
		if err := h.d.Events.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("enqueue credit note issued: %w", err)
		}
		return enqueueSalesReturn(ctx, h.d.Events, cn, "")
	})
	return result, err
}

// price reads each line's product and batch and taxes the note at the line's rate on the company's and the customer's
// states as recorded now.
func (h MintOpeningCreditNoteHandler) price(ctx context.Context, cmd MintOpeningCreditNoteCommand, bill *openingreceivable.OpeningReceivable) (creditnote.Credit, error) {
	ids := make([]string, len(cmd.Lines))
	for i, l := range cmd.Lines {
		ids[i] = l.ProductID
	}
	products, err := h.d.Catalog.CatalogPrices(ctx, cmd.TenantID, ids)
	if err != nil {
		return creditnote.Credit{}, fmt.Errorf("read the products: %w", err)
	}
	asks := make([]creditnote.OpeningReturn, len(cmd.Lines))
	for i, l := range cmd.Lines {
		p, ok := products[l.ProductID]
		if !ok {
			return creditnote.Credit{}, &creditnote.LineError{Index: i, Field: "product_id", Err: fmt.Errorf("%w: unknown product", creditnote.ErrInvalid)}
		}
		of, found, err := h.d.Batches.ProductOfBatch(ctx, cmd.TenantID, l.Return.BatchID)
		if err != nil {
			return creditnote.Credit{}, fmt.Errorf("read the batch: %w", err)
		}
		if !found || of != l.ProductID {
			return creditnote.Credit{}, &creditnote.LineError{Index: i, Field: "batch_id", Err: fmt.Errorf("%w: no such batch of the product", creditnote.ErrBatchNotOnLine)}
		}
		asks[i] = creditnote.OpeningReturn{ProductID: l.ProductID, Description: p.Name, HSN: p.HSN, GSTRateBps: l.GSTRateBps, Return: l.Return, UnitTaxablePaise: l.UnitTaxablePaise}
	}
	seller, err := h.d.SupplyStates.Seller(ctx, cmd.TenantID)
	if err != nil {
		return creditnote.Credit{}, fmt.Errorf("read the company: %w", err)
	}
	buyer, err := h.d.SupplyStates.Buyer(ctx, cmd.TenantID, bill.CustomerLeadID())
	if err != nil {
		return creditnote.Credit{}, fmt.Errorf("read the customer: %w", err)
	}
	basis, err := quotation.QuoteBasis(seller, buyer, false) // a return carries no round-off
	if err != nil {
		return creditnote.Credit{}, err
	}
	return creditnote.PriceOpening(asks, basis, bill.BillDate(), gsttax.Sales{BilledOn: bill.BillDate()})
}
