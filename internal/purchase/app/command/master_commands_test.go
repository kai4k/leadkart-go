package command_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

const gstinKA = "29AAACP1234C1Z5"

func TestCreateSupplierHandler_OneLiveGSTINPerCompany(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	first := w.manufacturer(gstinKA)
	require.NotEmpty(t, first)

	h := command.NewCreateSupplierHandler(w.suppliers, clock, func() supplier.ID { return supplier.ID(newID()) })
	dup := command.CreateSupplierCommand{TenantID: w.tenantID, Actor: w.actor, Details: supplier.Details{
		Name: "Another", Kind: supplier.KindManufacturer, GSTIN: gstinKA, DrugLicence: "KA-W-22B-99999", MfgLicence: "M2"}}
	_, err := h.Handle(t.Context(), dup)
	require.ErrorIs(t, err, supplier.ErrGSTINTaken)

	// once the first is switched off the GSTIN is free for a live supplier again
	ch := command.NewChangeSupplierHandler(w.suppliers, clock)
	_, err = ch.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: first, Change: command.SupplierDeactivate})
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), dup)
	require.NoError(t, err)

	// another company is not affected by this company's GSTINs
	other := newWorld(t)
	other.manufacturer(gstinKA)

	_, err = h.Handle(t.Context(), command.CreateSupplierCommand{Actor: w.actor, Details: dup.Details})
	require.Error(t, err, "a command without a company is refused")
}

func TestChangeSupplierHandler_UpdateAndSwitch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.manufacturer(gstinKA)
	h := command.NewChangeSupplierHandler(w.suppliers, clock)

	d := w.suppliers.Suppliers[id].Details()
	d.Phone = "9811111111"
	_, err := h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: id, Change: command.SupplierUpdate, Details: d})
	require.NoError(t, err)
	require.Equal(t, "9811111111", w.suppliers.Suppliers[id].Details().Phone)

	_, err = h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: id, Change: command.SupplierReactivate})
	require.ErrorIs(t, err, supplier.ErrAlreadyActive)
	_, err = h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: id, Change: "explode"})
	require.Error(t, err)
	_, err = h.Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: supplier.ID(newID()), Change: command.SupplierDeactivate})
	require.ErrorIs(t, err, supplier.ErrNotFound)
}

func TestCreateMaterialHandler_NameIsUniquePerCompany(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.carton(0)
	h := command.NewCreateMaterialHandler(w.materials, clock, func() material.ID { return material.ID(newID()) })
	_, err := h.Handle(t.Context(), command.CreateMaterialCommand{TenantID: w.tenantID, Actor: w.actor, Details: material.Details{Name: " carton 10X10 ", Unit: "nos"}})
	require.ErrorIs(t, err, material.ErrNameTaken)
}

func TestChangeMaterialHandler_AdjustAndSwitch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id := w.carton(100)
	require.EqualValues(t, 100, w.materials.Materials[id].OnHand())
	require.Len(t, w.materials.Ledger[id], 1)

	h := command.NewChangeMaterialHandler(w.uow, fakeMaterialLock{}, w.materials, clock, newID)
	_, err := h.Handle(t.Context(), command.ChangeMaterialCommand{TenantID: w.tenantID, Actor: w.actor, MaterialID: id, Change: command.MaterialAdjust, Delta: -150})
	require.ErrorIs(t, err, material.ErrInsufficientStock)
	require.EqualValues(t, 100, w.materials.Materials[id].OnHand())
	require.Len(t, w.materials.Ledger[id], 1, "a refused count writes no ledger row")

	_, err = h.Handle(t.Context(), command.ChangeMaterialCommand{TenantID: w.tenantID, Actor: w.actor, MaterialID: id, Change: command.MaterialDeactivate})
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), command.ChangeMaterialCommand{TenantID: w.tenantID, Actor: w.actor, MaterialID: id, Change: command.MaterialAdjust, Delta: 1})
	require.ErrorIs(t, err, material.ErrInactive)
}

