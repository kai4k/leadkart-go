// Package query holds Orders read-side handlers per TDL canon. Strict CQRS
// (ADR 0067): every handler returns a flat *View / []View read model, never a
// domain aggregate; the port maps the View straight to its wire DTO.
package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ErrOrderNotFound / ErrQuotationNotFound / ErrInvoiceNotFound surface when no
// row exists in the caller's tenant scope.
var (
	ErrOrderNotFound     = errors.New("orders query: order not found")
	ErrQuotationNotFound = errors.New("orders query: quotation not found")
	ErrInvoiceNotFound   = errors.New("orders query: invoice not found")
)

// ----- Read models ----------------------------------------------------------

// LineItemView is the read shape of one order/invoice line.
type LineItemView struct {
	ProductID      string
	SKU            string
	Description    string
	Quantity       int32
	UnitMrpPaise   int64
	ListRatePaise  int64
	DiscountBps    int32
	UnitSalePaise  int64
	GstRateBps     int32
	HSN            string
	RateOverridden bool
	PriceSource    string
	PTSRateMissing bool
	// SchemeID, FreeQuantity and SchemeValuation are [quotation.LineItem]'s.
	SchemeID        string
	FreeQuantity    int32
	SchemeValuation string
	// Batches are the batches the line ships, on invoice lines only.
	Batches []quotation.LineBatch
}

// TaxView is a sales document's GST by head and the states it was worked out between (PUR-I26):
// IGST between states, CGST + SGST within one, and the rupee round-off.
type TaxView struct {
	CompanyState  string
	PlaceOfSupply string
	CGSTPaise     int64
	SGSTPaise     int64
	IGSTPaise     int64
	RoundOffPaise int64
}

func taxViewOf(b quotation.TaxBasis, t quotation.Totals) TaxView {
	return TaxView{
		CompanyState: b.CompanyState, PlaceOfSupply: b.PlaceOfSupply,
		CGSTPaise: t.Tax.CGST, SGSTPaise: t.Tax.SGST, IGSTPaise: t.Tax.IGST, RoundOffPaise: t.RoundOffPaise,
	}
}

// OrderView is the read projection of an Order aggregate.
type OrderView struct {
	Version             int64
	ID                  string
	TenantID            string
	NumberDisplay       string // SO-1042 (LB-8)
	ApprovedQuotationID string
	CustomerLeadID      string
	// CustomerName and CustomerPhoneE164 are the lead's contact (LB-7), filled by the handlers from the
	// lead directory; empty where no directory is wired or the lead is gone.
	CustomerName      string
	CustomerPhoneE164 string
	State             string
	// StockState is what is recorded about the stock, on every read; Stock explains it on the single read.
	StockState        string
	Stock             *StockView
	Items             []LineItemView
	SubtotalPaise     int64
	TaxPaise          int64
	GrandTotalPaise   int64
	Tax               TaxView
	InvoiceID         string
	ConsignmentNoteID string
	ConfirmedAt       *time.Time
	PackedAt          *time.Time
	InvoicedAt        *time.Time
	DispatchedAt      *time.Time
	DeliveredAt       *time.Time
	CompletedAt       *time.Time
	CancelledAt       *time.Time
	// CancelRequestedAt is when the cancel's request to the settlement was last sent: the cancel's moment, or a retry's; the stall clock
	// the read counts from. Zero for an order that is not cancelled.
	CancelRequestedAt  time.Time
	CancellationReason string
	// CancelMoney is what a cancelled order's money does, as the person chose on the cancel (keep_as_advance, refund), "" when
	// none was on it or the order is not cancelled.
	CancelMoney string
	CreatedAt   time.Time
	// CreditTermsDays is the credit terms the order was confirmed under (nil before confirm);
	// CreditOverrideReason / CreditOverrideAt are set when it was confirmed past a credit hold.
	CreditTermsDays      *int
	CreditOverrideBy     string
	CreditOverrideReason string
	CreditOverrideAt     *time.Time
	// CreditOverrideByName is the overrider's display name (filled by the handlers; empty without a
	// member directory or for a member gone from it).
	CreditOverrideByName string
	// TokenKind and TokenID name the money that paid the order's token (receipt or cheque_payment, the receipt or the
	// payment), "" for none; the order read's token is read from them ([OrderTokenHandler]), never shown as they are.
	TokenKind string
	TokenID   string
	// StockRelease is the stock release the order waits for after it went back to quotation (nil when none): it cannot
	// be confirmed until Inventory answers (ADR 0086 §5: pending is visible, never timed out).
	StockRelease *StockReleaseView
	// Advance is the order's advance and DispatchGate the company's dispatch rule judged on it, filled by the single
	// read only ([GetOrderHandler]): the advance from quotation approved on (none on an order cancelled unconfirmed), the
	// gate from invoiced on.
	Advance      *AdvanceView
	DispatchGate *GateAnswer
	// BackorderOf, Backorders and Shortage are filled by the single read only.
	BackorderOf *OrderRefView
	Backorders  []OrderRefView
	Shortage    *ShortageView
	// ReductionReason and ReducedAt say why and when a short order was cut to the units there.
	ReductionReason string
	ReducedAt       *time.Time
}

