package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/parcel"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ----- ConfirmOrder (→ confirmed, emits OrderConfirmedV1) -------------------

// ConfirmOrderCommand advances token_paid → confirmed + publishes the enriched
// OrderConfirmedV1 (line snapshot) for Inventory stock reservation.
//
// The credit gate (design invoice-due-dates-design.md) runs here, inside the transaction, with the
// customer's credit lock held and read AFTER the order row is locked (lock order: order, then
// customer). OverrideReason confirms past a hold and needs CanOverride (orders.credit.override).
// TermsDays asks for credit terms for this order; longer than the customer's standard needs
// CanManageCredit (orders.credit.manage).
type ConfirmOrderCommand struct {
	TenantID              tenancy.ID
	OrderID               order.ID
	ConfirmedByMembership memberid.ID
	OverrideReason        string
	CanOverride           bool
	TermsDays             *int
	CanManageCredit       bool
}

// ConfirmOrderResult carries what the confirm learned beyond the order: the credit warnings of a
// company that warns instead of blocking.
type ConfirmOrderResult struct {
	CreditWarnings []string
}

// ConfirmOrderHandler runs the confirm flow.
type ConfirmOrderHandler struct {
	uow        pg.UnitOfWork
	orders     order.Repository
	quotations quotation.Repository
	payments   payment.Repository
	held       HeldTokenReader
	tokens     TokenLiveReader
	enqueuer   OutboxEnqueuer
	accounts   customeraccount.Repository
	exposure   customeraccount.ExposureReader
	rules      ConfirmRules
	now        func() time.Time
	// newRequestID mints the reservation request a confirm asks Inventory to reserve the order's stock under.
	newRequestID func() string
	standing     CustomerStandingReader
	policy       PolicyReader
	products     CatalogReader
}

// HeldTokenReader answers the money an order holds as its token: the sum of its held token receipts (the token saga).
type HeldTokenReader interface {
	GetHeldPaiseOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (int64, error)
}

// TokenLiveReader answers, in one statement in the caller's transaction, how much the money an order names as its token
// still pays it (0 when it does not): a token receipt not cancelled and still earmarked (pending, held or applied), or a cleared
// cheque line no cheque_return of the same cheque and presentation reverses. The money side takes token money away
// under the customer's money lock and the order's own step follows by event, so a confirm reads it under that lock.
type TokenLiveReader interface {
	LiveTokenPaise(ctx context.Context, tid tenancy.ID, ref order.TokenRef) (int64, error)
}

// NewConfirmOrderHandler wires the handler. payments answers what this order has already been paid and held the
// token receipts it holds: the gate judges only the part still unpaid (RCV-I5, F22). tokens answers whether a
// token_paid order's token money still stands (apply credit plan 2 T9). newRequestID mints the reservation request of
// each confirm (apply credit plan 2 T8).
func NewConfirmOrderHandler(
	uow pg.UnitOfWork, orders order.Repository, quotations quotation.Repository, payments payment.Repository, held HeldTokenReader, tokens TokenLiveReader,
	enqueuer OutboxEnqueuer, accounts customeraccount.Repository, exposure customeraccount.ExposureReader, rules ConfirmRules, now func() time.Time, newRequestID func() string,
) ConfirmOrderHandler {
	if accounts == nil || exposure == nil || rules == nil || quotations == nil || payments == nil || held == nil || tokens == nil {
		panic("command: NewConfirmOrderHandler needs the quotations, the payments, the held tokens, the token liveness, the customer accounts, the exposure reader and the credit rules")
	}
	if now == nil || newRequestID == nil {
		panic("NewConfirmOrderHandler requires a clock and a request id factory")
	}
	return ConfirmOrderHandler{uow: uow, orders: orders, quotations: quotations, payments: payments, held: held, tokens: tokens, enqueuer: enqueuer, accounts: accounts,
		exposure: exposure, rules: rules, now: now, newRequestID: newRequestID}
}

