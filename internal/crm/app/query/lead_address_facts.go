package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadAddressFacts is what a dispatch needs of a customer lead's address: its name (to name the lead
// in a refusal) and whether it has an address line and a pincode (the lead's address and pincode
// gaps, crmlead.MissingFields).
type LeadAddressFacts struct {
	Name       string
	HasAddress bool
	HasPincode bool
}

// LeadAddressReader reads the address facts of one lead, joining the transaction in ctx when there is
// one; [ErrLeadNotFound] for a lead the company does not have.
type LeadAddressReader interface {
	LeadAddressFacts(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (LeadAddressFacts, error)
}

// LeadAddressFactsQuery names the lead.
type LeadAddressFactsQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
}

// LeadAddressFactsHandler answers Dispatch's question (may goods leave for this customer): the
// composition root binds Dispatch's port to it (a read, before the note's own write).
type LeadAddressFactsHandler struct {
	reader LeadAddressReader
}

// NewLeadAddressFactsHandler wires the handler.
func NewLeadAddressFactsHandler(reader LeadAddressReader) LeadAddressFactsHandler {
	if reader == nil {
		panic("query: NewLeadAddressFactsHandler reader required")
	}
	return LeadAddressFactsHandler{reader: reader}
}

// Handle answers the lead's address facts or [ErrLeadNotFound].
func (h LeadAddressFactsHandler) Handle(ctx context.Context, q LeadAddressFactsQuery) (LeadAddressFacts, error) {
	if q.TenantID.IsZero() {
		return LeadAddressFacts{}, errors.New("crm lead_address_facts: tenant id required")
	}
	if q.LeadID.IsZero() {
		return LeadAddressFacts{}, errors.New("crm lead_address_facts: lead id required")
	}
	f, err := h.reader.LeadAddressFacts(ctx, q.TenantID, q.LeadID)
	if err != nil {
		return LeadAddressFacts{}, fmt.Errorf("crm lead_address_facts: %w", err)
	}
	return f, nil
}