// StockReleaseView is an order's wait for Inventory to release its stock: asked at RequestedAt; Stalled once it has
// waited [messaging.SagaStallAfter] (filled by the single read and the list, each by its clock).
type StockReleaseView struct {
	RequestedAt time.Time
	Stalled     bool
}

// StockView is what Inventory answered about a confirmed order's stock (single read): Shortfalls and Gap explain a
// short answer; Stalled once the answer has been waited for past [messaging.SagaStallAfter].
type StockView struct {
	State       string
	RequestedAt *time.Time
	Shortfalls  []StockShortfallView
	Gap         *StockGapView
	Stalled     bool
}

// StockShortfallView is a line Inventory could not hold in full, named from the order's own line.
type StockShortfallView struct {
	ProductID         string
	SKU               string
	Description       string
	RequestedQuantity int64
	AvailableQuantity int64
}

// StockGapView is the batch that would serve the order once its missing Field is filled.
type StockGapView struct {
	BatchID     string
	BatchNumber string
	Field       string
}

// QuotationView is the read projection of a Quotation aggregate (current
// revision only; full history is an admin concern, not the default read).
type QuotationView struct {
	ID                string
	TenantID          string
	NumberDisplay     string // QT-0935 (LB-8)
	CustomerLeadID    string
	CustomerName      string // the lead's contact name (LB-7)
	CustomerPhoneE164 string
	State             string
	RevisionNumber    int64
	Items             []LineItemView
	// SubtotalPaise, TaxPaise, GrandTotalPaise are the current revision's totals by
	// quotation.ComputeTotals, the rule the order and the invoice use (RW2-1, PUR-I26).
	SubtotalPaise   int64
	TaxPaise        int64
	GrandTotalPaise int64
	Tax             TaxView
	RejectionReason string
	CreatedAt       time.Time
	// CreditTermsDays is the credit terms the quotation asks for (nil = the customer's standard terms).
	CreditTermsDays *int
	// LicenceWarning is the single read's judgement of the customer's drug licences; empty when no
	// line needs one or nothing is wrong to say.
	LicenceWarning string
}

// InvoiceView is the read projection of an Invoice aggregate.
type InvoiceView struct {
	ID              string
	OrderID         string
	NumberDisplay   string
	Items           []LineItemView
	SubtotalPaise   int64
	TaxPaise        int64
	GrandTotalPaise int64
	Tax             TaxView
	// TaxLines is the invoice's per-HSN summary (one row per HSN and rate), as issued.
	TaxLines []TaxLineView
	IssuedAt time.Time
	// IssuedByOperatorPersonID is the operator's person who issued the invoice inside the company's operator scope, or "".
	IssuedByOperatorPersonID string
	// CustomerLeadID and Buyer are the customer as billed: the snapshot taken at issue.
	CustomerLeadID string
	Buyer          invoice.Buyer
	Seller         invoice.Seller
	Payment        invoice.Payment
	Terms          invoice.Terms
	DueOn          time.Time
	TermsDays      int
	// AmountInWords is GrandTotalPaise as the invoice prints it.
	AmountInWords string
	// CreditNotes are the invoice's credit notes, oldest first.
	CreditNotes []CreditNoteView
}

