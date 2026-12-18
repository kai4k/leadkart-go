package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// ListInboxQuery asks for one page of the company's Import inbox: rows of any of Kinds (the caller has
// checked it may import each; none lists nothing), of one import (held or last refreshed by it; ""
// for every import), in one status.
type ListInboxQuery struct {
	TenantID tenant.ID
	Kinds    []bulkimport.Kind
	ImportID string
	Status   inbox.Status
	Cursor   pagination.Cursor
	// PageSize is the caller's page size (0 = the default); it is clamped here.
	PageSize int
}

// ListInboxHandler answers inbox rows, newest first, keyset paged on (created_at, id). A listed row
// carries no children: its own read names them.
type ListInboxHandler struct {
	rows InboxRows
}

// NewListInboxHandler wires the handler.
func NewListInboxHandler(rows InboxRows) ListInboxHandler {
	if rows == nil {
		panic("imports query: NewListInboxHandler rows required")
	}
	return ListInboxHandler{rows: rows}
}

// Handle answers one page.
func (h ListInboxHandler) Handle(ctx context.Context, q ListInboxQuery) (pagination.Page[InboxRowView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	if len(q.Kinds) == 0 {
		return pagination.BuildPage([]InboxRowView{}, size, pagination.BindTenant(pagination.ListImportsInbox, q.TenantID), inboxCursor) // the repository reads no kinds as every kind
	}
	kinds := make([]string, len(q.Kinds))
	for i, k := range q.Kinds {
		kinds[i] = string(k)
	}
	got, err := h.rows.ListByFilter(ctx, q.TenantID, inbox.Filter{Kinds: kinds, ImportID: q.ImportID, Status: q.Status}, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[InboxRowView]{}, fmt.Errorf("list inbox: %w", err)
	}
	views := make([]InboxRowView, 0, len(got))
	for _, r := range got {
		views = append(views, inboxRowView(r))
	}
	return pagination.BuildPage(views, size, pagination.BindTenant(pagination.ListImportsInbox, q.TenantID), inboxCursor)
}

func inboxCursor(v InboxRowView) pagination.Cursor {
	return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
}
