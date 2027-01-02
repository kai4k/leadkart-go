package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ----- Pricing --------------------------------------------------------------

// CatalogReader reads the company's product master: what each product sells for, its MRP and GST
// rate. Every price on a quotation line comes from here, never from the caller. Orders owns the
// question; the composition root binds it to an Inventory read, because modules never import each
// other. A product the company does not have is absent from the answer.
type CatalogReader interface {
	CatalogPrices(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]quotation.CatalogPrice, error)
}

// PolicyReader reads Orders' replica of the company commerce policy (ADR 0070) through the
// transaction on ctx, if any.
type PolicyReader interface {
	ReadPolicy(ctx context.Context, tenantID tenancy.ID) (commercepolicy.Versioned, error)
}

// QuotationLine is the caller's say on one line: which product, how many, and the discount off its
// list rate, or a typed sale rate (RatePaise) where the company allows one and the caller may type
// it. The MRP, GST rate and list rate come from the product master.
type QuotationLine struct {
	ProductID   string
	Quantity    int32
	DiscountBps int32
	RatePaise   int64
	// SchemeID is the free-quantity scheme picked for the line, "" when none.
	SchemeID string
}

// SupplyStatesReader answers the two parties a sale is taxed between (PUR-I26), as recorded now: the
// company (its GSTIN's state, whether its address names a state) and the customer lead (its recorded
// state as a GST state code). Orders owns the question; the composition root binds it to Identity's
// company record and CRM's lead.
type SupplyStatesReader interface {
	// Seller is asked before a transaction opens: Identity answers on a connection of its own.
	Seller(ctx context.Context, tenantID tenancy.ID) (quotation.Seller, error)
	// Buyer joins the transaction in ctx when there is one. A lead the company does not have answers
	// a buyer with no state.
	Buyer(ctx context.Context, tenantID tenancy.ID, leadID string) (quotation.Buyer, error)
}

// salesTax is the GST rule the sales documents are given: common/gsttax, the one rule of the buy and
// the sell side (Orders' domain takes it by injection, PUR-I26).
var salesTax quotation.TaxRule = gsttax.Sales{} //nolint:gochecknoglobals // a stateless rule value, never written

// pricedRevision is a revision's priced lines and the basis they are taxed on.
type pricedRevision struct {
	items []quotation.LineItem
	basis quotation.TaxBasis
}

// priceRevision prices the lines ([priceLines]), adds their schemes' free units ([applySchemes]) and reads the revision's tax basis: the company's
// and the customer's state now, and the company's round-off rule (invoice.round_off).
func priceRevision(
	ctx context.Context, prices CatalogReader, policy PolicyReader, states SupplyStatesReader, schemes SchemeReader, lists PriceListReader,
	tenantID tenancy.ID, leadID string, lines []QuotationLine, mayOverrideRate bool, now time.Time,
) (pricedRevision, error) {
	items, p, err := priceLines(ctx, prices, policy, lists, tenantID, leadID, lines, mayOverrideRate, now)
	if err != nil {
		return pricedRevision{}, err
	}
	if err := applySchemes(ctx, schemes, p, tenantID, leadID, lines, items, now); err != nil {
		return pricedRevision{}, err
	}
	seller, err := states.Seller(ctx, tenantID)
	if err != nil {
		return pricedRevision{}, fmt.Errorf("read the company: %w", err)
	}
	buyer, err := states.Buyer(ctx, tenantID, leadID)
	if err != nil {
		return pricedRevision{}, fmt.Errorf("read the customer: %w", err)
	}
	// policy-reads: invoice.round_off
	basis, err := quotation.QuoteBasis(seller, buyer, p.Policy.Invoice.RoundOff == commercepolicy.RoundOffNearestRupee)
	if err != nil {
		return pricedRevision{}, err
	}
	// every line must be one the tax rule takes (a rate above the highest slab is refused here, 422)
	if _, err := quotation.ComputeTotals(items, basis, salesTax); err != nil {
		return pricedRevision{}, err
	}
	return pricedRevision{items: items, basis: basis}, nil
}

