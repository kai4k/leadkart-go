package command

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
)

// itemStamper reads the facts a document line stamps from its master: the product catalogue (through
// the port) or the packing-material master (the module's own repository).
type itemStamper struct {
	products  ProductFinder
	materials material.Repository
}

// itemFacts are [ItemFacts] plus the unit a material counts in.
type itemFacts struct {
	ItemFacts
	Unit string
}

func (s itemStamper) facts(ctx context.Context, tenantID tenancy.ID, kind, itemID string) (itemFacts, error) {
	if kind == string(purchaseorder.LineProduct) {
		f, err := s.products.Product(ctx, tenantID, itemID)
		if err != nil {
			return itemFacts{}, err
		}
		return itemFacts{ItemFacts: f}, nil
	}
	m, err := s.materials.GetByID(ctx, tenantID, material.ID(itemID))
	if err != nil {
		return itemFacts{}, err
	}
	d := m.Details()
	return itemFacts{ItemFacts: ItemFacts{Name: d.Name, HSN: d.HSN, GSTRateBps: d.GSTRateBps, GSTRateSet: true, Active: m.IsActive()}, Unit: d.Unit}, nil
}

// activeFacts is [itemStamper.facts] refused when the item is inactive, and when it has no GST rate: a
// purchase line taxes with it, so a product imported without one is the one missing_field problem,
// never a silent 0% input tax (preflight H2). A missing HSN alone does not stop purchasing.
func (s itemStamper) activeFacts(ctx context.Context, tenantID tenancy.ID, kind, itemID string) (itemFacts, error) {
	f, err := s.facts(ctx, tenantID, kind, itemID)
	if err != nil {
		return itemFacts{}, err
	}
	if !f.Active {
		if kind == string(purchaseorder.LineProduct) {
			return itemFacts{}, ErrProductInactive
		}
		return itemFacts{}, material.ErrInactive
	}
	if !f.GSTRateSet {
		return itemFacts{}, &completeness.MissingError{
			Kind: completeness.KindProduct, RecordID: itemID, RecordName: f.Name, Field: fieldGSTRate, Action: completeness.ActionPurchasing,
		}
	}
	return f, nil
}

// POLine is one line a person typed on a purchase order; the handler stamps the rest from the master.
type POLine struct {
	Kind       purchaseorder.LineKind
	ItemID     string
	OrderedQty int64
	FreeQty    int64
	RatePaise  int64
}

// stampPOLines stamps the lines from the masters, refusing a medicine the supplier's kind does not
// supply ([refuseMedicineFrom]).
func stampPOLines(ctx context.Context, st itemStamper, tenantID tenancy.ID, sup *supplier.Supplier, in []POLine) ([]purchaseorder.LineInput, error) {
	out := make([]purchaseorder.LineInput, 0, len(in))
	for i, l := range in {
		if err := refuseMedicineFrom(sup, i, l.Kind == purchaseorder.LineProduct); err != nil {
			return nil, err
		}
		f, err := st.activeFacts(ctx, tenantID, string(l.Kind), l.ItemID)
		if err != nil {
			return nil, err
		}
		// the order's GST is one head at the full rate (common/gsttax.Tax): its place of supply is fixed
		// by the bill. Out-of-range quantities and rates are refused by the order's own bounds.
		tax, terr := gsttax.Tax(boundedProduct(l.OrderedQty, l.RatePaise), f.GSTRateBps)
		if terr != nil {
			tax = 0
		}
		out = append(out, purchaseorder.LineInput{Kind: l.Kind, ItemID: l.ItemID, Description: f.Name, HSN: f.HSN,
			GSTRateBps: f.GSTRateBps, OrderedQty: l.OrderedQty, FreeQty: l.FreeQty, RatePaise: l.RatePaise, TaxPaise: tax})
	}
	return out, nil
}

// boundedProduct is qty × rate when both are inside the document bounds (validate.MaxQty,
// validate.MaxRatePaise), else 0: the aggregate refuses such a line, so its tax is never used, and the
// product never overflows.
func boundedProduct(qty, rate int64) int64 {
	if qty < 0 || rate < 0 || qty > validate.MaxQty || rate > validate.MaxRatePaise {
		return 0
	}
	return qty * rate
}

