package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
)

// ReversedMovementView is the movement a reversal request points at.
type ReversedMovementView struct {
	MovementID string
	Type       string
	Quantity   int64
	OccurredAt time.Time
}

// StockChangeView is a write-off or adjustment request with the batch and product it is about.
type StockChangeView struct {
	Version        int64
	ID             string
	State          string
	Type           string
	Direction      string
	Quantity       int64
	Reason         string
	RequestedBy    string
	RequestedAt    time.Time
	DecidedBy      string
	DecidedAt      time.Time
	DecisionReason string

	BatchID     string
	BatchNumber string
	ExpiryDate  time.Time
	ProductID   string
	ProductName string
	SKU         string
	// ValueAtCostPaise is nil when the batch has no purchase price.
	ValueAtCostPaise *int64
	// Target* name a re-batch's right batch; blank otherwise.
	TargetBatchID     string
	TargetBatchNumber string
	TargetExpiryDate  time.Time

	// Reverses is the movement a reversal takes back; nil for every other request.
	Reverses *ReversedMovementView
	// MovementID is the ledger row the approval wrote, "" until then; Reversible says it can still be asked back.
	MovementID string
	Reversible bool

	// RequestedByName and DecidedByName are resolved for the reader; blank when unknown.
	RequestedByName string
	DecidedByName   string
}

// StockChangeReader is the read side of the requests; the implementation lives in inventory/adapters.
type StockChangeReader interface {
	// Get returns one request, or [stockchange.ErrNotFound].
	Get(ctx context.Context, tenantID tenancy.ID, id stockchange.ID) (StockChangeView, error)
	// Queue returns pending requests caller did not make, oldest first.
	Queue(ctx context.Context, tenantID tenancy.ID, caller string, cursor pagination.Cursor, limit int) ([]StockChangeView, error)
	// Mine returns caller's requests, newest first; state "" is every state.
	Mine(ctx context.Context, tenantID tenancy.ID, caller string, state stockchange.State, cursor pagination.Cursor, limit int) ([]StockChangeView, error)
	// RebatchSources returns the batches whose units were re-batched into batchID, latest first.
	RebatchSources(ctx context.Context, tenantID tenancy.ID, batchID string) ([]string, error)
}

// RebatchSourcesHandler answers where a batch's re-batched units were first recorded, so a debit
// note can find the goods receipt they came in on.
type RebatchSourcesHandler struct{ reader StockChangeReader }

// NewRebatchSourcesHandler wires the handler.
func NewRebatchSourcesHandler(reader StockChangeReader) RebatchSourcesHandler {
	return RebatchSourcesHandler{reader: reader}
}

// RebatchSourcesQuery names one batch.
type RebatchSourcesQuery struct {
	TenantID tenancy.ID
	BatchID  string
}

// Handle returns the source batch ids.
func (h RebatchSourcesHandler) Handle(ctx context.Context, q RebatchSourcesQuery) ([]string, error) {
	return h.reader.RebatchSources(ctx, q.TenantID, q.BatchID)
}

// MemberNameResolver resolves membership ids to names.
type MemberNameResolver interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error)
}

// GetStockChangeHandler reads one request.
type GetStockChangeHandler struct {
	reader StockChangeReader
	names  MemberNameResolver
}

// NewGetStockChangeHandler wires the handler.
func NewGetStockChangeHandler(reader StockChangeReader, names MemberNameResolver) GetStockChangeHandler {
	if reader == nil || names == nil {
		panic("query: NewGetStockChangeHandler needs a reader and member names")
	}
	return GetStockChangeHandler{reader: reader, names: names}
}

// GetStockChangeQuery names one request.
type GetStockChangeQuery struct {
	TenantID tenancy.ID
	ID       stockchange.ID
}

// ListStockChangesHandler reads one box of requests.
type ListStockChangesHandler struct {
	reader StockChangeReader
	names  MemberNameResolver
}

// NewListStockChangesHandler wires the handler.
func NewListStockChangesHandler(reader StockChangeReader, names MemberNameResolver) ListStockChangesHandler {
	if reader == nil || names == nil {
		panic("query: NewListStockChangesHandler needs a reader and member names")
	}
	return ListStockChangesHandler{reader: reader, names: names}
}

// Handle returns one request with its members' names.
func (h GetStockChangeHandler) Handle(ctx context.Context, q GetStockChangeQuery) (StockChangeView, error) {
	v, err := h.reader.Get(ctx, q.TenantID, q.ID)
	if err != nil {
		return StockChangeView{}, fmt.Errorf("get stock change: %w", err)
	}
	views := []StockChangeView{v}
	if err := nameStockChanges(ctx, h.names, q.TenantID, views); err != nil {
		return StockChangeView{}, err
	}
	return views[0], nil
}

// ListStockChangesQuery asks for the requests Caller may decide (ToDecide), else Caller's own.
type ListStockChangesQuery struct {
	TenantID tenancy.ID
	Caller   string
	ToDecide bool
	State    stockchange.State
	Cursor   pagination.Cursor
	PageSize int
}

// Handle returns one page of a box. The queue holds pending requests only, so State narrows Mine alone.
func (h ListStockChangesHandler) Handle(ctx context.Context, q ListStockChangesQuery) (pagination.Page[StockChangeView], error) {
	var none pagination.Page[StockChangeView]
	if q.State != "" && !q.State.IsValid() {
		return none, fmt.Errorf("%w: state=%q", stockchange.ErrInvalid, q.State)
	}
	size := pagination.ClampPageSize(q.PageSize)
	var (
		rows []StockChangeView
		err  error
	)
	if q.ToDecide {
		rows, err = h.reader.Queue(ctx, q.TenantID, q.Caller, q.Cursor, size+1)
	} else {
		rows, err = h.reader.Mine(ctx, q.TenantID, q.Caller, q.State, q.Cursor, size+1)
	}
	if err != nil {
		return none, fmt.Errorf("list stock changes: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListInventoryStockChanges, q.TenantID), func(v StockChangeView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.RequestedAt, ID: v.ID}
	})
	if err != nil {
		return none, err
	}
	if page.Items == nil {
		page.Items = []StockChangeView{}
	}
	if err := nameStockChanges(ctx, h.names, q.TenantID, page.Items); err != nil {
		return none, err
	}
	return page, nil
}

func nameStockChanges(ctx context.Context, resolver MemberNameResolver, tenantID tenancy.ID, views []StockChangeView) error {
	ids := make([]string, 0, 2*len(views))
	for _, v := range views {
		ids = append(ids, v.RequestedBy)
		if v.DecidedBy != "" {
			ids = append(ids, v.DecidedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	names, err := resolver.MemberNames(ctx, tenantID, ids)
	if err != nil {
		return fmt.Errorf("stock change member names: %w", err)
	}
	for i := range views {
		views[i].RequestedByName = names[views[i].RequestedBy]
		views[i].DecidedByName = names[views[i].DecidedBy]
	}
	return nil
}