// TaxLineView is one row of an invoice's per-HSN summary: the taxable value and each head of the
// lines with that HSN and rate, adding up across the rows to the invoice's taxable value and tax.
type TaxLineView struct {
	HSNCode           string
	UQC               string // the unit of Quantity (GSTR-1 table 12; PAC: sale packs)
	Quantity          int64
	GSTRateBps        int32
	TaxableValuePaise int64
	CGSTPaise         int64
	SGSTPaise         int64
	IGSTPaise         int64
	TaxAmountPaise    int64
}

func taxLinesView(lines []invoice.TaxLine) []TaxLineView {
	out := make([]TaxLineView, len(lines))
	for i, l := range lines {
		out[i] = TaxLineView(l)
	}
	return out
}

// PaymentView is the read projection of a Payment aggregate.
type PaymentView struct {
	ID                string
	OrderID           string
	Kind              string
	Method            string
	AmountPaise       int64
	ExternalReference string
	ReceivedAt        time.Time
	ReversesPaymentID string
}

func lineItemsView(items []quotation.LineItem) []LineItemView {
	out := make([]LineItemView, len(items))
	for i, li := range items {
		out[i] = LineItemView{
			ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			ListRatePaise: li.ListRatePaise, DiscountBps: li.DiscountBps,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps, HSN: li.HSN, RateOverridden: li.RateOverridden,
			PriceSource: li.PriceSource, PTSRateMissing: li.PTSRateMissing,
			SchemeID: li.SchemeID, FreeQuantity: li.FreeQuantity, SchemeValuation: li.SchemeValuation,
			Batches: li.Batches,
		}
	}
	return out
}

// ----- GetOrder -------------------------------------------------------------

// GetOrderQuery selects a single order by ID under tenant scope. Scope is the
// caller's lead scope (leadscope, ADR 0075): an order on a lead outside it is
// [ErrOrderNotFound], exactly as an order that does not exist. The zero Scope
// sees nothing.
type GetOrderQuery struct {
	TenantID tenancy.ID
	OrderID  order.ID
	Scope    leadscope.Scope
}

// GetOrderHandler runs the single-order read.
type GetOrderHandler struct {
	orders    OrderLoader
	leads     LeadSource
	customers customerNames
	members   MemberNameReader
	gate      GateFactsReader
	now       func() time.Time

	policy     PolicyReader
	backorders BackorderReader
}

// NewGetOrderHandler wires the handler. leads answers who a lead is assigned to.
func NewGetOrderHandler(orders OrderLoader, leads LeadSource, opts ...Option) GetOrderHandler {
	if orders == nil {
		panic("query: NewGetOrderHandler orders required")
	}
	if leads == nil {
		panic("query: NewGetOrderHandler leads required")
	}
	st := newSettings(opts)
	return GetOrderHandler{orders: orders, leads: leads, customers: customerNames{st.customers}, members: st.members, gate: st.gate, now: st.now, policy: st.policy, backorders: st.backorders}
}

// Handle returns the order read model or [ErrOrderNotFound].
func (h GetOrderHandler) Handle(ctx context.Context, q GetOrderQuery) (*OrderView, error) {
	o, err := h.orders.GetByID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		if errors.Is(err, order.ErrNotFound) {
			return nil, ErrOrderNotFound
		}
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	visible, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), o.CustomerLeadID().String())
	if err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	if !visible {
		return nil, ErrOrderNotFound
	}
	one := []OrderView{OrderViewOf(o)}
	markStalledReleases(one, h.now())
	one[0].Stock = stockViewOf(o, h.now())
	if err := h.customers.nameOrders(ctx, q.TenantID, one); err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	if err := nameOverriders(ctx, h.members, q.TenantID, one); err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	if err := h.judgeGate(ctx, q.TenantID, o, &one[0]); err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	if err := h.linkSplit(ctx, q.TenantID, o, &one[0]); err != nil {
		return nil, fmt.Errorf("orders get_order: %w", err)
	}
	return &one[0], nil
}