// Handle judges the advance and the credit of an order at quotation_approved or token_paid, advances to confirmed and enqueues OrderConfirmedV1 in one tx.
// An advance that is due and not paid is [*order.AdvanceNotMetError]; a [*CreditHoldError] is the gate stopping the
// confirm. An override reason from a caller who may override waives both and is recorded once. An order whose stock is still being released after a return to
// quotation is [order.ErrStockReleasePending], decided before the gate takes the customer's money lock.
// A token_paid order whose token money is gone (taken away by the money side, the order's own step still on its way) is
// [order.ErrTokenWithdrawn], decided under that lock before anything is written.
func (h ConfirmOrderHandler) Handle(ctx context.Context, cmd ConfirmOrderCommand) (ConfirmOrderResult, error) {
	var result ConfirmOrderResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var ev integrationevents.OrderConfirmedV1
		if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			now := h.now().UTC()
			if pending, _ := o.StockReleasePending(); pending != "" {
				return false, fmt.Errorf("confirm: %w", order.ErrStockReleasePending)
			}
			in := order.ConfirmInput{Actor: cmd.ConfirmedByMembership, Now: now, ReservationRequestID: h.newRequestID()}
			// any other state is not judged: a repeat of a confirm is a no-op, the rest the order refuses
			if o.State() == order.StateQuotationApproved || o.State() == order.StateTokenPaid {
				var err error
				if result.CreditWarnings, err = h.judge(ctx, cmd, o, &in); err != nil {
					return false, err
				}
			}
			if err := o.Confirm(in); err != nil {
				return false, fmt.Errorf("confirm: %w", err)
			}
			var err error
			if ev, err = buildOrderConfirmed(o, cmd.ConfirmedByMembership, now); err != nil {
				return false, err
			}
			return true, nil
		}); err != nil {
			return err
		}
		return h.enqueuer.EnqueueInTx(ctx, ev)
	})
	return result, err
}

// judge takes the customer's money lock (order then money), measures the order's advance into in under it, refuses a
// short one that is not overridden and runs the credit gate.
func (h ConfirmOrderHandler) judge(ctx context.Context, cmd ConfirmOrderCommand, o *order.Order, in *order.ConfirmInput) ([]string, error) {
	if err := h.exposure.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
		return nil, fmt.Errorf("lock customer credit: %w", err)
	}
	rules, err := h.rules.AdvanceRules(ctx, cmd.TenantID)
	if err != nil {
		return nil, fmt.Errorf("read the advance rules: %w", err)
	}
	in.AdvanceRequiredPaise = commercepolicy.AdvanceRequiredPaise(rules, o.GrandTotalPaise())
	if in.AdvancePaidPaise, err = advancePaid(ctx, h.tokens, o); err != nil {
		return nil, err
	}
	short := in.AdvancePaidPaise < in.AdvanceRequiredPaise
	switch {
	case short && cmd.OverrideReason == "":
		return nil, &order.AdvanceNotMetError{RequiredPaise: in.AdvanceRequiredPaise, PaidPaise: in.AdvancePaidPaise}
	case short && !cmd.CanOverride:
		return nil, ErrCreditOverrideDenied
	}
	in.Waive = short
	if err := h.checkLicences(ctx, cmd.TenantID, o, in.Now); err != nil {
		return nil, err
	}
	return h.creditGate(ctx, cmd, o, short, in.Now)
}

// WithLicenceGate makes a confirm refuse a prescription-schedule line for a customer without a usable drug licence.
// products answers each line's schedule as it is now: it may have changed, or been unrecorded, at quoting.
func (h ConfirmOrderHandler) WithLicenceGate(standing CustomerStandingReader, policy PolicyReader, products CatalogReader) ConfirmOrderHandler {
	h.standing, h.policy, h.products = standing, policy, products
	return h
}

func (h ConfirmOrderHandler) checkLicences(ctx context.Context, tenantID tenancy.ID, o *order.Order, now time.Time) error {
	if h.standing == nil {
		return nil
	}
	items := o.ConfirmedItems()
	current, err := h.products.CatalogPrices(ctx, tenantID, productIDs(items))
	if err != nil {
		return fmt.Errorf("read product schedules: %w", err)
	}
	if !customerlicence.RequiredFor(items, current) {
		return nil
	}
	p, err := h.policy.ReadPolicy(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("read the business day: %w", err)
	}
	licences, err := h.standing.Licences(ctx, tenantID, o.CustomerLeadID().String())
	if err != nil {
		return fmt.Errorf("read customer licences: %w", err)
	}
	return customerlicence.Check(licences, expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes))
}

