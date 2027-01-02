package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PickingLine is what to take off the shelf for one batch an order holds.
type PickingLine struct {
	ProductName string
	BatchNumber string
	ExpiryDate  time.Time
	Quantity    int64
}

// PickingListReader lists what an order holds now, by product name then first expiry.
type PickingListReader interface {
	ListPickingLines(ctx context.Context, tenantID tenancy.ID, orderRef string) ([]PickingLine, error)
}

// PickingListHandler answers the packer's picking list.
type PickingListHandler struct {
	reader PickingListReader
}

// NewPickingListHandler wires the handler.
func NewPickingListHandler(reader PickingListReader) PickingListHandler {
	if reader == nil {
		panic("query: NewPickingListHandler reader required")
	}
	return PickingListHandler{reader: reader}
}

// PickingListQuery names the order to pick.
type PickingListQuery struct {
	TenantID tenancy.ID
	OrderID  string
}

// Handle lists the order's held units; an order that holds nothing has an empty list.
func (h PickingListHandler) Handle(ctx context.Context, q PickingListQuery) ([]PickingLine, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("picking list: tenant id required")
	}
	if q.OrderID == "" {
		return nil, errors.New("picking list: order id required")
	}
	lines, err := h.reader.ListPickingLines(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return nil, fmt.Errorf("picking list: %w", err)
	}
	return lines, nil
}