// judgeGate fills the view's advance and dispatch gate from the order's money; without a facts reader, or before the
// order has either, they stay nil.
func (h GetOrderHandler) judgeGate(ctx context.Context, tid tenancy.ID, o *order.Order, v *OrderView) error {
	cancelledUnconfirmed := o.State() == order.StateCancelled && o.ConfirmedAt() == nil
	if h.gate == nil || o.State() == order.StateQuotationDraft || cancelledUnconfirmed {
		return nil
	}
	f, err := h.gate.GateFacts(ctx, tid, o)
	if err != nil {
		return fmt.Errorf("read the order's gate facts: %w", err)
	}
	v.Advance = &AdvanceView{
		Mode: f.Payment.AdvanceMode, RequiredPaise: f.AdvanceRequiredPaise, PaidPaise: f.AdvancePaidPaise,
		Met: f.Waived || f.AdvancePaidPaise >= f.AdvanceRequiredPaise, Waived: f.Waived,
	}
	if o.InvoicedAt() != nil && o.State() != order.StateCancelled {
		gate := f.DispatchGate()
		v.DispatchGate = &gate
	}
	return nil
}

// ----- GetQuotation ---------------------------------------------------------

// GetQuotationQuery selects a single quotation by ID under tenant scope. Scope
// is the caller's lead scope, as for [GetOrderQuery].
type GetQuotationQuery struct {
	TenantID    tenancy.ID
	QuotationID quotation.ID
	Scope       leadscope.Scope
}

// GetQuotationHandler runs the single-quotation read.
type GetQuotationHandler struct {
	quotations QuotationLoader
	leads      LeadSource
	customers  customerNames
	warner     licenceWarner
}

// NewGetQuotationHandler wires the handler. leads answers who a lead is assigned to.
func NewGetQuotationHandler(quotations QuotationLoader, leads LeadSource, opts ...Option) GetQuotationHandler {
	if quotations == nil {
		panic("query: NewGetQuotationHandler quotations required")
	}
	if leads == nil {
		panic("query: NewGetQuotationHandler leads required")
	}
	s := newSettings(opts)
	return GetQuotationHandler{quotations: quotations, leads: leads, customers: customerNames{s.customers}, warner: s.warner}
}