func productIDs(items []quotation.LineItem) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ProductID
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// creditGate resolves the order's credit terms, judges the customer's credit and records the terms
// and any override on the order: one override, when the advance is short (advanceShort) or the gate
// blocks. It returns the warnings of a company that warns.
func (h ConfirmOrderHandler) creditGate(ctx context.Context, cmd ConfirmOrderCommand, o *order.Order, advanceShort bool, now time.Time) ([]string, error) {
	lead := o.CustomerLeadID().String()
	if err := h.requireLiveToken(ctx, cmd.TenantID, o); err != nil {
		return nil, err
	}
	rules, err := h.rules.CreditRules(ctx, cmd.TenantID)
	if err != nil {
		return nil, fmt.Errorf("read credit rules: %w", err)
	}
	acc, err := h.accounts.GetByID(ctx, cmd.TenantID, lead)
	if err != nil {
		return nil, fmt.Errorf("read customer account: %w", err)
	}
	terms, err := h.resolveTerms(ctx, cmd, o, customeraccount.ResolveTerms(nil, acc, rules.DefaultTermsDays))
	if err != nil {
		return nil, err
	}
	if err := o.SnapshotCreditTerms(terms); err != nil {
		return nil, err
	}
	ex, err := h.exposure.Exposure(ctx, cmd.TenantID, lead, overdueCutoff(rules, now))
	if err != nil {
		return nil, fmt.Errorf("read customer exposure: %w", err)
	}
	unpaid, err := h.unpaid(ctx, cmd.TenantID, o)
	if err != nil {
		return nil, err
	}
	d := customeraccount.Evaluate(gateInputFor(rules, acc, ex, unpaid))
	if err := recordOverride(cmd, o, d, ex.CreditToApplyPaise, advanceShort, now); err != nil {
		return nil, err
	}
	if !d.Warned {
		return nil, nil
	}
	warnings := make([]string, len(d.Reasons))
	for i, r := range d.Reasons {
		warnings[i] = string(r)
	}
	return warnings, nil
}

// recordOverride refuses a blocked customer without a permitted override, and records the override the order needs.
func recordOverride(cmd ConfirmOrderCommand, o *order.Order, d customeraccount.Decision, creditToApplyPaise int64, advanceShort bool, now time.Time) error {
	overridden := cmd.OverrideReason != "" && cmd.CanOverride
	switch {
	case d.Blocked && !overridden && cmd.OverrideReason != "":
		return ErrCreditOverrideDenied
	case d.Blocked && !overridden:
		return &CreditHoldError{Reasons: d.Reasons, ExposurePaise: d.ExposurePaise, LimitPaise: d.LimitPaise, CreditToApplyPaise: creditToApplyPaise}
	}
	if overridden && (advanceShort || d.Blocked) {
		return o.RecordCreditOverride(cmd.ConfirmedByMembership, cmd.OverrideReason, now)
	}
	return nil
}

// requireLiveToken refuses, under the customer's money lock, a token_paid order whose token money is gone: its token
// receipt cancelled, or the cheque line that paid it returned after clearance, while the order's own step (the receipt
// cancel's, the cheque return's) is still on its way. The money side takes token money away under that lock, so the
// read (one statement, [TokenLiveReader]) is consistent with it. A token taken by hand names no money and is not read.
func (h ConfirmOrderHandler) requireLiveToken(ctx context.Context, tid tenancy.ID, o *order.Order) error {
	ref, ok := o.TokenRef()
	if !ok {
		return nil
	}
	live, err := h.tokens.LiveTokenPaise(ctx, tid, ref)
	if err != nil {
		return fmt.Errorf("read the order's token money: %w", err)
	}
	if live == 0 {
		return fmt.Errorf("confirm: %w: %s %s", order.ErrTokenWithdrawn, ref.Kind, ref.ID)
	}
	return nil
}

// resolveTerms is the order's credit terms: the confirm's own request, else the quotation's, else the
// customer's standard; asked terms beyond the standard need the confirmer's orders.credit.manage.
func (h ConfirmOrderHandler) resolveTerms(ctx context.Context, cmd ConfirmOrderCommand, o *order.Order, standard int) (int, error) {
	asked := cmd.TermsDays
	if asked == nil {
		days, ok, err := h.quotedTerms(ctx, cmd.TenantID, o)
		if err != nil {
			return 0, err
		}
		if !ok {
			return standard, nil
		}
		asked = &days
	}
	if *asked > standard && !cmd.CanManageCredit {
		return 0, ErrTermsNeedManage
	}
	return *asked, nil
}

