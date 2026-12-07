package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// ErrNotFound — no import of the company with that id (404).
var ErrNotFound = errors.New("imports: import not found")

// GetImportQuery asks for one import of the company.
type GetImportQuery struct {
	TenantID tenant.ID
	ID       importlog.ID
}

// GetImportHandler answers one import. The caller decides, from the answered kind, whether the
// caller may see it (a kind they may not read is answered as not found).
type GetImportHandler struct {
	entries Entries
	now     func() time.Time
}

// NewGetImportHandler wires the handler.
func NewGetImportHandler(entries Entries, now func() time.Time) GetImportHandler {
	if entries == nil || now == nil {
		panic("imports query: NewGetImportHandler entries and now required")
	}
	return GetImportHandler{entries: entries, now: now}
}

// Handle answers the import or [ErrNotFound] (another company's import included).
func (h GetImportHandler) Handle(ctx context.Context, q GetImportQuery) (ImportView, error) {
	e, err := h.entries.GetByID(ctx, q.TenantID, q.ID)
	if errors.Is(err, importlog.ErrNotFound) {
		return ImportView{}, ErrNotFound
	}
	if err != nil {
		return ImportView{}, fmt.Errorf("get import: %w", err)
	}
	return viewOf(e, h.now()), nil
}