// Handle returns the quotation read model or [ErrQuotationNotFound].
func (h GetQuotationHandler) Handle(ctx context.Context, q GetQuotationQuery) (*QuotationView, error) {
	quo, err := h.quotations.GetByID(ctx, q.TenantID, q.QuotationID)
	if err != nil {
		if errors.Is(err, quotation.ErrNotFound) {
			return nil, ErrQuotationNotFound
		}
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	visible, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), quo.CustomerLeadID().String())
	if err != nil {
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	if !visible {
		return nil, ErrQuotationNotFound
	}
	v, err := QuotationViewOf(quo)
	if err != nil {
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	if v.LicenceWarning, err = h.warner.warning(ctx, q.TenantID, quo); err != nil {
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	one := []QuotationView{v}
	if err := h.customers.nameQuotations(ctx, q.TenantID, one); err != nil {
		return nil, fmt.Errorf("orders get_quotation: %w", err)
	}
	return &one[0], nil
}

// ----- GetInvoiceByOrder ----------------------------------------------------

// GetInvoiceByOrderQuery selects the invoice attached to an order.
type GetInvoiceByOrderQuery struct {
	TenantID tenancy.ID
	OrderID  order.ID
	// Scope is the caller's lead scope for the order (ADR 0075): an order outside it is
	// [ErrOrderNotFound], as one that does not exist. The zero Scope sees nothing.
	Scope leadscope.Scope
}

// orderVisible is the one check every order sub-resource read starts with: the order
// exists and its lead is in scope, else [ErrOrderNotFound].
func orderVisible(ctx context.Context, orders OrderLoader, leads LeadSource, tid tenancy.ID, id order.ID, scope leadscope.Scope) error {
	o, err := orders.GetByID(ctx, tid, id)
	if err != nil {
		if errors.Is(err, order.ErrNotFound) {
			return ErrOrderNotFound
		}
		return fmt.Errorf("orders order_visible: %w", err)
	}
	visible, err := leadVisible(ctx, scope, leads, tenancy.ID(tid), o.CustomerLeadID().String())
	if err != nil {
		return fmt.Errorf("orders order_visible: %w", err)
	}
	if !visible {
		return ErrOrderNotFound
	}
	return nil
}

// GetInvoiceByOrderHandler runs the by-order invoice read.
type GetInvoiceByOrderHandler struct {
	orders   OrderLoader
	invoices InvoiceLoader
	notes    CreditNoteLoader
	leads    LeadSource
	now      func() time.Time
}

// NewGetInvoiceByOrderHandler wires the handler.
func NewGetInvoiceByOrderHandler(orders OrderLoader, invoices InvoiceLoader, notes CreditNoteLoader, leads LeadSource, opts ...Option) GetInvoiceByOrderHandler {
	if orders == nil || invoices == nil || notes == nil || leads == nil {
		panic("query: NewGetInvoiceByOrderHandler orders, invoices, notes and leads required")
	}
	return GetInvoiceByOrderHandler{orders: orders, invoices: invoices, notes: notes, leads: leads, now: newSettings(opts).now}
}

// Handle returns the invoice read model, [ErrOrderNotFound] (no such order, or outside
// the scope) or [ErrInvoiceNotFound].
func (h GetInvoiceByOrderHandler) Handle(ctx context.Context, q GetInvoiceByOrderQuery) (*InvoiceView, error) {
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, q.OrderID, q.Scope); err != nil {
		return nil, err
	}
	inv, err := h.invoices.GetByOrderID(ctx, q.TenantID, q.OrderID)
	if err != nil {
		if errors.Is(err, invoice.ErrNotFound) {
			return nil, ErrInvoiceNotFound
		}
		return nil, fmt.Errorf("orders get_invoice_by_order: %w", err)
	}
	return invoiceWithNotes(ctx, h.notes, q.TenantID, inv, h.now())
}

func invoiceViewOf(inv *invoice.Invoice) InvoiceView {
	return InvoiceView{
		ID:                       inv.ID().String(),
		OrderID:                  inv.OrderID().String(),
		NumberDisplay:            inv.Number().String(),
		Items:                    lineItemsView(inv.LineItems()),
		SubtotalPaise:            inv.SubtotalPaise(),
		TaxPaise:                 inv.TaxPaise(),
		GrandTotalPaise:          inv.GrandTotalPaise(),
		Tax:                      taxViewOf(inv.TaxBasis(), inv.Totals()),
		TaxLines:                 taxLinesView(inv.TaxLines()),
		IssuedAt:                 inv.IssuedAt(),
		IssuedByOperatorPersonID: inv.Issuer().OperatorPersonID,
		CustomerLeadID:           inv.Buyer().LeadID,
		Buyer:                    inv.Buyer(),
		Seller:                   inv.Seller(),
		Payment:                  inv.Payment(),
		Terms:                    inv.Terms(),
		DueOn:                    inv.DueOn(),
		TermsDays:                inv.TermsDays(),
	}
}

// invoiceWithNotes is the single invoice read: the invoice as issued plus its credit notes.
func invoiceWithNotes(ctx context.Context, notes CreditNoteLoader, tid tenancy.ID, inv *invoice.Invoice, now time.Time) (*InvoiceView, error) {
	found, err := notes.ListByInvoice(ctx, tid, inv.ID())
	if err != nil {
		return nil, fmt.Errorf("orders invoice credit notes: %w", err)
	}
	words, err := amountwords.Rupees(inv.GrandTotalPaise())
	if err != nil {
		return nil, fmt.Errorf("orders invoice amount in words: %w", err)
	}
	v := invoiceViewOf(inv)
	v.AmountInWords = words
	v.CreditNotes = make([]CreditNoteView, 0, len(found))
	for _, n := range found {
		v.CreditNotes = append(v.CreditNotes, creditNoteView(inv.OrderID(), n, found, now))
	}
	return &v, nil
}

// ----- ListPaymentsByOrder --------------------------------------------------

// ListPaymentsByOrderQuery selects an order's payments in receipt order.
type ListPaymentsByOrderQuery struct {
	TenantID tenancy.ID
	OrderID  order.ID
	// Scope is the caller's lead scope for the order, as for [GetInvoiceByOrderQuery].
	Scope leadscope.Scope
}

// ListPaymentsByOrderHandler runs the payments read.
type ListPaymentsByOrderHandler struct {
	orders   OrderLoader
	payments PaymentLoader
	leads    LeadSource
}

// NewListPaymentsByOrderHandler wires the handler.
func NewListPaymentsByOrderHandler(orders OrderLoader, payments PaymentLoader, leads LeadSource) ListPaymentsByOrderHandler {
	if orders == nil || payments == nil || leads == nil {
		panic("query: NewListPaymentsByOrderHandler orders, payments and leads required")
	}
	return ListPaymentsByOrderHandler{orders: orders, payments: payments, leads: leads}
}

// Handle returns the order's payment read models, or [ErrOrderNotFound] (no such order,
// or outside the scope).
func (h ListPaymentsByOrderHandler) Handle(ctx context.Context, q ListPaymentsByOrderQuery) ([]PaymentView, error) {
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, q.OrderID, q.Scope); err != nil {
		return nil, err
	}
	ps, err := h.payments.ListByOrder(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return nil, fmt.Errorf("orders list_payments: %w", err)
	}
	out := make([]PaymentView, 0, len(ps))
	for _, p := range ps {
		out = append(out, paymentViewOf(p))
	}
	return out, nil
}

