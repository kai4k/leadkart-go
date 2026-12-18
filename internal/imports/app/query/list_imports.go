// Package query holds the import log's reads: the past imports of one kind, and one import.
package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// Entries is the read side of the log the queries need (the pg repository implements it).
type Entries interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id importlog.ID) (*importlog.Entry, error)
	ListByKind(ctx context.Context, tenantID tenant.ID, kind string, after pagination.Cursor, limit int) ([]*importlog.Entry, error)
}

// ImportView is one import as a reader sees it: the status is read at the query's clock, so a
// running import nothing has touched for importlog.StaleAfter reads stopped.
type ImportView struct {
	ID                string
	Kind              string
	FileName          string
	ActorMembershipID string
	OperatorPersonID  string
	StartedAt         time.Time
	UpdatedAt         time.Time
	CreatedCount      int
	FailedCount       int
	Status            importlog.Status
}

func viewOf(e *importlog.Entry, now time.Time) ImportView {
	return ImportView{
		ID: e.ID().String(), Kind: e.Kind(), FileName: e.FileName(),
		ActorMembershipID: e.Actor().MembershipID.String(), OperatorPersonID: e.Actor().OperatorPersonID.String(),
		StartedAt: e.StartedAt(), UpdatedAt: e.UpdatedAt(), CreatedCount: e.Created(), FailedCount: e.Failed(),
		Status: e.StatusAt(now),
	}
}

// ListImportsQuery asks for one page of a company's imports of one kind (the caller has checked
// the kind and the permission it needs).
type ListImportsQuery struct {
	TenantID tenant.ID
	Kind     string
	Cursor   pagination.Cursor
	// PageSize is the caller's page size (0 = the default); it is clamped here.
	PageSize int
}

// ListImportsHandler answers past imports, newest first, keyset paged on (started_at, id).
type ListImportsHandler struct {
	entries Entries
	now     func() time.Time
}

// NewListImportsHandler wires the handler.
func NewListImportsHandler(entries Entries, now func() time.Time) ListImportsHandler {
	if entries == nil || now == nil {
		panic("imports query: NewListImportsHandler entries and now required")
	}
	return ListImportsHandler{entries: entries, now: now}
}

// Handle answers one page.
func (h ListImportsHandler) Handle(ctx context.Context, q ListImportsQuery) (pagination.Page[ImportView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	got, err := h.entries.ListByKind(ctx, q.TenantID, q.Kind, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ImportView]{}, fmt.Errorf("list imports: %w", err)
	}
	now := h.now()
	views := make([]ImportView, 0, len(got))
	for _, e := range got {
		views = append(views, viewOf(e, now))
	}
	return pagination.BuildPage(views, size, pagination.BindTenant(pagination.ListImportsImports, q.TenantID), func(v ImportView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.StartedAt, ID: v.ID}
	})
}
