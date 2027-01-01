package query

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// The receipt reads (apply credit plan 2 Task 13): the receipts list and one receipt with its refunds and the outcome
// of its cancel's order step, and the order read's failed receipt effects (the credit writes' scope probes:
// credit_scope.go).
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
	// Version is the receipt's write count.
	Version        int64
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
	OrderID string
	// OrderNumber is the number of the order the receipt is earmarked to (SO-0042), "" for none.
	OrderNumber   string
	Earmark       string
	EarmarkReason string
	CancelledAt   *time.Time
	Stalled       bool
}

// ReceiptRow is a listed receipt as the reader reads it: the row and the two facts its stall needs.
type ReceiptRow struct {
	ReceiptRowView
	CreatedAt time.Time
	// PendingSince is when the receipt's request to its order was last sent: created_at, or a retry's moment (the stall clock
	// of a pending receipt, or of a cancel's word to the order).
	PendingSince time.Time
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
		r.Stalled = stalled(StallReceiptCancel, r.OrderEffectPending, r.PendingSince, now)
	case r.Earmark == string(receipt.EarmarkPending):
		r.Stalled = stalled(StallTokenPending, true, r.PendingSince, now)
	case r.Earmark == string(receipt.EarmarkHeld) && r.OrderInvoicedAt != nil:
		r.Stalled = stalled(StallTokenHeld, true, receipt.HeldSince(*r.OrderInvoicedAt, r.PendingSince), now)
	}
}

// ReceiptFilter narrows the receipts. Every field is off at its zero value.
type ReceiptFilter struct {
	CustomerLeadID string
	OrderID        string
	// Statuses are the derived statuses to list (cancelled, pending, held, applied, unapplied, partly_applied), Methods the
	// payment methods; none is every one.
	Statuses []string
	Methods  []string
	// ReceivedFrom and ReceivedTo are the inclusive ends of the received-on range, civil dates at UTC midnight; nil is open.
	ReceivedFrom, ReceivedTo *time.Time
	// Search is a typed search, nil for none.
	Search *ReceiptSearch
	// RestrictToLeads limits the list to the customers in LeadIDs (possibly none); the handler sets it from the
	// caller's lead scope.
	RestrictToLeads bool
	LeadIDs         []string
}

// ReceiptSearch is the search a typed `q` becomes: a prefix of the receipt's number as printed (upper-cased) and of its
// reference (lower-cased), or one of the customers whose name matched it (already inside the caller's lead scope).
type ReceiptSearch struct {
	NumberPrefix, ReferencePrefix string
	LeadIDs                       []string
}

// ReceiptListReader is the receipts list's read, declared with its consumer.
type ReceiptListReader interface {
	// ListReceiptsPage returns receipts in the sort's order, after the cursor (a cursor issued for that sort), at most limit.
	ListReceiptsPage(ctx context.Context, tenantID tenancy.ID, f ReceiptFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (ReceiptScan, error)
	// CountReceipts counts the receipts the filter keeps, at most limit.
	CountReceipts(ctx context.Context, tenantID tenancy.ID, f ReceiptFilter, limit int) (int, error)
}

// ReceiptScan is what a receipts read answers: the rows (up to limit, by a walk under the list scan budget), and where the read stopped when it spent
// its budget before the page filled.
type ReceiptScan struct {
	Rows []ReceiptRow
	// Resume is the key (ID, ReceivedOn and AmountPaise, nothing else set) of the last entry the walk scanned, when it stopped at its budget; nil when it
	// reached the end of its index or filled the page.
	Resume *ReceiptRow
}

// ListReceiptsPageQuery is the cursor-paginated receipts list.
type ListReceiptsPageQuery struct {
	TenantID tenancy.ID
	// Sort is the applied sort and Cursor the one issued for it.
	Sort           listquery.Sort
	Cursor         pagination.Cursor
	PageSize       int
	CustomerLeadID string
	OrderID        string
	Statuses       []string
	Methods        []string
	// ReceivedFrom and ReceivedTo are the inclusive ends of the received-on range; nil is open.
	ReceivedFrom, ReceivedTo *time.Time
	// Search is the typed q ("" for none): a prefix of the number or reference, or of a customer's name.
	Search string
	Scope  leadscope.Scope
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

// filterOf is the list's filter with the typed search resolved and the caller's lead scope applied.
func (h ListReceiptsPageHandler) filterOf(ctx context.Context, q ListReceiptsPageQuery) (ReceiptFilter, error) {
	leadIDs, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID))
	if err != nil {
		return ReceiptFilter{}, err
	}
	filter := ReceiptFilter{CustomerLeadID: q.CustomerLeadID, OrderID: q.OrderID, Statuses: q.Statuses, Methods: q.Methods,
		ReceivedFrom: q.ReceivedFrom, ReceivedTo: q.ReceivedTo, RestrictToLeads: restricted, LeadIDs: leadIDs}
	if q.Search == "" || (restricted && len(leadIDs) == 0) {
		return filter, nil
	}
	// the customers whose name starts with the text, inside the caller's scope, beside the number and reference prefixes
	matches, _, err := h.customers.leadFilter(ctx, q.TenantID, q.Search, q.Scope, h.leads, MaxReceiptSearchCustomers)
	if err != nil {
		return ReceiptFilter{}, err
	}
	filter.Search = &ReceiptSearch{NumberPrefix: strings.ToUpper(q.Search), ReferencePrefix: strings.ToLower(q.Search), LeadIDs: matches}
	return filter, nil
}