// paymentViewOf maps a Payment aggregate to its read model.
func paymentViewOf(p *payment.Payment) PaymentView {
	return PaymentView{
		ID: p.ID().String(), OrderID: p.OrderID().String(),
		Kind: p.Kind().String(), Method: p.Method().String(), AmountPaise: p.AmountPaise(),
		ExternalReference: p.ExternalReference(), ReceivedAt: p.ReceivedAt(),
		ReversesPaymentID: p.ReversesPaymentID().String(),
	}
}

// OrderViewOf maps an Order aggregate to its read model. The list readers use
// it too, so the list and the single read can never disagree on a field.
func OrderViewOf(o *order.Order) OrderView {
	overrideBy, overrideReason, overrideAt := o.CreditOverride()
	ref, _ := o.TokenRef()
	var release *StockReleaseView
	if _, since := o.StockReleasePending(); since != nil {
		release = &StockReleaseView{RequestedAt: *since}
	}
	_, reducedWhy, reducedAt := o.Reduction()
	return OrderView{
		ReductionReason:      reducedWhy,
		ReducedAt:            reducedAt,
		StockRelease:         release,
		CreditTermsDays:      o.CreditTermsDays(),
		CreditOverrideBy:     overrideBy.String(),
		CreditOverrideReason: overrideReason,
		CreditOverrideAt:     overrideAt,
		ID:                   o.ID().String(),
		TenantID:             o.TenantID().String(),
		NumberDisplay:        documentnumber.Format(documentnumber.KindSalesOrder, o.NumberSeq()),
		ApprovedQuotationID:  o.ApprovedQuotationID().String(),
		CustomerLeadID:       o.CustomerLeadID().String(),
		State:                o.State().String(),
		StockState:           string(o.StockState()),
		Items:                lineItemsView(o.ConfirmedItems()),
		SubtotalPaise:        o.SubtotalPaise(),
		TaxPaise:             o.TaxPaise(),
		GrandTotalPaise:      o.GrandTotalPaise(),
		Tax:                  taxViewOf(o.TaxBasis(), o.Totals()),
		InvoiceID:            o.InvoiceID(),
		ConsignmentNoteID:    o.ConsignmentNoteID(),
		ConfirmedAt:          o.ConfirmedAt(),
		PackedAt:             o.PackedAt(),
		InvoicedAt:           o.InvoicedAt(),
		DispatchedAt:         o.DispatchedAt(),
		DeliveredAt:          o.DeliveredAt(),
		CompletedAt:          o.CompletedAt(),
		CancelledAt:          o.CancelledAt(),
		CancelRequestedAt:    cancelRequestedAt(o),
		CancellationReason:   o.CancellationReason(),
		CancelMoney:          string(o.CancelMoney()),
		CreatedAt:            o.CreatedAt(),
		Version:              o.Version(),
		TokenKind:            string(ref.Kind),
		TokenID:              ref.ID,
	}
}

