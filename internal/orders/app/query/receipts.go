package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// The receipt reads (apply credit plan 2 Task 13): the receipts list and one receipt with its refunds and the outcome
// of its cancel's order step, the order read's failed receipt effects, and the scope probes the credit writes run first.
// Every read is narrowed by the caller's lead scope (ADR 0075): outside it a receipt, an application or a refund is as
// one that does not exist.

// ErrReceiptNotFound is the answer for a receipt that does not exist or whose customer is outside the caller's lead
// scope (the same answer, ADR 0075).
var ErrReceiptNotFound = receipt.ErrNotFound

// The order effect of a cancelled receipt (the receipt-cancel saga's order step, ADR 0086): pending while the order
// still names the receipt as its token and no outcome is recorded, then the recorded outcome.
const (
	OrderEffectPending = "pending"
	OrderEffectApplied = string(receipteffect.Applied)
	OrderEffectFailed  = string(receipteffect.Failed)
)

// ReceiptRowView is one receipt as the list shows it. Stalled is true when the receipt waits past the saga's stall time
// ([messaging.SagaStalled]): pending for its order's answer since it was recorded, held while its order is invoiced (the
// invoice's money step applies it) since the invoice, or cancelled while its order's step is on its way since the
// cancel. Pending is visible and never timed out (ADR 0086 §5).
type ReceiptRowView struct {
	ID, Number     string
	CustomerLeadID string
	// CustomerName is the lead's contact name, filled from the lead directory ("" where none is wired or the lead is gone).
	CustomerName   string
	AmountPaise    int64
	OnAccountPaise int64
	RefundedPaise  int64
	Method         string
	Reference      string
	ReceivedOn     time.Time
	// OrderID is the order the receipt is earmarked to ("" for none); Earmark none | pending | held | applied |
	// released; EarmarkReason why a released one was released.
	OrderID       string
	Earmark       string
	EarmarkReason string
	CancelledAt   *time.Time
	Stalled       bool
}

// ReceiptRow is a listed receipt as the reader reads it: the row and the two facts its stall needs.
type ReceiptRow struct {
	ReceiptRowView
	CreatedAt time.Time
	// OrderInvoicedAt is the order's invoiced_at for a receipt held as its token, nil otherwise.
	OrderInvoicedAt *time.Time
	// OrderEffectPending is true for a cancelled receipt whose order still names it as its token with no outcome
	// recorded.
	OrderEffectPending bool
}

// stall marks the row stalled ([ReceiptRowView]).
func (r *ReceiptRow) stall(now time.Time) {
	switch {
	case r.CancelledAt != nil:
		r.Stalled = messaging.SagaStalled(r.OrderEffectPending, *r.CancelledAt, now)
	case r.Earmark == string(receipt.EarmarkPending):
		r.Stalled = messaging.SagaStalled(true, r.CreatedAt, now)
	case r.Earmark == string(receipt.EarmarkHeld) && r.OrderInvoicedAt != nil:
		r.Stalled = messaging.SagaStalled(true, *r.OrderInvoicedAt, now)
	}
}

// ReceiptFilter narrows the receipts. Every field is off at its zero value.
type ReceiptFilter struct {
	CustomerLeadID string
	OrderID        string
	// RestrictToLeads limits the list to the customers in LeadIDs (possibly none); the handler sets it from the
	// caller's lead scope.
	RestrictToLeads bool
	LeadIDs         []string
}

// ReceiptListReader is the receipts list's read, declared with its consumer.
type ReceiptListReader interface {
	// ListReceiptsPage returns receipts newest first, by (created_at, id) before cursor, at most limit.
	ListReceiptsPage(ctx context.Context, tenantID tenant.ID, f ReceiptFilter, cursor pagination.Cursor, limit int) ([]ReceiptRow, error)
}

// ListReceiptsPageQuery is the cursor-paginated receipts list.
type ListReceiptsPageQuery struct {
	TenantID       tenant.ID
	Cursor         pagination.Cursor
	PageSize       int
	CustomerLeadID string
	OrderID        string
	Scope          leadscope.Scope
}

// ListReceiptsPageHandler returns a keyset page of receipts, newest first, in the caller's lead scope.
type ListReceiptsPageHandler struct {
	rows      ReceiptListReader
	leads     LeadSource
	measure   scopedListLog
	customers customerNames
	now       func() time.Time
}