func (w *world) orderHandlers() (command.CreatePurchaseOrderHandler, command.ChangePurchaseOrderHandler) {
	create := command.NewCreatePurchaseOrderHandler(w.uow, w.orders, w.suppliers, w.products, w.materials, w.nums, clock,
		func() purchaseorder.ID { return purchaseorder.ID(newID()) })
	change := command.NewChangePurchaseOrderHandler(w.uow, w.orders, w.suppliers, w.products, w.materials, clock)
	return create, change
}

func TestCreatePurchaseOrderHandler_StampsLinesFromTheMasters(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	carton := w.carton(0)
	create, _ := w.orderHandlers()

	out, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{
		SupplierID: sup.String(), Lines: []command.POLine{
			{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 100, FreeQty: 10, RatePaise: 5000},
			{Kind: purchaseorder.LineMaterial, ItemID: carton.String(), OrderedQty: 500, RatePaise: 200},
		}}})
	require.NoError(t, err)
	require.Equal(t, "PO-0001", out.Number)
	po := w.orders.Orders[out.OrderID]
	require.Equal(t, purchaseorder.StateDraft, po.State())
	l1, _ := po.Line(1)
	require.Equal(t, "Paracetamol 500", l1.Description)
	require.Equal(t, 500, l1.GSTRateBps)
	require.Equal(t, "3004", l1.HSN)
	l2, _ := po.Line(2)
	require.Equal(t, "Carton 10x10", l2.Description)
	require.Equal(t, 1800, l2.GSTRateBps)

	// the numbers run on
	out2, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{
		SupplierID: sup.String(), Lines: []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 1, RatePaise: 1}}}})
	require.NoError(t, err)
	require.Equal(t, "PO-0002", out2.Number)
}

func TestCreatePurchaseOrderHandler_Refusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	create, change := w.orderHandlers()
	line := []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 1, RatePaise: 1}}
	cmd := func(supplierID string, lines []command.POLine) command.CreatePurchaseOrderCommand {
		return command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{SupplierID: supplierID, Lines: lines}}
	}

	_, err := create.Handle(t.Context(), cmd(newID(), line))
	require.ErrorIs(t, err, supplier.ErrNotFound)
	_, err = create.Handle(t.Context(), cmd(sup.String(), []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: newID(), OrderedQty: 1, RatePaise: 1}}))
	require.ErrorIs(t, err, command.ErrProductNotFound)
	_, err = create.Handle(t.Context(), cmd(sup.String(), nil))
	require.ErrorIs(t, err, purchaseorder.ErrInvalid)

	w.products.products[w.productID] = command.ItemFacts{Name: "Old", Active: false}
	_, err = create.Handle(t.Context(), cmd(sup.String(), line))
	require.ErrorIs(t, err, command.ErrProductInactive)
	// H2: a product imported without a GST rate is refused here, in the app layer, never taxed at 0%;
	// a missing HSN alone does not stop it
	w.products.products[w.productID] = command.ItemFacts{Name: "NEMOCIN 500 INJ", Active: true}
	_, err = create.Handle(t.Context(), cmd(sup.String(), line))
	gap, isGap := errors.AsType[*completeness.MissingError](err)
	require.True(t, isGap, "%v", err)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindProduct, RecordID: w.productID, RecordName: "NEMOCIN 500 INJ",
		Field: "gst_rate", Action: completeness.ActionPurchasing}, *gap)
	w.products.products[w.productID] = command.ItemFacts{Name: "Paracetamol 500", HSN: "3004", GSTRateBps: 500, GSTRateSet: true, Active: true}

	ok, err := create.Handle(t.Context(), cmd(sup.String(), line))
	require.NoError(t, err)
	chg := command.ChangeSupplierCommand{TenantID: w.tenantID, SupplierID: sup, Change: command.SupplierDeactivate}
	_, err = command.NewChangeSupplierHandler(w.suppliers, clock).Handle(t.Context(), chg)
	require.NoError(t, err)
	_, err = change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: ok.OrderID, Change: command.POPlace})
	require.ErrorIs(t, err, command.ErrSupplierInactive, "a supplier switched off since the draft stops the order being placed")
}