// priceLines prices the caller's lines from the product master (one read) and applies the
// company's rules that bind everyone before any approval: a typed rate only where
// pricing.rate_override allows it and the caller may type one (mayOverrideRate), the discount
// switch and the cap. It returns the policy it read.
func priceLines(
	ctx context.Context, prices CatalogReader, policy PolicyReader, lists PriceListReader, tenantID tenancy.ID, leadID string,
	lines []QuotationLine, mayOverrideRate bool, now time.Time,
) ([]quotation.LineItem, commercepolicy.Versioned, error) {
	var none commercepolicy.Versioned
	if len(lines) > quotation.MaxLineItems {
		return nil, none, fmt.Errorf("%w: at most %d lines (got %d)", quotation.ErrInvalid, quotation.MaxLineItems, len(lines))
	}
	reqs := make([]quotation.LineRequest, len(lines))
	ids := make([]string, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for i, l := range lines {
		reqs[i] = quotation.LineRequest{ProductID: l.ProductID, Quantity: l.Quantity, DiscountBps: l.DiscountBps, RatePaise: l.RatePaise}
		if l.ProductID != "" && !seen[l.ProductID] {
			seen[l.ProductID] = true
			ids = append(ids, l.ProductID)
		}
	}
	p, err := policy.ReadPolicy(ctx, tenantID)
	if err != nil {
		return nil, none, fmt.Errorf("read policy: %w", err)
	}
	// policy-reads: pricing.rate_override
	if err := quotation.CheckRateOverride(reqs, p.Policy.Pricing.RateOverride, mayOverrideRate); err != nil {
		return nil, none, err
	}
	catalogue := map[string]quotation.CatalogPrice{}
	if len(ids) > 0 {
		if catalogue, err = prices.CatalogPrices(ctx, tenantID, ids); err != nil {
			return nil, none, fmt.Errorf("read product prices: %w", err)
		}
	}
	if err := applyPriceLists(ctx, lists, p, tenantID, leadID, ids, catalogue, now); err != nil {
		return nil, none, err
	}
	items, err := quotation.PriceLines(reqs, catalogue)
	if err != nil {
		return nil, none, err
	}
	// policy-reads: pricing.discount_enabled pricing.discount_max_bps
	if err := quotation.CheckDiscountPolicy(items, p.Policy.Pricing.DiscountEnabled, p.Policy.Pricing.DiscountMaxBps); err != nil {
		return nil, none, err
	}
	return items, p, nil
}

// ----- CreateQuotation ------------------------------------------------------

// CreateQuotationCommand drives a fresh draft quotation (revision 1).
type CreateQuotationCommand struct {
	TenantID              tenancy.ID
	CustomerLeadID        string
	Items                 []QuotationLine
	Note                  string
	CreatedByMembershipID memberid.ID
	// MayOverrideRate is whether the caller holds orders.quotations.override_rate (a typed rate).
	MayOverrideRate bool
	// CreditTermsDays asks for credit terms for the order (nil = the customer's standard terms). Longer
	// than the customer's standard needs CanManageCredit (orders.credit.manage), so the rep learns it
	// where they typed it; the confirm checks again, against the confirmer (RCV-I11).
	CreditTermsDays *int
	CanManageCredit bool
}

// CreateQuotationHandler creates the draft.
type CreateQuotationHandler struct {
	schemes    SchemeReader
	uow        pg.UnitOfWork
	quotations quotation.Repository
	numbers    documentnumber.Allocator
	prices     CatalogReader
	policy     PolicyReader
	states     SupplyStatesReader
	standard   StandardTermsReader
	now        func() time.Time
	newID      func() quotation.ID
	standing   CustomerStandingReader
	priceLists PriceListReader
}

// NewCreateQuotationHandler wires the handler. The quotation's human number is allocated inside the
// transaction that stores it, so a create that fails gives its number back (LB-8). The lines are
// priced from the product master (prices) under the company's discount rules (policy) and taxed
// between the company's and the customer's state (states); the credit terms asked are judged
// against the customer's standard terms (standard).
func NewCreateQuotationHandler(
	uow pg.UnitOfWork, quotations quotation.Repository, numbers documentnumber.Allocator, prices CatalogReader,
	policy PolicyReader, states SupplyStatesReader, standard StandardTermsReader, now func() time.Time, newID func() quotation.ID,
) CreateQuotationHandler {
	if uow == nil || quotations == nil || numbers == nil || prices == nil || policy == nil || states == nil || standard == nil || newID == nil {
		panic("command: NewCreateQuotationHandler uow, quotations, numbers, prices, policy, supply states, standard terms and newID required")
	}
	if now == nil {
		panic("NewCreateQuotationHandler requires a clock")
	}
	return CreateQuotationHandler{
		uow: uow, quotations: quotations, numbers: numbers, prices: prices, policy: policy, states: states, standard: standard,
		now: now, newID: newID,
	}
}

// WithStanding makes the handler refuse a customer whose conversion is undone or being undone.
func (h CreateQuotationHandler) WithStanding(s CustomerStandingReader) CreateQuotationHandler {
	h.standing = s
	return h
}

// refuseClosed takes the customer's money lock, which a close also takes, and refuses a closed customer.
func (h CreateQuotationHandler) refuseClosed(ctx context.Context, tenantID tenancy.ID, leadID string) error {
	if h.standing == nil {
		return nil
	}
	if err := h.standing.LockMoney(ctx, tenantID, leadID); err != nil {
		return fmt.Errorf("lock customer: %w", err)
	}
	closed, err := h.standing.IsClosed(ctx, tenantID, leadID)
	if err != nil {
		return err
	}
	if closed {
		return ErrCustomerClosed
	}
	return nil
}

// Handle creates + persists the quotation, returning its new ID. The number is allocated and the
// quotation stored in one transaction: a draft the domain refuses rolls its number back.
func (h CreateQuotationHandler) Handle(ctx context.Context, cmd CreateQuotationCommand) (quotation.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders create_quotation: tenant id required")
	}
	// Priced and its states read before the transaction: the catalogue, the company and the lead are
	// other modules' reads and need no lock here.
	rev, err := priceRevision(ctx, h.prices, h.policy, h.states, h.schemes, h.priceLists, cmd.TenantID, cmd.CustomerLeadID, cmd.Items, cmd.MayOverrideRate, h.now())
	if err != nil {
		return "", fmt.Errorf("orders create_quotation: %w", err)
	}
	id := h.newID()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.refuseClosed(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return err
		}
		if err := checkAskedTerms(ctx, h.standard, cmd.TenantID, cmd.CustomerLeadID, cmd.CreditTermsDays, cmd.CanManageCredit); err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindQuotation)
		if err != nil {
			return fmt.Errorf("allocate number: %w", err)
		}
		q, err := quotation.New(quotation.NewInput{
			ID:                    id,
			TenantID:              cmd.TenantID,
			CustomerLeadID:        quotation.CustomerLeadID(cmd.CustomerLeadID),
			InitialItems:          rev.items,
			TaxBasis:              rev.basis,
			InitialNote:           cmd.Note,
			CreatedByMembershipID: cmd.CreatedByMembershipID,
			Now:                   h.now().UTC(),
			NumberSeq:             seq,
			CreditTermsDays:       cmd.CreditTermsDays,
		})
		if err != nil {
			return err
		}
		return h.quotations.Add(ctx, q)
	})
	if err != nil {
		return "", fmt.Errorf("orders create_quotation: %w", err)
	}
	return id, nil
}