// NewListReceiptsPageHandler wires the handler.
func NewListReceiptsPageHandler(rows ReceiptListReader, leads LeadSource, opts ...Option) ListReceiptsPageHandler {
	if rows == nil || leads == nil {
		panic("query: NewListReceiptsPageHandler reader and leads required")
	}
	st := newSettings(opts)
	return ListReceiptsPageHandler{rows: rows, leads: leads, measure: st.scopedListLog, customers: customerNames{st.customers}, now: st.now}
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListReceiptsPageHandler) Handle(ctx context.Context, q ListReceiptsPageQuery) (pagination.Page[ReceiptRowView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[ReceiptRowView]{}, errors.New("orders list_receipts: tenant id required")
	}
	started := h.measure.start()
	leadIDs, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	if restricted && len(leadIDs) == 0 {
		h.measure.record(ctx, "receipts", q.TenantID, q.Scope, restricted, 0, started)
		return pagination.Page[ReceiptRowView]{Items: []ReceiptRowView{}}, nil
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListReceiptsPage(ctx, q.TenantID, ReceiptFilter{CustomerLeadID: q.CustomerLeadID, OrderID: q.OrderID,
		RestrictToLeads: restricted, LeadIDs: leadIDs}, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	h.measure.record(ctx, "receipts", q.TenantID, q.Scope, restricted, len(leadIDs), started)
	now := h.now()
	views := make([]ReceiptRowView, len(rows))
	for i := range rows {
		rows[i].stall(now)
		views[i] = rows[i].ReceiptRowView
	}
	if err := fillReceiptCustomers(ctx, h.customers, q.TenantID, views); err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	page := pagination.BuildPage(rows, size, func(r ReceiptRow) pagination.Cursor {
		return pagination.Cursor{SortValue: r.CreatedAt, ID: r.ID}
	})
	out := pagination.Page[ReceiptRowView]{Items: views[:len(page.Items)], HasMore: page.HasMore, NextCursor: page.NextCursor}
	return out, nil
}

func fillReceiptCustomers(ctx context.Context, c customerNames, tid tenant.ID, rows []ReceiptRowView) error {
	return fill(ctx, c, tid, rows,
		func(v *ReceiptRowView) string { return v.CustomerLeadID },
		func(v *ReceiptRowView, k leadcontact.Contact) { v.CustomerName = k.Name })
}

// OrderEffectView is the outcome of a cancelled receipt's order step: pending (the order still names the receipt and
// has not answered), applied, or failed with why (order_moved_on | money_changed) and the order's state then.
type OrderEffectView struct {
	Status     string
	Reason     string
	OrderState string
}

// AdvanceRefundView is one advance refund of a receipt, or the reversal of one (no number; ReversesID names the refund it
// undoes, with its reason). ReversedByID names the reversal of a refund that was undone.
type AdvanceRefundView struct {
	ID           string
	Number       string
	AmountPaise  int64
	Method       string
	Reference    string
	RefundedOn   time.Time
	ReversesID   string
	ReversedByID string
	Reason       string
}

// ReceiptView is one receipt: the row, its notes, who recorded it and when, its cancel (the reason and the author pair),
// the outcome of its cancel's order step (nil for a receipt not cancelled or whose cancel has no order step), the order
// an order_transfer came from, and its refunds and their reversals, oldest first.
type ReceiptView struct {
	ReceiptRowView
	Notes                       string
	CancelReason                string
	CancelledByMembershipID     string
	CancelledByOperatorPersonID string
	CreatedByMembershipID       string
	CreatedAt                   time.Time
	OrderEffect                 *OrderEffectView
	FromOrderID                 string
	FromOrderNumber             string
	Refunds                     []AdvanceRefundView
}

// ReceiptLoader loads one receipt.
type ReceiptLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id receipt.ID) (*receipt.Receipt, error)
}

// AdvanceRefundLister lists a receipt's refunds and reversals, oldest first.
type AdvanceRefundLister interface {
	ListByReceipt(ctx context.Context, tenantID tenant.ID, receiptID receipt.ID) ([]*advancerefund.Refund, error)
}

// ReceiptEffectLoader loads the recorded outcome of a receipt cancel's order step.
type ReceiptEffectLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, receiptID receipteffect.ID) (*receipteffect.Effect, error)
}

// GetReceiptQuery selects one receipt under the caller's lead scope.
type GetReceiptQuery struct {
	TenantID  tenant.ID
	ReceiptID receipt.ID
	Scope     leadscope.Scope
}