// requireActiveSupplier loads the supplier and refuses an inactive one.
func requireActiveSupplier(ctx context.Context, suppliers supplier.Repository, tenantID tenancy.ID, id string) (*supplier.Supplier, error) {
	s, err := suppliers.GetByID(ctx, tenantID, supplier.ID(id))
	if err != nil {
		return nil, err
	}
	if !s.IsActive() {
		return nil, ErrSupplierInactive
	}
	return s, nil
}

// ----- create ---------------------------------------------------------------

// POHeader is what a person types on a purchase order besides its lines.
type POHeader struct {
	SupplierID string
	ExpectedOn *time.Time
	Notes      string
	Lines      []POLine
}

// CreatePurchaseOrderCommand is the input of POST /purchase/orders.
type CreatePurchaseOrderCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	POHeader
}

// CreatePurchaseOrderResult carries the new order's id and its number.
type CreatePurchaseOrderResult struct {
	OrderID purchaseorder.ID
	Number  string
}

// CreatePurchaseOrderHandler raises a draft order; the number is taken inside the order's own transaction.
type CreatePurchaseOrderHandler struct {
	uow       pg.TenantUnitOfWork
	orders    purchaseorder.Repository
	suppliers supplier.Repository
	stamper   itemStamper
	numbers   docnumber.Allocator
	now       func() time.Time
	newID     func() purchaseorder.ID
}

// NewCreatePurchaseOrderHandler wires the handler; newID is required, now is required.
func NewCreatePurchaseOrderHandler(uow pg.TenantUnitOfWork, orders purchaseorder.Repository, suppliers supplier.Repository, products ProductFinder, materials material.Repository, numbers docnumber.Allocator, now func() time.Time, newID func() purchaseorder.ID) CreatePurchaseOrderHandler {
	if newID == nil {
		panic("command: NewCreatePurchaseOrderHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return CreatePurchaseOrderHandler{uow: uow, orders: orders, suppliers: suppliers, stamper: itemStamper{products: products, materials: materials},
		numbers: numbers, now: now, newID: newID}
}

// Handle creates the draft. supplier.ErrNotFound / ErrSupplierInactive, a [*LineError] (a medicine from a
// packing or other supplier), ErrProductNotFound /
// ErrProductInactive, material.ErrNotFound / ErrInactive, purchaseorder.ErrInvalid.
func (h CreatePurchaseOrderHandler) Handle(ctx context.Context, cmd CreatePurchaseOrderCommand) (CreatePurchaseOrderResult, error) {
	if err := requireTenant("create purchase order", cmd.TenantID); err != nil {
		return CreatePurchaseOrderResult{}, err
	}
	var out CreatePurchaseOrderResult
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.SupplierID)
		if err != nil {
			return err
		}
		lines, err := stampPOLines(ctx, h.stamper, cmd.TenantID, sup, cmd.Lines)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindPurchaseOrder)
		if err != nil {
			return fmt.Errorf("create purchase order: %w", err)
		}
		po, err := purchaseorder.New(purchaseorder.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor, Now: h.now(),
			Details: purchaseorder.Details{SupplierID: cmd.SupplierID, ExpectedOn: cmd.ExpectedOn, Notes: cmd.Notes, Lines: lines}})
		if err != nil {
			return err
		}
		if err := h.orders.Add(ctx, po); err != nil {
			return err
		}
		out = CreatePurchaseOrderResult{OrderID: po.ID(), Number: docnumber.Format(docnumber.KindPurchaseOrder, seq)}
		return nil
	})
	return out, err
}

// ----- change ---------------------------------------------------------------

// POChange is what a write does to the loaded order.
type POChange string

// The writes on an existing order.
const (
	POEdit       POChange = "edit"
	POPlace      POChange = "place"
	POCancel     POChange = "cancel"
	POShortClose POChange = "short_close"
)

