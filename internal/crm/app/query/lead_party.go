package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadParty is what a sale's tax and its documents need of a customer lead: the billing block. The state is
// a GST state code; a field the lead does not record is "".
type LeadParty struct {
	Name, ContactPerson, PhoneE164, Email      string
	AddressLine1, AddressLine2, City, District string
	StateCode, Pincode, GSTIN, PAN             string
	DrugLicenceNumbers                         string
}

// LeadPartyReader reads the party facts of one lead, joining the transaction in ctx when there is one;
// [ErrLeadNotFound] for a lead the company does not have (an id that is no lead id is none).
type LeadPartyReader interface {
	LeadParty(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) (LeadParty, error)
}

// LeadPartyQuery names the lead.
type LeadPartyQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
}

// LeadPartyView is the lead's party facts; Found is false for a lead the company does not have.
type LeadPartyView struct {
	LeadParty
	Found bool
}

// LeadPartyHandler answers Orders' question (which state is this customer in, and what is it called): the
// composition root binds Orders' port to it.
type LeadPartyHandler struct {
	reader LeadPartyReader
}

// NewLeadPartyHandler wires the handler.
func NewLeadPartyHandler(reader LeadPartyReader) LeadPartyHandler {
	if reader == nil {
		panic("query: NewLeadPartyHandler reader required")
	}
	return LeadPartyHandler{reader: reader}
}

// Handle answers the lead's billing block (a field it does not record is blank); a lead the company does
// not have is not Found.
func (h LeadPartyHandler) Handle(ctx context.Context, q LeadPartyQuery) (LeadPartyView, error) {
	if q.TenantID.IsZero() {
		return LeadPartyView{}, errors.New("crm lead_party: tenant id required")
	}
	if q.LeadID.IsZero() {
		return LeadPartyView{}, errors.New("crm lead_party: lead id required")
	}
	party, err := h.reader.LeadParty(ctx, q.TenantID, q.LeadID)
	if errors.Is(err, ErrLeadNotFound) {
		return LeadPartyView{}, nil
	}
	if err != nil {
		return LeadPartyView{}, fmt.Errorf("crm lead_party: %w", err)
	}
	return LeadPartyView{LeadParty: party, Found: true}, nil
}