// QuotationViewOf maps a Quotation aggregate (current revision) to its read model. The totals are
// worked out on the revision's frozen basis; a revision the tax rule refuses (never stored: the
// aggregate checks it) is an error.
func QuotationViewOf(quo *quotation.Quotation) (QuotationView, error) {
	rev := quo.CurrentRevision()
	t, err := rev.Totals(gsttax.Sales{})
	if err != nil {
		return QuotationView{}, fmt.Errorf("orders quotation %s totals: %w", quo.ID(), err)
	}
	return QuotationView{
		SubtotalPaise:   t.SubtotalPaise,
		TaxPaise:        t.TaxPaise(),
		GrandTotalPaise: t.GrandTotalPaise,
		Tax:             taxViewOf(rev.TaxBasis, t),
		ID:              quo.ID().String(),
		TenantID:        quo.TenantID().String(),
		NumberDisplay:   documentnumber.Format(documentnumber.KindQuotation, quo.NumberSeq()),
		CustomerLeadID:  quo.CustomerLeadID().String(),
		State:           quo.State().String(),
		RevisionNumber:  rev.Number,
		Items:           lineItemsView(rev.Items),
		RejectionReason: quo.RejectionReason(),
		CreatedAt:       quo.CreatedAt(),
		CreditTermsDays: quo.CreditTermsDays(),
	}, nil
}

// markStalledReleases reads, at now, whether each view's stock release has waited past the saga's stall time
// (stalled): the single read and the list row show the same wait (apply credit plan 2 T8).
func markStalledReleases(views []OrderView, now time.Time) {
	for i := range views {
		if r := views[i].StockRelease; r != nil {
			r.Stalled = stalled(StallStockRelease, true, r.RequestedAt, now)
		}
	}
}

// stockViewOf maps the order's reservation record, judging at now whether its answer has stalled.
func stockViewOf(o *order.Order, now time.Time) *StockView {
	v := &StockView{State: string(o.StockState()), RequestedAt: o.StockRequestedAt(), Shortfalls: []StockShortfallView{}}
	items := o.ConfirmedItems()
	for _, s := range o.StockShortfalls() {
		line := StockShortfallView{ProductID: s.ProductID, RequestedQuantity: s.RequestedQuantity, AvailableQuantity: s.AvailableQuantity}
		if i := slices.IndexFunc(items, func(it quotation.LineItem) bool { return it.ProductID == s.ProductID }); i >= 0 {
			line.SKU, line.Description = items[i].SKU, items[i].Description
		}
		v.Shortfalls = append(v.Shortfalls, line)
	}
	if g := o.StockGap(); g != nil {
		v.Gap = &StockGapView{BatchID: g.BatchID, BatchNumber: g.BatchNumber, Field: g.Field}
	}
	if v.RequestedAt != nil {
		v.Stalled = stalled(StallStockReservation, o.StockState() == order.StockAwaiting, *v.RequestedAt, now)
	}
	return v
}

// cancelRequestedAt is when the cancel's request to the settlement was last sent, zero for an order that is not cancelled.
func cancelRequestedAt(o *order.Order) time.Time {
	r, _ := o.CancelRequest()
	return r.RequestedAt
}
