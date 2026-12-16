package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// The scope probes of the credit writes (apply credit plan 2 Task 13): a reversal's record, and the documents a write
// sets against each other. Each runs before its command and before any lock (F14): outside the caller's lead scope a
// record or a document is as one that does not exist (ADR 0075).

// CreditApplicationLoader loads one credit application or reversal.
type CreditApplicationLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id creditapplication.ID) (*creditapplication.Application, error)
}

// AdvanceRefundLoader loads one advance refund or reversal.
type AdvanceRefundLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id advancerefund.ID) (*advancerefund.Refund, error)
}

// CreditRecordScopeHandler is the scope probe a reversal runs first (F14): the application's party, or the advance
// refund's customer, must be in the caller's lead scope, else the record is as one that does not exist
// (creditapplication.ErrNotFound, advancerefund.ErrNotFound).
type CreditRecordScopeHandler struct {
	apps    CreditApplicationLoader
	refunds AdvanceRefundLoader
	leads   LeadSource
}

// NewCreditRecordScopeHandler wires the handler. Every reader is required.
func NewCreditRecordScopeHandler(apps CreditApplicationLoader, refunds AdvanceRefundLoader, leads LeadSource) CreditRecordScopeHandler {
	if apps == nil || refunds == nil || leads == nil {
		panic("query: NewCreditRecordScopeHandler needs the applications, the refunds and the leads")
	}
	return CreditRecordScopeHandler{apps: apps, refunds: refunds, leads: leads}
}

// CreditRecordScopeQuery names the record a reversal undoes: a credit application (ApplicationID) or an advance refund
// (AdvanceRefundID), exactly one.
type CreditRecordScopeQuery struct {
	TenantID        tenant.ID
	ApplicationID   creditapplication.ID
	AdvanceRefundID advancerefund.ID
	Scope           leadscope.Scope
}

// Handle reports nil when the record is the company's and its customer is in the caller's scope, else the record's
// not-found.
func (h CreditRecordScopeHandler) Handle(ctx context.Context, q CreditRecordScopeQuery) error {
	switch {
	case q.ApplicationID != "" && q.AdvanceRefundID == "":
		a, err := h.apps.GetByID(ctx, q.TenantID, q.ApplicationID)
		if err != nil {
			return err
		}
		return h.inScope(ctx, q.TenantID, q.Scope, a.PartyID(), creditapplication.ErrNotFound)
	case q.AdvanceRefundID != "" && q.ApplicationID == "":
		f, err := h.refunds.GetByID(ctx, q.TenantID, q.AdvanceRefundID)
		if err != nil {
			return err
		}
		return h.inScope(ctx, q.TenantID, q.Scope, f.CustomerLeadID(), advancerefund.ErrNotFound)
	}
	return errors.New("orders credit scope: name exactly one of the application and the advance refund")
}

func (h CreditRecordScopeHandler) inScope(ctx context.Context, tid tenant.ID, scope leadscope.Scope, lead string, notFound error) error {
	ok, err := LeadVisible(ctx, scope, h.leads, tenancy.ID(tid), lead)
	if err != nil {
		return fmt.Errorf("orders credit scope: %w", err)
	}
	if !ok {
		return notFound
	}
	return nil
}

// CreditDocumentsScopeHandler is the scope probe a write that sets documents against each other runs first, after its
// party's (F14, ADR 0075 opacity, review M5): the source (a receipt, an opening or an invoice) and each line's target
// must be the company's and of a customer in the caller's lead scope, else it is as one that does not exist. A document
// of another customer the caller sees is left to the command (not_same_party: the caller may know it exists). The
// customers are immutable facts, so the probe reads them without a lock, before any.
type CreditDocumentsScopeHandler struct {
	receipts ReceiptLoader
	balances creditapplication.BalanceReader
	leads    LeadSource
}

// NewCreditDocumentsScopeHandler wires the handler. Every reader is required.
func NewCreditDocumentsScopeHandler(receipts ReceiptLoader, balances creditapplication.BalanceReader, leads LeadSource) CreditDocumentsScopeHandler {
	if receipts == nil || balances == nil || leads == nil {
		panic("query: NewCreditDocumentsScopeHandler needs the receipts, the balances and the leads")
	}
	return CreditDocumentsScopeHandler{receipts: receipts, balances: balances, leads: leads}
}

