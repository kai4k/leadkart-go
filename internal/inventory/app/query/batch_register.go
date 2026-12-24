package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// The batch register's statuses. All (or none) asks no status.
const (
	RegisterStatusSellable    = "sellable"
	RegisterStatusQuarantined = "quarantined"
	RegisterStatusExpired     = "expired"
	RegisterStatusAll         = "all"
)

// RegisterFilter is what the batch register's walks filter by, resolved: a status that is a range of expiry
// (sellable, expired) and "expiring within N days" are already folded into ExpiryFrom and ExpiryTo.
type RegisterFilter struct {
	ProductID string
	// Status is what is left of the status beyond its expiry bounds: sellable (a batch number is needed),
	// quarantined, or "".
	Status   string
	HasStock bool
	// Maker is the manufacturer's whole name, matched without case; NumberPrefix the start of a batch number.
	Maker, NumberPrefix  string
	ExpiryFrom, ExpiryTo *time.Time
}

// RegisterKey is a batch's place in the register's orders.
type RegisterKey struct {
	ID             string
	ExpiryDate     time.Time // zero without an expiry
	QuantityOnHand int64
	CreatedAt      time.Time
}

// Cursor is the key as the sort's cursor.
func (k RegisterKey) Cursor(sort listquery.Sort) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: k.ID}
	switch sort.Key {
	case "quantity":
		c.Num = &k.QuantityOnHand
	case "received":
		c.SortValue = k.CreatedAt
	default:
		c.SortValue, c.Null = k.ExpiryDate, k.ExpiryDate.IsZero()
	}
	return c
}

// RegisterBatch is one batch of the register with its product's name.
type RegisterBatch struct {
	Batch       *batch.Batch
	ProductName string
}

// BatchRegisterScan is one read of the register: the batches found, and where to resume when the read spent its
// scan budget before the page filled.
type BatchRegisterScan struct {
	Rows   []RegisterBatch
	Resume *pagination.Cursor
}

// BatchRegisterReader reads the company's batches in one of the register's orders, at most limit.
type BatchRegisterReader interface {
	ListRegister(ctx context.Context, tenantID tenancy.ID, f RegisterFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (BatchRegisterScan, error)
	// CountRegister is how many batches match the filter, counted up to limit.
	CountRegister(ctx context.Context, tenantID tenancy.ID, f RegisterFilter, limit int) (int, error)
}

// ListBatchRegisterQuery asks for one page of the company's batches.
type ListBatchRegisterQuery struct {
	TenantID tenancy.ID
	Sort     listquery.Sort
	Cursor   pagination.Cursor
	PageSize int
	// Status is one of the RegisterStatus values or "".
	ProductID, Status    string
	HasStock             bool
	Maker, NumberPrefix  string
	ExpiryFrom, ExpiryTo *time.Time
	ExpiringWithinDays   *int
}

// RegisterBatchView is a batch of the register.
type RegisterBatchView struct {
	BatchView
	ProductName string
}

// ListBatchRegisterHandler answers the batch register.
type ListBatchRegisterHandler struct {
	batches BatchRegisterReader
	policy  PolicyReader
	now     func() time.Time
}

// NewListBatchRegisterHandler wires the handler.
func NewListBatchRegisterHandler(batches BatchRegisterReader, policy PolicyReader, now func() time.Time) ListBatchRegisterHandler {
	requireWindow("NewListBatchRegisterHandler", policy, now)
	return ListBatchRegisterHandler{batches: batches, policy: policy, now: now}
}

// Handle returns the page.
func (h ListBatchRegisterHandler) Handle(ctx context.Context, q ListBatchRegisterQuery) (pagination.Page[RegisterBatchView], error) {
	var none pagination.Page[RegisterBatchView]
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return none, fmt.Errorf("batch register: %w", err)
	}
	size := pagination.ClampPageSize(q.PageSize)
	scan, err := h.batches.ListRegister(ctx, q.TenantID, registerFilter(q, w), q.Sort, q.Cursor, size+1)
	if err != nil {
		return none, fmt.Errorf("batch register: %w", err)
	}
	views := make([]RegisterBatchView, 0, len(scan.Rows))
	for _, r := range scan.Rows {
		views = append(views, RegisterBatchView{BatchView: projectBatch(r.Batch, w), ProductName: r.ProductName})
	}
	bind := pagination.BindTenant(pagination.ListInventoryBatches, q.TenantID.String())
	return pagination.BuildWalkPage(views, size, scan.Resume, bind, func(v RegisterBatchView) pagination.Cursor {
		return RegisterKey{ID: v.ID, ExpiryDate: v.ExpiryDate, QuantityOnHand: v.QuantityOnHand, CreatedAt: v.CreatedAt}.Cursor(q.Sort)
	})
}

// Count is how many batches the register would list, counted up to limit.
func (h ListBatchRegisterHandler) Count(ctx context.Context, q ListBatchRegisterQuery, limit int) (int, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return 0, fmt.Errorf("batch register: %w", err)
	}
	n, err := h.batches.CountRegister(ctx, q.TenantID, registerFilter(q, w), limit)
	if err != nil {
		return 0, fmt.Errorf("batch register: %w", err)
	}
	return n, nil
}

// CompanyOffsetMinutes is the company's clock, for the register's file.
func (h ListBatchRegisterHandler) CompanyOffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error) {
	w, err := saleWindow(ctx, h.policy, tenantID, h.now())
	if err != nil {
		return 0, fmt.Errorf("batch register: %w", err)
	}
	return w.OffsetMinutes, nil
}

// registerFilter folds what depends on today and the company's expiry rule into the expiry bounds: sellable is
// expiry on or after the first sellable day, expired is expiry before today (the legal limit), and expiring
// within N days is the same bound the medicine list's filter uses. Several bounds keep the narrowest.
func registerFilter(q ListBatchRegisterQuery, w batch.SaleWindow) RegisterFilter {
	f := RegisterFilter{
		ProductID: q.ProductID, HasStock: q.HasStock, Maker: q.Maker, NumberPrefix: q.NumberPrefix,
		ExpiryFrom: q.ExpiryFrom, ExpiryTo: q.ExpiryTo,
	}
	from := func(d time.Time) {
		if f.ExpiryFrom == nil || d.After(*f.ExpiryFrom) {
			f.ExpiryFrom = &d
		}
	}
	to := func(d time.Time) {
		if f.ExpiryTo == nil || d.Before(*f.ExpiryTo) {
			f.ExpiryTo = &d
		}
	}
	switch q.Status {
	case RegisterStatusSellable:
		f.Status = q.Status
		from(w.MinSellable)
	case RegisterStatusQuarantined:
		f.Status = q.Status
	case RegisterStatusExpired:
		to(w.Today.AddDate(0, 0, -1))
	}
	if q.ExpiringWithinDays != nil {
		to(expiry.LatestExpiryBy(w.Today.AddDate(0, 0, *q.ExpiringWithinDays), w.StopMonthsBefore))
	}
	return f
}
