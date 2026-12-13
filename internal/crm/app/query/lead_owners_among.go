package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadHolderReader reads which of some members hold leads now (are the assignee of at least one).
type LeadHolderReader interface {
	Holding(ctx context.Context, tenantID tenant.ID, members []string) (map[string]bool, error)
}

// LeadOwnersAmongQuery names the members.
type LeadOwnersAmongQuery struct {
	TenantID tenant.ID
	Members  []string
}

// LeadOwnersAmongHandler answers which of the members hold leads now: the people whose customers an order
// is credited to (the sales targets' people). The composition root binds the targets' port to it.
type LeadOwnersAmongHandler struct {
	reader LeadHolderReader
}

// NewLeadOwnersAmongHandler wires the handler.
func NewLeadOwnersAmongHandler(reader LeadHolderReader) LeadOwnersAmongHandler {
	if reader == nil {
		panic("query: NewLeadOwnersAmongHandler reader required")
	}
	return LeadOwnersAmongHandler{reader: reader}
}

// Handle answers the members (of the ones asked) that hold a lead; none asked, none read.
func (h LeadOwnersAmongHandler) Handle(ctx context.Context, q LeadOwnersAmongQuery) (map[string]bool, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("crm lead_owners_among: tenant id required")
	}
	if len(q.Members) == 0 {
		return map[string]bool{}, nil
	}
	got, err := h.reader.Holding(ctx, q.TenantID, q.Members)
	if err != nil {
		return nil, fmt.Errorf("crm lead_owners_among: %w", err)
	}
	return got, nil
}
