package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadNoteView is one note on a lead. A note stays visible after its author leaves (ADR 0076 section 5.3),
// so CreatedBy names the member whether or not they are active now; ByName is the author's name as an
// imported workbook wrote it.
type LeadNoteView struct {
	ID        string
	LeadID    string
	Body      string
	CreatedBy string
	ByName    string
	CreatedAt time.Time
}

// ListLeadNotesQuery selects a lead's notes, newest first, one page.
type ListLeadNotesQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListLeadNotesHandler runs the notes read. Who may read is the lead's scope, checked by the caller.
type ListLeadNotesHandler struct{ notes LeadNoteLister }

// NewListLeadNotesHandler wires the handler.
func NewListLeadNotesHandler(notes LeadNoteLister) ListLeadNotesHandler {
	if notes == nil {
		panic("query: NewListLeadNotesHandler notes read model required")
	}
	return ListLeadNotesHandler{notes: notes}
}

// Handle returns one page of the lead's notes, newest first.
func (h ListLeadNotesHandler) Handle(ctx context.Context, q ListLeadNotesQuery) (pagination.Page[LeadNoteView], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[LeadNoteView]{}, errors.New("crm list_lead_notes: tenant and lead id required")
	}
	page, err := h.notes.ListPageByLead(ctx, q.TenantID, q.LeadID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[LeadNoteView]{}, fmt.Errorf("crm list_lead_notes: %w", err)
	}
	views := make([]LeadNoteView, 0, len(page.Items))
	for _, n := range page.Items {
		views = append(views, LeadNoteView{
			ID: n.ID().String(), LeadID: n.LeadID().String(), Body: n.Body(),
			CreatedBy: n.CreatedByMembershipID(), ByName: n.ByName(), CreatedAt: n.CreatedAt(),
		})
	}
	return pagination.Page[LeadNoteView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