// CreditDocumentsScopeQuery names the documents of a credit write: its source (SourceKind and SourceID; none for a
// receipt applied as it is entered) and its lines' targets.
type CreditDocumentsScopeQuery struct {
	TenantID   tenant.ID
	SourceKind creditapplication.SourceKind
	SourceID   string
	Lines      []creditapplication.Line
	Scope      leadscope.Scope
}

// Handle reports nil when every document named is the company's and its customer is in the caller's scope (a caller
// who sees the whole company: nil without a read). Else the source's not-found (creditapplication.ErrNotFound, wrapped)
// or, for the first such line in request order, a *settlement.LineError on target_id wrapping it. A kind outside the
// catalogue is left to the command's 422.
func (h CreditDocumentsScopeHandler) Handle(ctx context.Context, q CreditDocumentsScopeQuery) error {
	if visible, known := q.Scope.LeadVerdict(); known && visible {
		return nil
	}
	refs := make([]creditapplication.DocRef, 0, len(q.Lines)+1)
	for _, l := range q.Lines {
		refs = append(refs, creditapplication.DocRef{Kind: l.TargetKind, ID: l.TargetID})
	}
	source := creditapplication.DocRef{Kind: creditapplication.TargetKind(q.SourceKind), ID: q.SourceID}
	if q.SourceKind != creditapplication.SourceReceipt && source.Kind.IsValid() {
		refs = append(refs, source)
	}
	// the documents' customers only: their dates are never read here, so the business day's offset does not matter
	seen, err := h.balances.Balances(ctx, q.TenantID, 0, refs)
	if err != nil {
		return fmt.Errorf("orders credit scope: the documents' customers: %w", err)
	}
	sees := h.seer(ctx, q)
	switch {
	case q.SourceKind == creditapplication.SourceReceipt:
		if err := h.receiptInScope(ctx, q, sees); err != nil {
			return err
		}
	case source.Kind.IsValid():
		b, found := seen[source]
		if hidden, err := hiddenDoc(found, b.PartyID, sees); hidden || err != nil {
			return notFoundOr(err, fmt.Errorf("%w: %s %s", creditapplication.ErrNotFound, q.SourceKind, q.SourceID))
		}
	}
	for i, l := range q.Lines {
		if !l.TargetKind.IsValid() {
			continue
		}
		b, found := seen[creditapplication.DocRef{Kind: l.TargetKind, ID: l.TargetID}]
		if hidden, err := hiddenDoc(found, b.PartyID, sees); hidden || err != nil {
			return notFoundOr(err, &settlement.LineError{Index: i, Field: "target_id", Err: creditapplication.ErrNotFound})
		}
	}
	return nil
}

// receiptInScope is the probe of a receipt source: there and of a customer the caller sees.
func (h CreditDocumentsScopeHandler) receiptInScope(ctx context.Context, q CreditDocumentsScopeQuery, sees func(string) (bool, error)) error {
	r, err := h.receipts.GetByID(ctx, q.TenantID, receipt.ID(q.SourceID))
	if errors.Is(err, receipt.ErrNotFound) {
		return fmt.Errorf("%w: receipt %s", creditapplication.ErrNotFound, q.SourceID)
	}
	if err != nil {
		return fmt.Errorf("orders credit scope: the receipt: %w", err)
	}
	if hidden, err := hiddenDoc(true, r.CustomerLeadID(), sees); hidden || err != nil {
		return notFoundOr(err, fmt.Errorf("%w: receipt %s", creditapplication.ErrNotFound, q.SourceID))
	}
	return nil
}

// seer answers whether the caller sees a customer, each customer asked once.
func (h CreditDocumentsScopeHandler) seer(ctx context.Context, q CreditDocumentsScopeQuery) func(string) (bool, error) {
	known := map[string]bool{}
	return func(lead string) (bool, error) {
		if v, ok := known[lead]; ok {
			return v, nil
		}
		v, err := LeadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), lead)
		if err != nil {
			return false, fmt.Errorf("orders credit scope: %w", err)
		}
		known[lead] = v
		return v, nil
	}
}

// hiddenDoc reports whether a document is as one that does not exist to the caller: not there (found false) or of a
// customer the caller does not see. An error is the lead lookup's.
func hiddenDoc(found bool, customer string, sees func(string) (bool, error)) (bool, error) {
	if !found {
		return true, nil
	}
	ok, err := sees(customer)
	return !ok, err
}

// notFoundOr is err when the lookup failed, else the document's not-found.
func notFoundOr(err, notFound error) error {
	if err != nil {
		return err
	}
	return notFound
}