// unpaid is the credit this order asks for: what is still unpaid of it (an advance or a token is no
// credit), read under the order's row lock and the customer's money lock, as the other unbilled orders are judged net
// of their payments: the order's total less its net payments and less the token receipts it holds (F22). The token is
// counted from the receipts (held), never from the order's token ref, which names money but not that it is still there.
func (h ConfirmOrderHandler) unpaid(ctx context.Context, tid tenancy.ID, o *order.Order) (int64, error) {
	paid, err := h.payments.ListByOrder(ctx, tid, o.ID())
	if err != nil {
		return 0, fmt.Errorf("read the order's payments: %w", err)
	}
	held, err := h.held.GetHeldPaiseOfOrder(ctx, tid, o.ID().String())
	if err != nil {
		return 0, fmt.Errorf("read the order's held token: %w", err)
	}
	return max(o.GrandTotalPaise()-payment.NetPaise(paid)-held, 0), nil
}

// quotedTerms is the credit terms the order's approved quotation asked for (nil = none asked).
func (h ConfirmOrderHandler) quotedTerms(ctx context.Context, tid tenancy.ID, o *order.Order) (days int, asked bool, err error) {
	q, err := h.quotations.GetByID(ctx, tid, o.ApprovedQuotationID())
	if err != nil {
		if errors.Is(err, quotation.ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("read the quotation's credit terms: %w", err)
	}
	if t := q.CreditTermsDays(); t != nil {
		return *t, true, nil
	}
	return 0, false, nil
}

func buildOrderConfirmed(o *order.Order, actor memberid.ID, now time.Time) (integrationevents.OrderConfirmedV1, error) {
	tid, err := uuid.Parse(o.TenantID().String())
	if err != nil {
		return integrationevents.OrderConfirmedV1{}, fmt.Errorf("confirm: tenant id: %w", err)
	}
	return integrationevents.OrderConfirmedV1{
		OrderID:                 o.ID().String(),
		TenantIDClaim:           tid,
		CustomerLeadID:          o.CustomerLeadID().String(),
		Items:                   integrationevents.LineItems(o.ConfirmedItems()),
		GrandTotalPaise:         o.GrandTotalPaise(),
		ConfirmedAtUTC:          now,
		ConfirmedByMembershipID: actor.String(),
		ReservationRequestID:    o.ReservationRequestID(),
		SellerMembershipID:      o.SellerMembershipID().String(),
	}, nil
}

// ----- PackOrder (→ packed, emits OrderPackedV1) ----------------------------

// PackOrderCommand advances confirmed → packed + publishes the enriched
// OrderPackedV1 (carrier logistics) for the Dispatch consignment-note slot.
type PackOrderCommand struct {
	TenantID           tenancy.ID
	OrderID            order.ID
	CarrierName        string
	BoxCount           int32
	WeightGrams        int64
	ExpectedDeliveryAt *time.Time
	PackedByMembership memberid.ID
	// PackedByOperatorPersonID is LeadKart's operator person when staff pack inside the company's operator scope (their
	// membership is the session's synthetic one), else "". The auto-invoice names them as the invoice's issuer.
	PackedByOperatorPersonID string
}

// PackOrderHandler runs the pack flow (confirmed → packed) + emits
// OrderPackedV1. Invoicing is a SEPARATE step: the auto-invoice subscriber on
// orders.order_packed.v1 (default path) or the manual InvoiceOrder route runs
// InvoiceOrder, which advances packed → invoiced. The AttachConsignment saga
// handler tolerates the not-yet-invoiced window via retry (ADR 0063 §4).
type PackOrderHandler struct {
	uow      pg.UnitOfWork
	orders   order.Repository
	enqueuer OutboxEnqueuer
	stock    StockExpiryChecker
	now      func() time.Time
}

// NewPackOrderHandler wires the handler. stock is required: it is how Orders
// learns, without importing Inventory, that the order holds expired stock.
func NewPackOrderHandler(uow pg.UnitOfWork, orders order.Repository, enqueuer OutboxEnqueuer, stock StockExpiryChecker, now func() time.Time) PackOrderHandler {
	if stock == nil {
		panic("command: NewPackOrderHandler stock guard required")
	}
	if now == nil {
		panic("NewPackOrderHandler requires a clock")
	}
	return PackOrderHandler{uow: uow, orders: orders, enqueuer: enqueuer, stock: stock, now: now}
}

// Handle advances to packed + enqueues OrderPackedV1 in one tx. A pack of an order already packed is idempotent: the order
// does not move and nothing is published (apply credit plan 2 T8 review minor 2: a second order_packed with a new moment
// would refresh Dispatch's note as a newer pack).
func (h PackOrderHandler) Handle(ctx context.Context, cmd PackOrderCommand) error {
	// The consignment note's own rules (common/parcel), checked BEFORE any
	// state change: a pack Dispatch would refuse must never reach `packed`.
	// ONE clock reading: the moment the rules are judged at is the PackedAtUTC
	// the event carries, and Dispatch judges the consignment note at that same
	// moment, so the two can never disagree about the delivery date.
	now := h.now().UTC()
	if err := parcel.Validate(parcel.Details{
		CarrierName: cmd.CarrierName, BoxCount: cmd.BoxCount,
		WeightGrams: cmd.WeightGrams, ExpectedDeliveryAt: cmd.ExpectedDeliveryAt,
	}, now); err != nil {
		return fmt.Errorf("orders pack_order: %w", err)
	}
	// Expired stock is never sold. The pack is what starts the invoice, the
	// consignment note and the stock consume, so it is refused here, before any
	// state change, when a batch the order holds is past its printed expiry on the
	// company's business day. Asked outside the transaction: the answer comes from
	// another module's read, and a second pooled connection taken inside a
	// transaction is the pool-deadlock shape.
	expired, err := h.stock.HoldsUnsellableStock(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("orders pack_order: check held stock expiry: %w", err)
	}
	if expired {
		return fmt.Errorf("orders pack_order: %w", order.ErrStockExpired)
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var (
			customerLead string
			moved        bool
		)
		if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			wasPacked := o.State() == order.StatePacked
			if err := o.MarkPacked(cmd.PackedByMembership, now); err != nil {
				return false, fmt.Errorf("pack: %w", err)
			}
			moved = !wasPacked
			customerLead = o.CustomerLeadID().String()
			return moved, nil
		}); err != nil {
			return err
		}
		if !moved {
			return nil // already packed: the pack is idempotent, no new fact (Dispatch's note keeps the pack it serves)
		}
		var eta *time.Time
		if cmd.ExpectedDeliveryAt != nil {
			t := cmd.ExpectedDeliveryAt.UTC()
			eta = &t
		}
		tid, err := uuid.Parse(cmd.TenantID.String())
		if err != nil {
			return fmt.Errorf("pack: tenant id: %w", err)
		}
		return h.enqueuer.EnqueueInTx(ctx, integrationevents.OrderPackedV1{
			OrderID:                  cmd.OrderID.String(),
			TenantIDClaim:            tid,
			CustomerLeadID:           customerLead,
			BoxCount:                 cmd.BoxCount,
			WeightGrams:              cmd.WeightGrams,
			CarrierName:              cmd.CarrierName,
			ExpectedDeliveryAtUTC:    eta,
			PackedAtUTC:              now,
			PackedByMembershipID:     cmd.PackedByMembership.String(),
			PackedByOperatorPersonID: cmd.PackedByOperatorPersonID,
		})
	})
}