// ----- ReviseQuotation ------------------------------------------------------

// ReviseQuotationCommand appends a new revision.
type ReviseQuotationCommand struct {
	TenantID    tenancy.ID
	QuotationID quotation.ID
	// CustomerLeadID is the quotation's customer, as the caller's scope probe read it (a quotation's
	// customer never changes). The revision is priced and taxed for it before the transaction; the
	// handler checks it against the locked quotation, so a wrong one is refused, never priced (GOR-M11).
	CustomerLeadID      string
	Items               []QuotationLine
	Note                string
	RevisedByMembership memberid.ID
	// MayOverrideRate is whether the caller holds orders.quotations.override_rate (a typed rate).
	MayOverrideRate bool
	// CreditTermsDays is the credit terms the revision asks for: a revision is whole, like its items, so
	// nil goes back to the customer's standard terms. Longer than the standard needs CanManageCredit.
	CreditTermsDays *int
	CanManageCredit bool
}

// ReviseQuotationHandler runs the revise transition.
type ReviseQuotationHandler struct {
	schemes    SchemeReader
	uow        pg.UnitOfWork
	quotations quotation.Repository
	approvals  approval.Repository
	prices     CatalogReader
	policy     PolicyReader
	states     SupplyStatesReader
	standard   StandardTermsReader
	now        func() time.Time
	priceLists PriceListReader
}