// Count counts the rows the list would show for q, at most limit (the export accept's cap).
func (h ListReceiptsPageHandler) Count(ctx context.Context, q ListReceiptsPageQuery, limit int) (int, error) {
	filter, err := h.filterOf(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("orders count_receipts: %w", err)
	}
	if filter.RestrictToLeads && len(filter.LeadIDs) == 0 {
		return 0, nil
	}
	return h.rows.CountReceipts(ctx, q.TenantID, filter, limit)
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListReceiptsPageHandler) Handle(ctx context.Context, q ListReceiptsPageQuery) (pagination.Page[ReceiptRowView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[ReceiptRowView]{}, errors.New("orders list_receipts: tenant id required")
	}
	started := h.measure.start()
	filter, err := h.filterOf(ctx, q)
	if err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	restricted, leadIDs := filter.RestrictToLeads, filter.LeadIDs
	if restricted && len(leadIDs) == 0 {
		h.measure.record(ctx, "receipts", q.TenantID, q.Scope, restricted, 0, started)
		return pagination.Page[ReceiptRowView]{Items: []ReceiptRowView{}}, nil
	}
	size := pagination.ClampPageSize(q.PageSize)
	scan, err := h.rows.ListReceiptsPage(ctx, q.TenantID, filter, q.Sort, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	h.measure.record(ctx, "receipts", q.TenantID, q.Scope, restricted, len(leadIDs), started)
	bind := ReceiptsCursorBind(q.TenantID)
	var resume *pagination.Cursor
	if scan.Resume != nil {
		c := receiptCursor(q.Sort, *scan.Resume)
		resume = &c
	}
	page, err := pagination.BuildWalkPage(scan.Rows, size, resume, bind, func(r ReceiptRow) pagination.Cursor { return receiptCursor(q.Sort, r) })
	if err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	now := h.now()
	views := make([]ReceiptRowView, len(page.Items)) // the page's rows only: the extra row read for HasMore is never named
	for i := range page.Items {
		page.Items[i].stall(now)
		views[i] = page.Items[i].ReceiptRowView
	}
	if err := fillReceiptCustomers(ctx, h.customers, q.TenantID, views); err != nil {
		return pagination.Page[ReceiptRowView]{}, fmt.Errorf("orders list_receipts: %w", err)
	}
	return pagination.Page[ReceiptRowView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// ReceiptsCursorBind is what the receipts list's cursors are bound to besides the sort: the list and the tenant, so a cursor of another list or tenant is
// refused (invalid_cursor) instead of standing on a position of the wrong one.
func ReceiptsCursorBind(tid tenancy.ID) pagination.Binding {
	return pagination.BindTenant(pagination.ListOrdersReceipts, tid)
}

// receiptCursor is the cursor of the page's last row: the sort it was issued for and that row's value of it (its date, or its
// amount) beside its id.
func receiptCursor(sort listquery.Sort, r ReceiptRow) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: r.ID}
	if sort.Key == "amount" {
		c.Num = &r.AmountPaise
	} else {
		c.SortValue = r.ReceivedOn
	}
	return c
}

func fillReceiptCustomers(ctx context.Context, c customerNames, tid tenancy.ID, rows []ReceiptRowView) error {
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
	// Dismissal is the person's word on a failed notice (who, when, why), nil while it stands.
	Dismissal *EffectDismissalView
}

// EffectDismissalView is a failed notice dismissed: when, why, and who (a member, or LeadKart support: the person is never
// named to the company).
type EffectDismissalView struct {
	At             time.Time
	Reason         string
	MembershipID   string
	OperatorPerson string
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
	CreatedByOperatorPersonID   string
	CreatedAt                   time.Time
	OrderEffect                 *OrderEffectView
	FromOrderID                 string
	FromOrderNumber             string
	// Parties are the company and the customer as they stood when the receipt was recorded.
	Parties invoice.Parties
	// Cancel is what cancelling the receipt offers now: its refusal, the choices for its order and their money.
	Cancel  ReceiptCancelView
	Refunds []AdvanceRefundView
}

// ReceiptLoader loads one receipt.
type ReceiptLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id receipt.ID) (*receipt.Receipt, error)
}

// AdvanceRefundLister lists a receipt's refunds and reversals, oldest first.
type AdvanceRefundLister interface {
	ListByReceipt(ctx context.Context, tenantID tenancy.ID, receiptID receipt.ID) ([]*advancerefund.Refund, error)
}

// ReceiptEffectLoader loads the recorded outcome of a receipt cancel's order step.
type ReceiptEffectLoader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, receiptID receipteffect.ID) (*receipteffect.Effect, error)
}

