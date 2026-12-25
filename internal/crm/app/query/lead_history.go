package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// LeadHistoryEvent is one audited request that named a lead.
type LeadHistoryEvent struct {
	ID                string
	Action            string
	ActorMembershipID string
	ActorName         string
	BySupport         bool
	CorrelationID     string
	OccurredAt        time.Time
	DurationMs        int64
	Succeeded         bool
	Payload           []byte // only what names the request: no other record's id
}

// LeadHistoryReader reads the company's audit trail narrowed to these leads, newest first.
type LeadHistoryReader interface {
	ForLead(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[LeadHistoryEvent], error)
}

// MergedIntoLister names the duplicates a lead absorbed.
type MergedIntoLister interface {
	ListMergedInto(ctx context.Context, tenantID tenancy.ID, id crmlead.ID) ([]crmlead.ID, error)
}

// ListLeadHistoryQuery selects one page of a lead's record history.
type ListLeadHistoryQuery struct {
	TenantID tenancy.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListLeadHistoryHandler runs the record-history read; the caller checks the lead's scope first.
type ListLeadHistoryHandler struct {
	history LeadHistoryReader
	merged  MergedIntoLister
}

// NewListLeadHistoryHandler wires the handler.
func NewListLeadHistoryHandler(history LeadHistoryReader, merged MergedIntoLister) ListLeadHistoryHandler {
	if history == nil || merged == nil {
		panic("query: NewListLeadHistoryHandler history reader and merged lister required")
	}
	return ListLeadHistoryHandler{history: history, merged: merged}
}

// Handle returns one page of the lead's history.
func (h ListLeadHistoryHandler) Handle(ctx context.Context, q ListLeadHistoryQuery) (pagination.Page[LeadHistoryEvent], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[LeadHistoryEvent]{}, errors.New("crm list_lead_history: tenant and lead id required")
	}
	merged, err := h.merged.ListMergedInto(ctx, q.TenantID, q.LeadID)
	if err != nil {
		return pagination.Page[LeadHistoryEvent]{}, fmt.Errorf("crm list_lead_history: %w", err)
	}
	page, err := h.history.ForLead(ctx, q.TenantID, append(merged, q.LeadID), q.Cursor, q.PageSize)
	if err != nil {
		return pagination.Page[LeadHistoryEvent]{}, fmt.Errorf("crm list_lead_history: %w", err)
	}
	return page, nil
}
