package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// ----- CreateQuotation ------------------------------------------------------

// CreateQuotationLineItem is the app-level input for one quotation line.
type CreateQuotationLineItem struct {
	ProductID     string
	SKU           string
	Description   string
	Quantity      int32
	UnitMrpPaise  int64
	UnitSalePaise int64
	GstRateBps    int32
}

// CreateQuotationCommand drives a fresh draft quotation (revision 1).
type CreateQuotationCommand struct {
	TenantID              tenant.ID
	CustomerLeadID        string
	Items                 []CreateQuotationLineItem
	Note                  string
	CreatedByMembershipID membership.ID
	// CreditTermsDays asks for credit terms for the order (nil = the customer's standard terms). Longer
	// than the customer's standard needs CanManageCredit (orders.credit.manage), so the rep learns it
	// where they typed it; the confirm checks again, against the confirmer (RCV-I11).
	CreditTermsDays *int
	CanManageCredit bool
}

// CreateQuotationHandler creates the draft.
type CreateQuotationHandler struct {
	uow        pg.UnitOfWork
	quotations quotation.Repository
	numbers    documentnumber.Allocator
	standard   StandardTermsReader
	now        func() time.Time
	newID      func() quotation.ID
}

// NewCreateQuotationHandler wires the handler. The quotation's human number is allocated inside the
// transaction that stores it, so a create that fails gives its number back (LB-8).
func NewCreateQuotationHandler(uow pg.UnitOfWork, quotations quotation.Repository, numbers documentnumber.Allocator, standard StandardTermsReader, now func() time.Time, newID func() quotation.ID) CreateQuotationHandler {
	if uow == nil || quotations == nil || numbers == nil || newID == nil || standard == nil {
		panic("command: NewCreateQuotationHandler uow, quotations, numbers, standard terms and newID required")
	}
	if now == nil {
		now = time.Now
	}
	return CreateQuotationHandler{uow: uow, quotations: quotations, numbers: numbers, standard: standard, now: now, newID: newID}
}

// Handle creates + persists the quotation, returning its new ID. The number is allocated and the
// quotation stored in one transaction: a draft the domain refuses rolls its number back.
func (h CreateQuotationHandler) Handle(ctx context.Context, cmd CreateQuotationCommand) (quotation.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders create_quotation: tenant id required")
	}
	id := h.newID()
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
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
			InitialItems:          toDomainLineItems(cmd.Items),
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
	TenantID            tenant.ID
	QuotationID         quotation.ID
	Items               []CreateQuotationLineItem
	Note                string
	RevisedByMembership membership.ID
	// CreditTermsDays is the credit terms the revision asks for: a revision is whole, like its items, so
	// nil goes back to the customer's standard terms. Longer than the standard needs CanManageCredit.
	CreditTermsDays *int
	CanManageCredit bool
}

// ReviseQuotationHandler runs the revise transition.
type ReviseQuotationHandler struct {
	quotations quotation.Repository
	standard   StandardTermsReader
	now        func() time.Time
}

// NewReviseQuotationHandler wires the handler.
func NewReviseQuotationHandler(quotations quotation.Repository, standard StandardTermsReader, now func() time.Time) ReviseQuotationHandler {
	if standard == nil {
		panic("command: NewReviseQuotationHandler needs the standard terms")
	}
	if now == nil {
		now = time.Now
	}
	return ReviseQuotationHandler{quotations: quotations, standard: standard, now: now}
}

// Handle appends the revision via the UpdateFn; [ErrTermsNeedManage] for terms beyond the customer's
// standard from a caller without orders.credit.manage.
func (h ReviseQuotationHandler) Handle(ctx context.Context, cmd ReviseQuotationCommand) error {
	return h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
		if err := checkAskedTerms(ctx, h.standard, cmd.TenantID, string(q.CustomerLeadID()), cmd.CreditTermsDays, cmd.CanManageCredit); err != nil {
			return false, fmt.Errorf("orders revise_quotation: %w", err)
		}
		if err := q.Revise(quotation.ReviseInput{
			Items:               toDomainLineItems(cmd.Items),
			Note:                cmd.Note,
			RevisedByMembership: cmd.RevisedByMembership,
			Now:                 h.now().UTC(),
			CreditTermsDays:     cmd.CreditTermsDays,
		}); err != nil {
			return false, fmt.Errorf("orders revise_quotation: %w", err)
		}
		return true, nil
	})
}