// ----- AttachConsignment (links the note) -----------------------------------

// AttachConsignmentCommand links the Dispatch consignment-note id to the order. Saga-driven:
// the Dispatch consignment-note-created subscriber calls this once the slot exists (ADR 0063
// §4). It changes no state; the dispatch saga dispatches the order (Order.ConfirmDispatch) when the goods
// leave.
type AttachConsignmentCommand struct {
	TenantID          tenancy.ID
	OrderID           order.ID
	ConsignmentNoteID string
}

// AttachConsignmentHandler links the note.
type AttachConsignmentHandler struct {
	orders order.Repository
}

// NewAttachConsignmentHandler wires the handler.
func NewAttachConsignmentHandler(orders order.Repository) AttachConsignmentHandler {
	return AttachConsignmentHandler{orders: orders}
}

// Handle links the consignment; re-linking the same note persists nothing.
func (h AttachConsignmentHandler) Handle(ctx context.Context, cmd AttachConsignmentCommand) error {
	return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		prior := o.ConsignmentNoteID()
		if err := o.AttachConsignment(cmd.ConsignmentNoteID); err != nil {
			return false, fmt.Errorf("orders attach_consignment: %w", err)
		}
		return o.ConsignmentNoteID() != prior, nil
	})
}

// ----- MarkDelivered / CompleteOrder / CancelOrder --------------------------