// NewReviseQuotationHandler wires the handler. A discount approval is tied to one revision, so a
// revision supersedes the quotation's open approval requests in the same transaction. Each revision
// is taxed on the states as they are when it is made (states). The credit terms asked are judged
// against the customer's standard terms (standard).
func NewReviseQuotationHandler(
	uow pg.UnitOfWork, quotations quotation.Repository, approvals approval.Repository, prices CatalogReader,
	policy PolicyReader, states SupplyStatesReader, standard StandardTermsReader, now func() time.Time,
) ReviseQuotationHandler {
	if uow == nil || quotations == nil || approvals == nil || prices == nil || policy == nil || states == nil || standard == nil {
		panic("command: NewReviseQuotationHandler uow, quotations, approvals, prices, policy, supply states and standard terms required")
	}
	if now == nil {
		panic("NewReviseQuotationHandler requires a clock")
	}
	return ReviseQuotationHandler{uow: uow, quotations: quotations, approvals: approvals, prices: prices, policy: policy, states: states, standard: standard, now: now}
}

// Handle prices the lines from the product master, appends the revision and supersedes the open
// approval requests, in one transaction; [ErrTermsNeedManage] for terms beyond the customer's
// standard from a caller without orders.credit.manage.
func (h ReviseQuotationHandler) Handle(ctx context.Context, cmd ReviseQuotationCommand) error {
	if cmd.CustomerLeadID == "" {
		return errors.New("orders revise_quotation: the quotation's customer lead id is required")
	}
	// The customer never changes on a quotation, so the revision is priced and its states read before
	// the transaction (other modules' reads, on connections of their own), for the customer the command
	// names; the locked quotation must name the same one.
	rev, err := priceRevision(ctx, h.prices, h.policy, h.states, h.schemes, h.priceLists, cmd.TenantID, cmd.CustomerLeadID, cmd.Items, cmd.MayOverrideRate, h.now())
	if err != nil {
		return fmt.Errorf("orders revise_quotation: %w", err)
	}
	now := h.now().UTC()
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
			if q.CustomerLeadID().String() != cmd.CustomerLeadID {
				return false, fmt.Errorf("orders revise_quotation: the quotation's customer is %s, not %s", q.CustomerLeadID(), cmd.CustomerLeadID)
			}
			if err := checkAskedTerms(ctx, h.standard, cmd.TenantID, string(q.CustomerLeadID()), cmd.CreditTermsDays, cmd.CanManageCredit); err != nil {
				return false, fmt.Errorf("orders revise_quotation: %w", err)
			}
			if err := q.Revise(quotation.ReviseInput{
				Items:               rev.items,
				TaxBasis:            rev.basis,
				Note:                cmd.Note,
				RevisedByMembership: cmd.RevisedByMembership,
				Now:                 now,
				CreditTermsDays:     cmd.CreditTermsDays,
			}); err != nil {
				return false, fmt.Errorf("orders revise_quotation: %w", err)
			}
			return true, nil
		}); err != nil {
			return err
		}
		return supersedeDiscountRequests(ctx, h.approvals, cmd.TenantID, cmd.QuotationID, now)
	})
}

// supersedeDiscountRequests retires the quotation's pending and approved discount requests: their
// revision is no longer the tip (revise), or the quotation is closed (reject).
func supersedeDiscountRequests(ctx context.Context, approvals approval.Repository, tid tenancy.ID, qid quotation.ID, now time.Time) error {
	return retireDiscountRequests(ctx, approvals, tid, qid, now, false)
}

// supersedePendingDiscountRequests retires the quotation's pending requests when it converts: the
// order is made, so nothing is left to decide. An approved request stays approved: it is the
// authority the conversion used.
func supersedePendingDiscountRequests(ctx context.Context, approvals approval.Repository, tid tenancy.ID, qid quotation.ID, now time.Time) error {
	return retireDiscountRequests(ctx, approvals, tid, qid, now, true)
}

func retireDiscountRequests(ctx context.Context, approvals approval.Repository, tid tenancy.ID, qid quotation.ID, now time.Time, pendingOnly bool) error {
	ids, err := approvals.ListOpenByQuotation(ctx, tid, qid.String())
	if err != nil {
		return fmt.Errorf("open approval requests: %w", err)
	}
	for _, id := range ids {
		if err := approvals.UpdateByID(ctx, tid, id, func(r *approval.Request) (bool, error) {
			if pendingOnly && r.State() != approval.StatePending {
				return false, nil
			}
			return r.Supersede(now), nil
		}); err != nil {
			return fmt.Errorf("supersede approval request: %w", err)
		}
	}
	return nil
}