func TestChangePurchaseOrderHandler_Lifecycle(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	create, change := w.orderHandlers()
	out, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{
		SupplierID: sup.String(), Lines: []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 10, RatePaise: 100}}}})
	require.NoError(t, err)
	do := func(c command.POChange, reason string) error {
		_, e := change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: out.OrderID, Change: c, Reason: reason})
		return e
	}

	require.NoError(t, do(command.POPlace, ""))
	require.Equal(t, purchaseorder.StatePlaced, w.orders.Orders[out.OrderID].State())
	require.ErrorIs(t, do(command.POPlace, ""), purchaseorder.ErrInvalidTransition)
	require.ErrorIs(t, do(command.POCancel, " "), purchaseorder.ErrInvalid, "a reason is required")
	require.NoError(t, do(command.POCancel, "ordered twice"))
	require.Equal(t, purchaseorder.StateCancelled, w.orders.Orders[out.OrderID].State())
	require.Error(t, do("explode", ""), "an unknown change is refused")

	// an edit replaces the draft whole
	d2, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{
		SupplierID: sup.String(), Lines: []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 10, RatePaise: 100}}}})
	require.NoError(t, err)
	_, err = change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: d2.OrderID, Change: command.POEdit, Edit: command.POHeader{
		SupplierID: sup.String(), Notes: "rush", Lines: []command.POLine{{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 20, RatePaise: 90}}}})
	require.NoError(t, err)
	require.Equal(t, "rush", w.orders.Orders[d2.OrderID].Notes())
	l, _ := w.orders.Orders[d2.OrderID].Line(1)
	require.EqualValues(t, 20, l.OrderedQty)
}

// A packing or other supplier delivers no medicine, so it is not ordered one either: the same 422 on the
// line as the goods receipt (controller ruling, fix round 3), at create, edit and place. A licence gap
// does not stop an order, only receiving the goods.
func TestPurchaseOrder_AMedicineOnlyFromAKindThatSuppliesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	create, change := w.orderHandlers()
	carton := w.carton(0)
	packing := w.packingMaker("29").String()
	lines := []command.POLine{
		{Kind: purchaseorder.LineMaterial, ItemID: carton.String(), OrderedQty: 5, RatePaise: 200},
		{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 1, RatePaise: 1},
	}
	refused := command.LineError{Index: 1, Field: "item_id", Code: command.CodeSupplierKindCannotSupplyMedicine}

	_, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor,
		POHeader: command.POHeader{SupplierID: packing, Lines: lines}})
	lineErr, ok := errors.AsType[*command.LineError](err)
	require.True(t, ok, "create: got %v", err)
	require.Equal(t, refused, *lineErr)

	// a trader imported without its drug licence is still ordered a medicine (the gap blocks receiving)
	trader := w.importedTrader("").String()
	draft, err := create.Handle(t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor,
		POHeader: command.POHeader{SupplierID: trader, Lines: lines}})
	require.NoError(t, err)

	_, err = change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: draft.OrderID, Change: command.POEdit,
		Edit: command.POHeader{SupplierID: packing, Lines: lines}})
	lineErr, ok = errors.AsType[*command.LineError](err)
	require.True(t, ok, "edit: got %v", err)
	require.Equal(t, refused, *lineErr)

	// the trader turns out to be a packing supplier before the order is placed
	d := w.suppliers.Suppliers[supplier.ID(trader)].Details()
	d.Kind = supplier.KindPacking
	_, err = command.NewChangeSupplierHandler(w.suppliers, clock).Handle(t.Context(), command.ChangeSupplierCommand{TenantID: w.tenantID,
		SupplierID: supplier.ID(trader), Change: command.SupplierUpdate, Details: d})
	require.NoError(t, err)
	_, err = change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: draft.OrderID, Change: command.POPlace})
	lineErr, ok = errors.AsType[*command.LineError](err)
	require.True(t, ok, "place: got %v", err)
	require.Equal(t, refused, *lineErr)
	require.Equal(t, purchaseorder.StateDraft, w.orders.Orders[draft.OrderID].State())
}
