package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// The read models behind the "get one" queries (design 2026-12-12 M3): a query reads one record by id and
// nothing else, so it asks for that and no write (Add, Update). Each answers the record or its domain's
// ErrNotFound; the composition root binds the aggregate's repository, which has the method.

// SupplierGetter reads one supplier.
type SupplierGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id supplier.ID) (*supplier.Supplier, error)
}

// MaterialGetter reads one packing material.
type MaterialGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id material.ID) (*material.Material, error)
}

// OrderGetter reads one purchase order.
type OrderGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id purchaseorder.ID) (*purchaseorder.PurchaseOrder, error)
}

// ReceiptGetter reads one goods receipt.
type ReceiptGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id goodsreceipt.ID) (*goodsreceipt.GoodsReceipt, error)
}

// BillGetter reads one purchase bill.
type BillGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id bill.ID) (*bill.Bill, error)
}

// MemberNamer answers the display names of the company's memberships; an id it does not have is absent.
type MemberNamer interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error)
}

// ReleaseCounter counts which of a cancelled bill's receipts have already taken its quantities back.
type ReleaseCounter interface {
	ReleasedReceiptCount(ctx context.Context, tenantID tenant.ID, billID bill.ID, receiptIDs []string) (int, error)
}

// PaymentGetter reads one supplier payment.
type PaymentGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id payment.ID) (*payment.Payment, error)
}

// DebitNoteGetter reads one debit note.
type DebitNoteGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id debitnote.ID) (*debitnote.DebitNote, error)
}

// ChallanGetter reads one job-work challan.
type ChallanGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id jobwork.ID) (*jobwork.Challan, error)
}