// ----- RejectQuotation ------------------------------------------------------

// RejectQuotationCommand drives the terminal-reject transition.
type RejectQuotationCommand struct {
	TenantID             tenancy.ID
	QuotationID          quotation.ID
	Reason               string
	RejectedByMembership memberid.ID
}

// RejectQuotationHandler runs the reject transition.
type RejectQuotationHandler struct {
	uow        pg.UnitOfWork
	quotations quotation.Repository
	approvals  approval.Repository
	now        func() time.Time
}

// NewRejectQuotationHandler wires the handler. A rejected quotation's open discount requests are
// superseded in the same transaction: nothing is left to decide.
func NewRejectQuotationHandler(uow pg.UnitOfWork, quotations quotation.Repository, approvals approval.Repository, now func() time.Time) RejectQuotationHandler {
	if uow == nil || quotations == nil || approvals == nil {
		panic("command: NewRejectQuotationHandler uow, quotations and approvals required")
	}
	if now == nil {
		panic("NewRejectQuotationHandler requires a clock")
	}
	return RejectQuotationHandler{uow: uow, quotations: quotations, approvals: approvals, now: now}
}

// Handle runs the reject via the UpdateFn.
func (h RejectQuotationHandler) Handle(ctx context.Context, cmd RejectQuotationCommand) error {
	now := h.now().UTC()
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
			if err := q.Reject(cmd.RejectedByMembership, cmd.Reason, now); err != nil {
				return false, fmt.Errorf("orders reject_quotation: %w", err)
			}
			return true, nil
		}); err != nil {
			return err
		}
		return supersedeDiscountRequests(ctx, h.approvals, cmd.TenantID, cmd.QuotationID, now)
	})
}

// ----- ApproveQuotation (+ create Order) ------------------------------------

// ApproveQuotationCommand approves the quotation AND seeds the Order from the
// frozen revision — one atomic UoW tx (the Order exists iff the Quotation is
// approved, BRD §6.4).
type ApproveQuotationCommand struct {
	TenantID             tenancy.ID
	QuotationID          quotation.ID
	ApprovedByMembership memberid.ID
	// ApproverRank is the converting member's rank (the token's claim; nil = none): their discount
	// limit is their tier's.
	ApproverRank *int
}

// ApproveQuotationResult returns the freshly-created Order's ID.
type ApproveQuotationResult struct {
	OrderID order.ID
}

// ApproveQuotationHandler approves + creates the order in one tx.
type ApproveQuotationHandler struct {
	uow        pg.UnitOfWork
	quotations quotation.Repository
	orders     order.Repository
	approvals  approval.Repository
	numbers    documentnumber.Allocator
	policy     PolicyReader
	now        func() time.Time
	newOrderID func() order.ID
	sellers    SellerResolver
}

// SellerResolver answers which member a customer lead is assigned to: the member who gets the
// sales credit for the lead's orders (sales targets). The composition root binds the same CRM lead
// assignments the query LeadSource reads.
type SellerResolver interface {
	AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (assignee string, found bool, err error)
}

// NewApproveQuotationHandler wires the handler. The order's human number is allocated in the same
// transaction that approves the quotation and stores the order (LB-8). The conversion gate reads
// the company's limits (policy) and the quotation's approval requests (approvals). sellers credits
// each new order to its customer lead's assignee at that moment (an unassigned lead: the creator);
// it is required, so no wiring can silently credit the office clerk who keyed the order.
func NewApproveQuotationHandler(
	uow pg.UnitOfWork, quotations quotation.Repository, orders order.Repository, approvals approval.Repository,
	numbers documentnumber.Allocator, policy PolicyReader, sellers SellerResolver, now func() time.Time,
	newOrderID func() order.ID,
) ApproveQuotationHandler {
	if uow == nil || quotations == nil || orders == nil || approvals == nil || numbers == nil || policy == nil || sellers == nil || newOrderID == nil {
		panic("command: NewApproveQuotationHandler uow, quotations, orders, approvals, numbers, policy, sellers and newOrderID required")
	}
	if now == nil {
		panic("NewApproveQuotationHandler requires a clock")
	}
	return ApproveQuotationHandler{
		uow: uow, quotations: quotations, orders: orders, approvals: approvals, numbers: numbers, policy: policy,
		sellers: sellers, now: now, newOrderID: newOrderID,
	}
}