// ----- RejectQuotation ------------------------------------------------------

// RejectQuotationCommand drives the terminal-reject transition.
type RejectQuotationCommand struct {
	TenantID             tenant.ID
	QuotationID          quotation.ID
	Reason               string
	RejectedByMembership membership.ID
}

// RejectQuotationHandler runs the reject transition.
type RejectQuotationHandler struct {
	quotations quotation.Repository
	now        func() time.Time
}

// NewRejectQuotationHandler wires the handler.
func NewRejectQuotationHandler(quotations quotation.Repository, now func() time.Time) RejectQuotationHandler {
	if now == nil {
		now = time.Now
	}
	return RejectQuotationHandler{quotations: quotations, now: now}
}

// Handle runs the reject via the UpdateFn.
func (h RejectQuotationHandler) Handle(ctx context.Context, cmd RejectQuotationCommand) error {
	return h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
		if err := q.Reject(cmd.RejectedByMembership, cmd.Reason, h.now().UTC()); err != nil {
			return false, fmt.Errorf("orders reject_quotation: %w", err)
		}
		return true, nil
	})
}

// ----- ApproveQuotation (+ create Order) ------------------------------------

// ApproveQuotationCommand approves the quotation AND seeds the Order from the
// frozen revision — one atomic UoW tx (the Order exists iff the Quotation is
// approved, BRD §6.4).
type ApproveQuotationCommand struct {
	TenantID             tenant.ID
	QuotationID          quotation.ID
	ApprovedByMembership membership.ID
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
	numbers    documentnumber.Allocator
	now        func() time.Time
	newOrderID func() order.ID
}

// NewApproveQuotationHandler wires the handler. The order's human number is allocated in the same
// transaction that approves the quotation and stores the order (LB-8).
func NewApproveQuotationHandler(
	uow pg.UnitOfWork, quotations quotation.Repository, orders order.Repository, numbers documentnumber.Allocator,
	now func() time.Time, newOrderID func() order.ID,
) ApproveQuotationHandler {
	if uow == nil || quotations == nil || orders == nil || numbers == nil || newOrderID == nil {
		panic("command: NewApproveQuotationHandler uow, quotations, orders, numbers and newOrderID required")
	}
	if now == nil {
		now = time.Now
	}
	return ApproveQuotationHandler{uow: uow, quotations: quotations, orders: orders, numbers: numbers, now: now, newOrderID: newOrderID}
}

// Handle approves the quotation + creates the Order atomically.
func (h ApproveQuotationHandler) Handle(ctx context.Context, cmd ApproveQuotationCommand) (ApproveQuotationResult, error) {
	if cmd.TenantID == "" {
		return ApproveQuotationResult{}, errors.New("orders approve_quotation: tenant id required")
	}
	var result ApproveQuotationResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var (
			items  []quotation.LineItem
			leadID quotation.CustomerLeadID
		)
		if err := h.quotations.UpdateByID(ctx, cmd.TenantID, cmd.QuotationID, func(q *quotation.Quotation) (bool, error) {
			if err := q.Approve(cmd.ApprovedByMembership, h.now().UTC()); err != nil {
				return false, fmt.Errorf("approve: %w", err)
			}
			items = q.CurrentRevision().Items
			leadID = q.CustomerLeadID()
			return true, nil
		}); err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindSalesOrder)
		if err != nil {
			return fmt.Errorf("allocate number: %w", err)
		}
		o, err := order.New(order.NewInput{
			NumberSeq:             seq,
			ID:                    h.newOrderID(),
			TenantID:              cmd.TenantID,
			ApprovedQuotationID:   cmd.QuotationID,
			CustomerLeadID:        leadID,
			ConfirmedItems:        items,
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

// toDomainLineItems maps app line-item inputs to domain LineItems.
func toDomainLineItems(in []CreateQuotationLineItem) []quotation.LineItem {
	out := make([]quotation.LineItem, len(in))
	for i, li := range in {
		out[i] = quotation.LineItem{
			ProductID: li.ProductID, SKU: li.SKU, Description: li.Description,
			Quantity: li.Quantity, UnitMrpPaise: li.UnitMrpPaise,
			UnitSalePaise: li.UnitSalePaise, GstRateBps: li.GstRateBps,
		}
	}
	return out
}