// MarkOrderDeliveredCommand advances dispatched → delivered. Saga-driven (the
// Dispatch consignment-delivered subscriber) but also operator-reachable.
type MarkOrderDeliveredCommand struct {
	TenantID                 tenancy.ID
	OrderID                  order.ID
	TransitionedByMembership memberid.ID
	// DeliveredAt is when Dispatch recorded the delivery.
	DeliveredAt time.Time
}

// MarkOrderDeliveredHandler runs the delivered transition.
type MarkOrderDeliveredHandler struct {
	orders order.Repository
}

// NewMarkOrderDeliveredHandler wires the handler.
func NewMarkOrderDeliveredHandler(orders order.Repository) MarkOrderDeliveredHandler {
	return MarkOrderDeliveredHandler{orders: orders}
}

// Handle runs the delivered transition.
func (h MarkOrderDeliveredHandler) Handle(ctx context.Context, cmd MarkOrderDeliveredCommand) error {
	return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		priorState, priorAt := o.State(), o.DeliveredAt()
		if err := o.MarkDelivered(cmd.TransitionedByMembership, cmd.DeliveredAt); err != nil {
			return false, fmt.Errorf("orders mark_delivered: %w", err)
		}
		return o.State() != priorState || o.DeliveredAt() != priorAt, nil
	})
}

// UndoOrderDeliveryCommand takes a delivery back: Dispatch corrected it.
type UndoOrderDeliveryCommand struct {
	TenantID    tenancy.ID
	OrderID     order.ID
	CorrectedAt time.Time
}

// UndoOrderDeliveryHandler takes a delivery back.
type UndoOrderDeliveryHandler struct {
	orders order.Repository
}

// NewUndoOrderDeliveryHandler wires the handler.
func NewUndoOrderDeliveryHandler(orders order.Repository) UndoOrderDeliveryHandler {
	return UndoOrderDeliveryHandler{orders: orders}
}

// Handle takes the delivery back.
func (h UndoOrderDeliveryHandler) Handle(ctx context.Context, cmd UndoOrderDeliveryCommand) error {
	return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		return o.UndoDelivery(cmd.CorrectedAt), nil
	})
}

// CompleteOrderCommand advances delivered → complete.
type CompleteOrderCommand struct {
	TenantID                 tenancy.ID
	OrderID                  order.ID
	TransitionedByMembership memberid.ID
}

// CompleteOrderHandler runs the complete transition.
type CompleteOrderHandler struct {
	orders order.Repository
	now    func() time.Time
}

// NewCompleteOrderHandler wires the handler.
func NewCompleteOrderHandler(orders order.Repository, now func() time.Time) CompleteOrderHandler {
	if now == nil {
		panic("NewCompleteOrderHandler requires a clock")
	}
	return CompleteOrderHandler{orders: orders, now: now}
}

// Handle runs the complete transition.
func (h CompleteOrderHandler) Handle(ctx context.Context, cmd CompleteOrderCommand) error {
	return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
		prior := o.State()
		if err := o.MarkComplete(cmd.TransitionedByMembership, h.now().UTC()); err != nil {
			return false, fmt.Errorf("orders complete_order: %w", err)
		}
		return o.State() != prior, nil
	})
}

// CancelOrderCommand cancels a non-terminal order, with the person's word for the money on it; the drained
// OrderCancelledV1 carries it to the cancel's settlement and the other modules' compensations (ADR 0063 §4).
type CancelOrderCommand struct {
	TenantID tenancy.ID
	OrderID  order.ID
	Reason   string
	// CancelledByMembership is the membership the order moves with (an operator's session membership included);
	// OperatorPersonID is LeadKart's operator person when staff cancel inside the company's operator scope, else "" (the
	// settlement's author pair).
	CancelledByMembership memberid.ID
	OperatorPersonID      string
	// Money is what the money on the order does (keep_as_advance, refund; "" when none is on it) and Refund how a refund
	// is paid back (with refund only). Go never picks one (spec "Cancelling with money on it").
	Money  order.MoneyChoice
	Refund *order.RefundInstruction
	// CanRefund is whether the caller may record payments (a refund needs it, 403 otherwise).
	CanRefund bool
}