// mayConvert is the conversion gate: the tip still meets the company's discount rules as they are
// now (the switch and the cap, re-applied: a draft priced before the company lowered the cap or
// turned discounts off converts neither by approval nor by acting), and its discount is within the
// converting member's own limit (a manager converting their rep's quote within the manager's limit
// is approval by acting, attributed to them as the order's creator), or the tip revision has an
// approved request. It runs under the quotation's row lock, so a revise cannot slip in between.
func (h ApproveQuotationHandler) mayConvert(ctx context.Context, cmd ApproveQuotationCommand, q *quotation.Quotation) error {
	tip := q.CurrentRevision()
	most := quotation.MaxDiscountBps(tip.Items)
	if most == 0 {
		return nil
	}
	p, err := h.policy.ReadPolicy(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("read policy: %w", err)
	}
	// policy-reads: pricing.discount_enabled pricing.discount_max_bps
	if err := quotation.CheckDiscountPolicy(tip.Items, p.Policy.Pricing.DiscountEnabled, p.Policy.Pricing.DiscountMaxBps); err != nil {
		return err
	}
	// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager
	if int(most) <= p.Policy.DiscountLimitBps(cmd.ApproverRank) {
		return nil
	}
	approved, err := h.approvals.ExistsApprovedForRevision(ctx, cmd.TenantID, q.ID().String(), tip.Number)
	if err != nil {
		return fmt.Errorf("read approval: %w", err)
	}
	if !approved {
		return quotation.ErrDiscountApprovalRequired
	}
	return nil
}

// Handle approves the quotation + creates the Order atomically.
func (h ApproveQuotationHandler) Handle(ctx context.Context, cmd ApproveQuotationCommand) (ApproveQuotationResult, error) {
	if cmd.TenantID == "" {
		return ApproveQuotationResult{}, errors.New("orders approve_quotation: tenant id required")
	}
	var result ApproveQuotationResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var (
			items     []quotation.LineItem
			basis     quotation.TaxBasis
			leadID    quotation.CustomerLeadID
			converted bool
		)
		if err := h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
			if q.State() == quotation.StateDraft {
				if err := h.mayConvert(ctx, cmd, q); err != nil {
					return false, err
				}
				converted = true
			}
			if err := q.Approve(cmd.ApprovedByMembership, h.now().UTC()); err != nil {
				return false, fmt.Errorf("approve: %w", err)
			}
			// the order copies the tip's lines and the basis they were taxed on, and freezes both
			items, basis = q.CurrentRevision().Items, q.CurrentRevision().TaxBasis
			leadID = q.CustomerLeadID()
			return true, nil
		}); err != nil {
			return err
		}
		// The order is made: a request still pending on the quotation has nothing left to decide
		// (APR-I3). Same transaction, under the quotation lock taken above.
		if converted {
			if err := supersedePendingDiscountRequests(ctx, h.approvals, cmd.TenantID, cmd.QuotationID, h.now().UTC()); err != nil {
				return err
			}
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindSalesOrder)
		if err != nil {
			return fmt.Errorf("allocate number: %w", err)
		}
		assignee, _, err := h.sellers.AssigneeOf(ctx, tenancy.ID(string(cmd.TenantID)), leadID.String())
		if err != nil {
			return fmt.Errorf("resolve seller: %w", err)
		}
		o, err := order.New(order.NewInput{
			SellerMembershipID:    memberid.ID(assignee),
			NumberSeq:             seq,
			ID:                    h.newOrderID(),
			TenantID:              cmd.TenantID,
			ApprovedQuotationID:   cmd.QuotationID,
			CustomerLeadID:        leadID,
			ConfirmedItems:        items,
			TaxBasis:              basis,
			TaxRule:               salesTax,
			CreatedByMembershipID: cmd.ApprovedByMembership,
			Now:                   h.now().UTC(),
		})
		if err != nil {
			return fmt.Errorf("construct order: %w", err)
		}
		if err := h.orders.Add(ctx, o); err != nil {
			return fmt.Errorf("add order: %w", err)
		}
		result.OrderID = o.ID()
		return nil
	})
	if err != nil {
		return ApproveQuotationResult{}, fmt.Errorf("orders approve_quotation: %w", err)
	}
	return result, nil
}