// GetReceiptQuery selects one receipt under the caller's lead scope.
type GetReceiptQuery struct {
	TenantID  tenancy.ID
	ReceiptID receipt.ID
	Scope     leadscope.Scope
}

// GetReceiptHandler reads one receipt.
type GetReceiptHandler struct {
	receipts  ReceiptLoader
	cancel    ReceiptCancelOfferHandler
	refunds   AdvanceRefundLister
	effects   ReceiptEffectLoader
	orders    OrderLoader
	leads     LeadSource
	customers customerNames
	now       func() time.Time
}

// NewGetReceiptHandler wires the handler. Every reader is required.
func NewGetReceiptHandler(receipts ReceiptLoader, refunds AdvanceRefundLister, effects ReceiptEffectLoader, orders OrderLoader, leads LeadSource,
	cancel ReceiptCancelOfferHandler,
	opts ...Option) GetReceiptHandler {
	if receipts == nil || refunds == nil || effects == nil || orders == nil || leads == nil {
		panic("query: NewGetReceiptHandler needs the receipts, the refunds, the effects, the orders and the leads")
	}
	st := newSettings(opts)
	return GetReceiptHandler{receipts: receipts, cancel: cancel, refunds: refunds, effects: effects, orders: orders, leads: leads, customers: customerNames{st.customers},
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
		CreatedByMembershipID: r.CreatedBy().MembershipID.String(), CreatedByOperatorPersonID: r.CreatedBy().OperatorPersonID, CreatedAt: r.CreatedAt(),
		FromOrderID: r.FromOrderID(), Parties: r.Parties()}
	row := ReceiptRow{ReceiptRowView: v.ReceiptRowView, CreatedAt: r.CreatedAt(), PendingSince: requestSentAt(r)}
	var o *order.Order
	if r.OrderID() != "" {
		var err error
		if o, err = h.orders.GetByID(ctx, q.TenantID, order.ID(r.OrderID())); err != nil {
			return ReceiptView{}, fmt.Errorf("orders get_receipt: the receipt's order: %w", err)
		}
		v.OrderNumber = documentnumber.Format(documentnumber.KindSalesOrder, o.NumberSeq())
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
	if v.Cancel, err = h.cancel.Handle(ctx, ReceiptCancelOfferQuery{TenantID: q.TenantID, Receipt: r, Order: o}); err != nil {
		return ReceiptView{}, err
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
	ok, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), r.CustomerLeadID())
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
func (h GetReceiptHandler) orderEffect(ctx context.Context, tid tenancy.ID, r *receipt.Receipt, o *order.Order) (OrderEffectView, bool, error) {
	if !r.IsCancelled() {
		return OrderEffectView{}, false, nil
	}
	e, err := h.effects.GetByID(ctx, tid, receipteffect.ID(r.ID()))
	switch {
	case err == nil:
		v := OrderEffectView{Status: string(e.Status()), Reason: string(e.Reason()), OrderState: e.OrderState().String()}
		if d := e.Dismissal(); d != nil {
			v.Dismissal = &EffectDismissalView{At: d.At(), Reason: d.Reason(), MembershipID: d.By().MembershipID.String(), OperatorPerson: d.By().OperatorPersonID}
		}
		return v, true, nil
	case !errors.Is(err, receipteffect.ErrNotFound):
		return OrderEffectView{}, false, fmt.Errorf("orders get_receipt: the order effect: %w", err)
	}
	if ref, ok := o.TokenRef(); ok && ref == (order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}) {
		return OrderEffectView{Status: OrderEffectPending}, true, nil
	}
	return OrderEffectView{}, false, nil
}

func (h GetReceiptHandler) refundsOf(ctx context.Context, tid tenancy.ID, id receipt.ID) ([]AdvanceRefundView, error) {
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
		CancelledAt: r.CancelledAt(), Version: r.Version()}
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
	ListFailedByOrder(ctx context.Context, tenantID tenancy.ID, orderID string) ([]ReceiptEffectView, error)
}

// OrderReceiptEffectsQuery is the order as the order read loaded it (in the caller's lead scope).
type OrderReceiptEffectsQuery struct {
	TenantID tenancy.ID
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

// requestSentAt is when r's request to its order was last sent: its cancel's word for a cancelled receipt (the cancel's moment,
// or a retry's), else its token request (recorded, or a retry's). The stall clock of every wait on the order.
func requestSentAt(r *receipt.Receipt) time.Time {
	if req, ok := r.CancelRequest(); ok {
		return req.RequestedAt
	}
	if at := r.CancelledAt(); at != nil {
		return *at // a cancel kept no request (written outside the domain): the cancel's own moment
	}
	return r.PendingSince()
}

// MaxReceiptSearchCustomers is the most customers a receipts name search may match: the names are resolved by a bounded read of the customers' name
// index and the walk keeps the receipts of those customers, so a text that names more is customer_query_too_broad.
const MaxReceiptSearchCustomers = 200