// GetReceiptHandler reads one receipt.
type GetReceiptHandler struct {
	receipts  ReceiptLoader
	refunds   AdvanceRefundLister
	effects   ReceiptEffectLoader
	orders    OrderLoader
	leads     LeadSource
	customers customerNames
	now       func() time.Time
}

// NewGetReceiptHandler wires the handler. Every reader is required.
func NewGetReceiptHandler(receipts ReceiptLoader, refunds AdvanceRefundLister, effects ReceiptEffectLoader, orders OrderLoader, leads LeadSource,
	opts ...Option) GetReceiptHandler {
	if receipts == nil || refunds == nil || effects == nil || orders == nil || leads == nil {
		panic("query: NewGetReceiptHandler needs the receipts, the refunds, the effects, the orders and the leads")
	}
	st := newSettings(opts)
	return GetReceiptHandler{receipts: receipts, refunds: refunds, effects: effects, orders: orders, leads: leads, customers: customerNames{st.customers},
		now: st.now}
}

// Handle returns the receipt, or [ErrReceiptNotFound] when it is unknown or its customer is outside the caller's scope.
func (h GetReceiptHandler) Handle(ctx context.Context, q GetReceiptQuery) (ReceiptView, error) {
	r, err := h.visible(ctx, q)
	if err != nil {
		return ReceiptView{}, err
	}
	v := ReceiptView{ReceiptRowView: receiptRowOf(r), Notes: r.Notes(), CancelReason: r.CancelReason(),
		CancelledByMembershipID: r.CancelledBy().MembershipID.String(), CancelledByOperatorPersonID: r.CancelledBy().OperatorPersonID,
		CreatedByMembershipID: r.CreatedBy().String(), CreatedAt: r.CreatedAt(), FromOrderID: r.FromOrderID()}
	row := ReceiptRow{ReceiptRowView: v.ReceiptRowView, CreatedAt: r.CreatedAt()}
	if r.OrderID() != "" {
		o, err := h.orders.GetByID(ctx, q.TenantID, order.ID(r.OrderID()))
		if err != nil {
			return ReceiptView{}, fmt.Errorf("orders get_receipt: the receipt's order: %w", err)
		}
		if r.Earmark() == receipt.EarmarkHeld {
			row.OrderInvoicedAt = o.InvoicedAt()
		}
		effect, has, err := h.orderEffect(ctx, q.TenantID, r, o)
		if err != nil {
			return ReceiptView{}, err
		}
		if has {
			v.OrderEffect = &effect
		}
		row.OrderEffectPending = has && effect.Status == OrderEffectPending
	}
	row.stall(h.now())
	v.Stalled = row.Stalled
	if v.FromOrderID != "" {
		from, err := h.orders.GetByID(ctx, q.TenantID, order.ID(v.FromOrderID))
		if err != nil {
			return ReceiptView{}, fmt.Errorf("orders get_receipt: the transfer's order: %w", err)
		}
		v.FromOrderNumber = documentnumber.Format(documentnumber.KindSalesOrder, from.NumberSeq())
	}
	if v.Refunds, err = h.refundsOf(ctx, q.TenantID, r.ID()); err != nil {
		return ReceiptView{}, err
	}
	one := []ReceiptRowView{v.ReceiptRowView}
	if err := fillReceiptCustomers(ctx, h.customers, q.TenantID, one); err != nil {
		return ReceiptView{}, fmt.Errorf("orders get_receipt: %w", err)
	}
	v.CustomerName = one[0].CustomerName
	return v, nil
}

// InScope is the light scope probe a write on the receipt runs first: the receipt and the lead scope only.
// [ErrReceiptNotFound] when unknown or out of scope.
func (h GetReceiptHandler) InScope(ctx context.Context, q GetReceiptQuery) error {
	_, err := h.visible(ctx, q)
	return err
}

func (h GetReceiptHandler) visible(ctx context.Context, q GetReceiptQuery) (*receipt.Receipt, error) {
	if q.TenantID.IsZero() || q.ReceiptID == "" {
		return nil, errors.New("orders get_receipt: tenant and receipt id required")
	}
	r, err := h.receipts.GetByID(ctx, q.TenantID, q.ReceiptID)
	if err != nil {
		return nil, err
	}
	ok, err := LeadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), r.CustomerLeadID())
	if err != nil {
		return nil, fmt.Errorf("orders get_receipt: scope: %w", err)
	}
	if !ok {
		return nil, ErrReceiptNotFound
	}
	return r, nil
}