// CancelOrderHandler cancels an order in ONE tenant transaction under the order's row lock (O) and then its customer's
// money lock (P), rule R1 (F3a): under both, the cheques in hand for the order and the money the cancel frees are read
// and the person's choice checked against them, so the check and the cancel are one step against every money writer (a
// cheque clearing, a token receipt recorded, a refund). The money moves later, in the cancel's settlement
// ([SettleOrderCancellationHandler]), by the order's cancelled event.
type CancelOrderHandler struct {
	uow     pg.UnitOfWork
	orders  order.Repository
	money   MoneyLocker
	onOrder OrderMoneyReader
	clock   businessClock
}

// NewCancelOrderHandler wires the handler; terms gives the business day (and its offset, the day money came in). Every
// dependency is required.
func NewCancelOrderHandler(uow pg.UnitOfWork, orders order.Repository, money MoneyLocker, onOrder OrderMoneyReader, terms InvoiceTermsReader,
	now func() time.Time) CancelOrderHandler {
	if uow == nil || orders == nil || money == nil || onOrder == nil || terms == nil || now == nil {
		panic("command: NewCancelOrderHandler needs the unit of work, the orders, the money lock, the order money, the terms and a clock")
	}
	return CancelOrderHandler{uow: uow, orders: orders, money: money, onOrder: onOrder, clock: newBusinessClock(terms, now)}
}

// Handle cancels the order. Refusals, the first met answering (a refusal writes nothing):
//
//  1. the input alone, before any read or lock: the reason ([order.CheckCancellationReason], order.ErrInvalid), then
//     the money fields ([checkMoneyInput]: errors.money invalid, errors.refund
//     not_allowed or required, [ErrRefundNotPermitted], errors["refund.method"] invalid, errors["refund.refunded_on"]
//     required or date_in_future, errors["refund.reference"] too_long or invalid_characters);
//  2. from an unlocked read, before any lock: a refund reference another payment has already
//     ([checkRefundReference]: payment.ErrAlreadyExistsForExternalReference, 409 payment_duplicate_reference);
//  3. under O: order.ErrNotFound, the order's own refusal ([order.Order.CheckCancel]: order.ErrDispatchInProgress,
//     order.ErrInvalidTransition); a cancelled order is a no-op;
//  4. under O then P ([checkCancelMoney]): a cheque for the order in hand or deposited (*order.ChequesInHandError, 409
//     order_has_cheques_in_hand), an invoice whose receivable has not opened (receivable.ErrOpening, 409
//     receivable_opening), the money choice against the money the cancel frees (errors.money required), a refund dated
//     before that money came in (errors["refund.refunded_on"] before_money);
//  5. the cancel's own input again ([order.Order.Cancel]).
func (h CancelOrderHandler) Handle(ctx context.Context, cmd CancelOrderCommand) error {
	if cmd.TenantID == "" {
		return errors.New("orders cancel_order: tenant id required")
	}
	today, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("orders cancel_order: %w", err)
	}
	if _, err := order.CheckCancellationReason(cmd.Reason); err != nil {
		return fmt.Errorf("orders cancel_order: %w", err)
	}
	if err := checkMoneyInput(cmd.Money, cmd.Refund, cmd.CanRefund, today); err != nil {
		return err
	}
	if cmd.Money == order.MoneyRefund && cmd.Refund == nil {
		return &FieldError{Field: "refund", Reason: "required", Err: order.ErrRefundRequired}
	}
	if err := checkRefundReference(ctx, h.onOrder, cmd.TenantID, cmd.Refund); err != nil {
		return err
	}
	refund := cmd.Refund
	if refund != nil {
		refund = &order.RefundInstruction{Method: refund.Method, Reference: strings.TrimSpace(refund.Reference),
			RefundedOn: fieldcheck.CalendarDate(refund.RefundedOn)}
	}
	now := h.clock.now().UTC()
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			if o.State() == order.StateCancelled {
				return false, nil // cancelled already: a cancel again changes nothing
			}
			if err := o.CheckCancel(); err != nil {
				return false, fmt.Errorf("orders cancel_order: %w", err)
			}
			if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
				return false, fmt.Errorf("orders cancel_order: lock the customer's money: %w", err)
			}
			if _, err := checkCancelMoney(ctx, h.onOrder, cmd.TenantID, o.ID().String(), "", cmd.Money, refund, offset); err != nil {
				return false, err
			}
			if err := o.Cancel(cmd.Reason, cmd.Money, refund, cmd.CancelledByMembership, cmd.OperatorPersonID, now); err != nil {
				return false, fmt.Errorf("orders cancel_order: %w", err)
			}
			return true, nil
		})
	})
}
