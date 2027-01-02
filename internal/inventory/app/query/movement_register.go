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

// MovementRegisterFilter is what the movement register's walks filter by. OccurredFrom is inclusive and
// OccurredBefore exclusive; a nil bound, an empty id and no types ask nothing.
type MovementRegisterFilter struct {
	Types                        []batch.MovementType
	ProductID, BatchID           string
	OccurredFrom, OccurredBefore *time.Time
}

// MovementKey is a movement's place in the register's order.
type MovementKey struct {
	ID         string
	OccurredAt time.Time
}

// Cursor is the key as the sort's cursor.
func (k MovementKey) Cursor(sort listquery.Sort) pagination.Cursor {
	return pagination.Cursor{Key: sort.String(), ID: k.ID, SortValue: k.OccurredAt}
}

// MovementRegisterView is a movement of the register, with the names a line shows.
type MovementRegisterView struct {
	MovementView
	BatchNumber, ProductName string
}

// MovementRegisterScan is one read of the register: the movements found, and where to resume when the read
// spent its scan budget before the page filled.
type MovementRegisterScan struct {
	Rows   []MovementRegisterView
	Resume *pagination.Cursor
}

// MovementRegisterReader reads the company's movements in one of the register's orders, at most limit.
type MovementRegisterReader interface {
	ListRegister(ctx context.Context, tenantID tenancy.ID, f MovementRegisterFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (MovementRegisterScan, error)
}

// ListMovementRegisterQuery asks for one page of the company's stock movements. From and To are the company's
// business days, both inclusive.
type ListMovementRegisterQuery struct {
	TenantID           tenancy.ID
	Sort               listquery.Sort
	Cursor             pagination.Cursor
	PageSize           int
	Types              []batch.MovementType
	ProductID, BatchID string
	From, To           *time.Time
}

// ListMovementRegisterHandler answers the movement register.
type ListMovementRegisterHandler struct {
	movements MovementRegisterReader
	undone    UndoneMovementReader
	policy    PolicyReader
}

// NewListMovementRegisterHandler wires the handler.
func NewListMovementRegisterHandler(movements MovementRegisterReader, undone UndoneMovementReader, policy PolicyReader) ListMovementRegisterHandler {
	if movements == nil || undone == nil || policy == nil {
		panic("query: NewListMovementRegisterHandler readers and policy required")
	}
	return ListMovementRegisterHandler{movements: movements, undone: undone, policy: policy}
}

// Handle returns the page.
func (h ListMovementRegisterHandler) Handle(ctx context.Context, q ListMovementRegisterQuery) (pagination.Page[MovementRegisterView], error) {
	var none pagination.Page[MovementRegisterView]
	f := MovementRegisterFilter{Types: q.Types, ProductID: q.ProductID, BatchID: q.BatchID}
	if q.From != nil || q.To != nil {
		v, err := h.policy.ReadPolicy(ctx, q.TenantID)
		if err != nil {
			return none, fmt.Errorf("movement register: read the company policy: %w", err)
		}
		offset := v.Policy.Expiry.BusinessDayUTCOffsetMinutes
		if q.From != nil {
			at := expiry.DayStart(*q.From, offset)
			f.OccurredFrom = &at
		}
		if q.To != nil {
			before := expiry.DayStart(q.To.AddDate(0, 0, 1), offset) // the whole of that day
			f.OccurredBefore = &before
		}
	}
	size := pagination.ClampPageSize(q.PageSize)
	scan, err := h.movements.ListRegister(ctx, q.TenantID, f, q.Sort, q.Cursor, size+1)
	if err != nil {
		return none, fmt.Errorf("movement register: %w", err)
	}
	rows := scan.Rows
	if rows == nil {
		rows = []MovementRegisterView{}
	}
	if err := withdrawUndone(ctx, h.undone, q.TenantID, rows, func(v *MovementRegisterView) *MovementView { return &v.MovementView }); err != nil {
		return none, err
	}
	bind := pagination.BindTenant(pagination.ListInventoryMovements, q.TenantID.String())
	return pagination.BuildWalkPage(rows, size, scan.Resume, bind, func(v MovementRegisterView) pagination.Cursor {
		return MovementKey{ID: v.ID, OccurredAt: v.OccurredAt}.Cursor(q.Sort)
	})
}