// orderEffect is the outcome of the cancelled receipt r's order step on its order o: the recorded one, else pending
// while o still names r as its token (the step is on its way: Go never retries a failed one, the person acts), else
// none (nil: a receipt not cancelled, or one whose cancel left its order nothing to do).
func (h GetReceiptHandler) orderEffect(ctx context.Context, tid tenant.ID, r *receipt.Receipt, o *order.Order) (OrderEffectView, bool, error) {
	if !r.IsCancelled() {
		return OrderEffectView{}, false, nil
	}
	e, err := h.effects.GetByID(ctx, tid, receipteffect.ID(r.ID()))
	switch {
	case err == nil:
		return OrderEffectView{Status: string(e.Status()), Reason: string(e.Reason()), OrderState: e.OrderState().String()}, true, nil
	case !errors.Is(err, receipteffect.ErrNotFound):
		return OrderEffectView{}, false, fmt.Errorf("orders get_receipt: the order effect: %w", err)
	}
	if ref, ok := o.TokenRef(); ok && ref == (order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}) {
		return OrderEffectView{Status: OrderEffectPending}, true, nil
	}
	return OrderEffectView{}, false, nil
}

func (h GetReceiptHandler) refundsOf(ctx context.Context, tid tenant.ID, id receipt.ID) ([]AdvanceRefundView, error) {
	rows, err := h.refunds.ListByReceipt(ctx, tid, id)
	if err != nil {
		return nil, fmt.Errorf("orders get_receipt: the refunds: %w", err)
	}
	out := make([]AdvanceRefundView, 0, len(rows))
	for _, f := range rows {
		out = append(out, AdvanceRefundView{ID: f.ID().String(), Number: f.Number(), AmountPaise: f.AmountPaise(), Method: string(f.Method()),
			Reference: f.Reference(), RefundedOn: f.PaidOn(), ReversesID: f.ReversesID().String(), ReversedByID: f.ReversedByID().String(),
			Reason: f.Reason()})
	}
	return out, nil
}

// receiptRowOf is the list row of a loaded receipt (the stall is the caller's).
func receiptRowOf(r *receipt.Receipt) ReceiptRowView {
	return ReceiptRowView{ID: r.ID().String(), Number: r.Number(), CustomerLeadID: r.CustomerLeadID(), AmountPaise: r.AmountPaise(),
		OnAccountPaise: r.OnAccountPaise(), RefundedPaise: r.RefundedPaise(), Method: string(r.Method()), Reference: r.Reference(),
		ReceivedOn: r.ReceivedOn(), OrderID: r.OrderID(), Earmark: string(r.Earmark()), EarmarkReason: string(r.EarmarkReason()),
		CancelledAt: r.CancelledAt()}
}

// ReceiptEffectView is a failed outcome of a receipt cancel's order step, on the order read: the receipt, why the step
// failed (order_moved_on | money_changed), the order's state then and when. Go never retries it: the person acts on the
// order.
type ReceiptEffectView struct {
	ReceiptID     string
	ReceiptNumber string
	Reason        string
	OrderState    string
	OccurredAt    time.Time
}

// ReceiptEffectReader lists the failed outcomes of an order's receipt cancels, oldest first.
type ReceiptEffectReader interface {
	ListFailedByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]ReceiptEffectView, error)
}

// OrderReceiptEffectsQuery is the order as the order read loaded it (in the caller's lead scope).
type OrderReceiptEffectsQuery struct {
	TenantID tenant.ID
	OrderID  string
}

// OrderReceiptEffectsHandler serves the order read's receipt_effects: the failed order steps of its receipts' cancels.
type OrderReceiptEffectsHandler struct{ effects ReceiptEffectReader }

// NewOrderReceiptEffectsHandler wires the handler.
func NewOrderReceiptEffectsHandler(effects ReceiptEffectReader) OrderReceiptEffectsHandler {
	if effects == nil {
		panic("query: NewOrderReceiptEffectsHandler needs the effects")
	}
	return OrderReceiptEffectsHandler{effects: effects}
}

// Handle lists the order's failed receipt effects, oldest first (never nil).
func (h OrderReceiptEffectsHandler) Handle(ctx context.Context, q OrderReceiptEffectsQuery) ([]ReceiptEffectView, error) {
	rows, err := h.effects.ListFailedByOrder(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return nil, fmt.Errorf("orders order_receipt_effects: %w", err)
	}
	if rows == nil {
		rows = []ReceiptEffectView{}
	}
	return rows, nil
}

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