// ChangePurchaseOrderCommand is the input of PATCH /orders/{id} and its place, cancel and short-close routes.
type ChangePurchaseOrderCommand struct {
	TenantID tenancy.ID
	OrderID  purchaseorder.ID
	Change   POChange
	// Edit is the whole new draft for [POEdit].
	Edit POHeader
	// ExpectedVersion is the order's version the [POEdit] draft was typed over.
	ExpectedVersion int64
	// Reason names why for [POCancel] and [POShortClose].
	Reason string
}

// ChangePurchaseOrderResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ChangePurchaseOrderResult struct{}

// ChangePurchaseOrderHandler edits, places, cancels or short-closes an order.
type ChangePurchaseOrderHandler struct {
	uow       pg.TenantUnitOfWork
	orders    purchaseorder.Repository
	suppliers supplier.Repository
	stamper   itemStamper
	seller    SellerReader
	now       func() time.Time
}

// NewChangePurchaseOrderHandler wires the handler; now is required.
func NewChangePurchaseOrderHandler(uow pg.TenantUnitOfWork, orders purchaseorder.Repository, suppliers supplier.Repository, products ProductFinder, materials material.Repository, seller SellerReader, now func() time.Time) ChangePurchaseOrderHandler {
	if now == nil {
		panic("purchase: now is required")
	}
	return ChangePurchaseOrderHandler{uow: uow, orders: orders, suppliers: suppliers, stamper: itemStamper{products: products, materials: materials}, seller: seller, now: now}
}

// Handle applies the change under the order's row lock. A supplier switched off since the draft was
// written stops the order being edited or placed.
func (h ChangePurchaseOrderHandler) Handle(ctx context.Context, cmd ChangePurchaseOrderCommand) (ChangePurchaseOrderResult, error) {
	if err := requireTenant("change purchase order", cmd.TenantID); err != nil {
		return ChangePurchaseOrderResult{}, err
	}
	now := h.now()
	var seller company.Seller
	if cmd.Change == POPlace || cmd.Change == POCancel {
		var err error
		if seller, err = h.seller.Seller(ctx, cmd.TenantID, company.BusinessDay(now)); err != nil {
			return ChangePurchaseOrderResult{}, fmt.Errorf("change purchase order: %w", err)
		}
	}
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(po *purchaseorder.PurchaseOrder) (bool, error) {
			merr := h.apply(ctx, po, cmd, seller, now)
			return merr == nil, merr
		})
	})
	return ChangePurchaseOrderResult{}, err
}

func (h ChangePurchaseOrderHandler) apply(ctx context.Context, po *purchaseorder.PurchaseOrder, cmd ChangePurchaseOrderCommand, seller company.Seller, now time.Time) error {
	switch cmd.Change {
	case POEdit:
		if err := po.ExpectVersion(cmd.ExpectedVersion); err != nil {
			return err
		}
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.Edit.SupplierID)
		if err != nil {
			return err
		}
		lines, err := stampPOLines(ctx, h.stamper, cmd.TenantID, sup, cmd.Edit.Lines)
		if err != nil {
			return err
		}
		return po.Edit(purchaseorder.Details{SupplierID: cmd.Edit.SupplierID, ExpectedOn: cmd.Edit.ExpectedOn, Notes: cmd.Edit.Notes, Lines: lines}, now)
	case POPlace:
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, po.SupplierID())
		if err != nil {
			return err
		}
		// the supplier's kind may have changed since the draft was written
		for i, l := range po.Lines() {
			if err := refuseMedicineFrom(sup, i, l.Kind == purchaseorder.LineProduct); err != nil {
				return err
			}
		}
		return po.Place(company.Parties{Seller: seller, Supplier: supplierParty(sup.Details())}, now)
	case POCancel:
		// an inactive supplier's order is still cancelled
		sup, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(po.SupplierID()))
		if err != nil {
			return err
		}
		return po.Cancel(cmd.Reason, company.Parties{Seller: seller, Supplier: supplierParty(sup.Details())}, now)
	case POShortClose:
		return po.ShortClose(cmd.Reason, now)
	}
	return errors.New("change purchase order: unknown change")
}
