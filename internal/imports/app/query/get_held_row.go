package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// GetHeldRowQuery asks for one held row of the company's inbox, as the owning module's retry reads it.
type GetHeldRowQuery struct {
	TenantID tenant.ID
	RowID    inbox.ID
}

// GetHeldRowHandler answers a held row's import, kind, key, payload, version and whether it is open
// (design 2026-12-12 §4.2.3). It is the imports query port the kinds' retry routes read through; it
// checks no permission (the caller's own retry gate did).
type GetHeldRowHandler struct {
	rows InboxRows
}

// NewGetHeldRowHandler wires the handler.
func NewGetHeldRowHandler(rows InboxRows) GetHeldRowHandler {
	if rows == nil {
		panic("imports query: NewGetHeldRowHandler rows required")
	}
	return GetHeldRowHandler{rows: rows}
}

// Handle answers the row or [ErrInboxRowNotFound], which also matches [bulkimport.ErrHeldRowNotFound] (the
// kernel's read of a held row: a row the inbox does not hold).
func (h GetHeldRowHandler) Handle(ctx context.Context, q GetHeldRowQuery) (bulkimport.HeldRowView, error) {
	r, err := h.rows.GetByID(ctx, q.TenantID, q.RowID)
	if errors.Is(err, inbox.ErrNotFound) {
		return bulkimport.HeldRowView{}, fmt.Errorf("%w: %w", ErrInboxRowNotFound, bulkimport.ErrHeldRowNotFound)
	}
	if err != nil {
		return bulkimport.HeldRowView{}, fmt.Errorf("get held row: %w", err)
	}
	id, err := uuid.Parse(r.ID().String())
	if err != nil {
		return bulkimport.HeldRowView{}, fmt.Errorf("get held row: row id: %w", err)
	}
	imp, err := uuid.Parse(r.ImportID())
	if err != nil {
		return bulkimport.HeldRowView{}, fmt.Errorf("get held row: import id: %w", err)
	}
	return bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: bulkimport.Kind(r.Kind()), SourceKey: r.SourceKey(),
		Payload: r.Payload(), Version: int64(r.Version()), Open: r.Status() == inbox.StatusOpen}, nil
}
