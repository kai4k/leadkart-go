package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

// StockCountView is a stock count and how far it has got.
type StockCountView struct {
	Version      int64
	ID           string
	State        string
	StartedBy    string
	StartedAt    time.Time
	SubmittedBy  string
	SubmittedAt  time.Time
	PostedBy     string
	PostedAt     time.Time
	CancelledBy  string
	CancelledAt  time.Time
	ReturnReason string

	LineCount       int64
	CountedCount    int64
	DifferenceCount int64

	// Reversible says something the posted count adjusted can still be asked back.
	Reversible bool

	// The names are resolved for the reader; blank when unknown.
	StartedByName   string
	SubmittedByName string
	PostedByName    string
	CancelledByName string

	// Lines is filled by the detail read only.
	Lines []StockCountLineView
}

// StockCountLineView is one batch of a count beside what the books hold now.
type StockCountLineView struct {
	BatchID     string
	BatchNumber string
	ExpiryDate  time.Time
	ProductID   string
	ProductName string
	SKU         string
	OnHand      int64
	// SystemQty and Counted are nil until a quantity is entered.
	SystemQty *int64
	Counted   *int64
	// Moved reports, on a count not yet closed, stock that moved after the quantity was entered.
	Moved bool
}

// StockCountReader is the read side of the counts; the implementation lives in inventory/adapters.
type StockCountReader interface {
	// Get returns one count with its lines, or [stockcount.ErrNotFound].
	Get(ctx context.Context, tenantID tenancy.ID, id stockcount.ID) (StockCountView, error)
	// List returns counts without lines, newest first; state "" is every state.
	List(ctx context.Context, tenantID tenancy.ID, state stockcount.State, cursor pagination.Cursor, limit int) ([]StockCountView, error)
}

// GetStockCountHandler reads one count.
type GetStockCountHandler struct {
	reader StockCountReader
	names  MemberNameResolver
}

// NewGetStockCountHandler wires the handler.
func NewGetStockCountHandler(reader StockCountReader, names MemberNameResolver) GetStockCountHandler {
	if reader == nil || names == nil {
		panic("query: NewGetStockCountHandler needs a reader and member names")
	}
	return GetStockCountHandler{reader: reader, names: names}
}

// GetStockCountQuery names one count.
type GetStockCountQuery struct {
	TenantID tenancy.ID
	ID       stockcount.ID
}

// Handle returns one count with its lines and its members' names.
func (h GetStockCountHandler) Handle(ctx context.Context, q GetStockCountQuery) (StockCountView, error) {
	v, err := h.reader.Get(ctx, q.TenantID, q.ID)
	if err != nil {
		return StockCountView{}, fmt.Errorf("get stock count: %w", err)
	}
	if state := stockcount.State(v.State); state == stockcount.Open || state == stockcount.Submitted {
		for i, l := range v.Lines {
			v.Lines[i].Moved = l.SystemQty != nil && *l.SystemQty != l.OnHand
		}
	}
	views := []StockCountView{v}
	if err := nameStockCounts(ctx, h.names, q.TenantID, views); err != nil {
		return StockCountView{}, err
	}
	return views[0], nil
}

// ListStockCountsHandler reads the counts.
type ListStockCountsHandler struct {
	reader StockCountReader
	names  MemberNameResolver
}

// NewListStockCountsHandler wires the handler.
func NewListStockCountsHandler(reader StockCountReader, names MemberNameResolver) ListStockCountsHandler {
	if reader == nil || names == nil {
		panic("query: NewListStockCountsHandler needs a reader and member names")
	}
	return ListStockCountsHandler{reader: reader, names: names}
}

// ListStockCountsQuery asks for one page of counts.
type ListStockCountsQuery struct {
	TenantID tenancy.ID
	State    stockcount.State
	Cursor   pagination.Cursor
	PageSize int
}

// Handle returns one page, newest first.
func (h ListStockCountsHandler) Handle(ctx context.Context, q ListStockCountsQuery) (pagination.Page[StockCountView], error) {
	var none pagination.Page[StockCountView]
	if q.State != "" && !q.State.IsValid() {
		return none, fmt.Errorf("%w: state=%q", stockcount.ErrInvalid, q.State)
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.List(ctx, q.TenantID, q.State, q.Cursor, size+1)
	if err != nil {
		return none, fmt.Errorf("list stock counts: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListInventoryStockCounts, q.TenantID), func(v StockCountView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.StartedAt, ID: v.ID}
	})
	if err != nil {
		return none, err
	}
	if page.Items == nil {
		page.Items = []StockCountView{}
	}
	if err := nameStockCounts(ctx, h.names, q.TenantID, page.Items); err != nil {
		return none, err
	}
	return page, nil
}

func nameStockCounts(ctx context.Context, resolver MemberNameResolver, tenantID tenancy.ID, views []StockCountView) error {
	ids := make([]string, 0, 4*len(views))
	for _, v := range views {
		for _, id := range []string{v.StartedBy, v.SubmittedBy, v.PostedBy, v.CancelledBy} {
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	names, err := resolver.MemberNames(ctx, tenantID, ids)
	if err != nil {
		return fmt.Errorf("stock count member names: %w", err)
	}
	for i := range views {
		v := &views[i]
		v.StartedByName, v.SubmittedByName = names[v.StartedBy], names[v.SubmittedBy]
		v.PostedByName, v.CancelledByName = names[v.PostedBy], names[v.CancelledBy]
	}
	return nil
}
