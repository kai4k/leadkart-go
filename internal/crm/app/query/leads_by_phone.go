package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadsByPhoneQuery asks which leads of TenantID hold Phones (E.164).
type LeadsByPhoneQuery struct {
	TenantID tenant.ID
	Phones   []string
}

// LeadsByPhoneHandler answers, per phone a lead holds, the oldest such lead (purchased leads
// included), through the transaction on ctx when there is one. A workbook import reads it before it
// lands customers, so a row whose phone is taken names the lead holding it.
type LeadsByPhoneHandler struct {
	phones crmlead.PhoneFinder
}

// NewLeadsByPhoneHandler wires the handler.
func NewLeadsByPhoneHandler(phones crmlead.PhoneFinder) LeadsByPhoneHandler {
	if phones == nil {
		panic("query: NewLeadsByPhoneHandler phone finder required")
	}
	return LeadsByPhoneHandler{phones: phones}
}

// Handle answers phone → lead id; a phone nobody holds, and "", are absent.
func (h LeadsByPhoneHandler) Handle(ctx context.Context, q LeadsByPhoneQuery) (map[string]string, error) {
	if len(q.Phones) == 0 {
		return map[string]string{}, nil
	}
	got, err := h.phones.ListByPhones(ctx, q.TenantID, q.Phones)
	if err != nil {
		return nil, fmt.Errorf("crm: leads by phone: %w", err)
	}
	out := make(map[string]string, len(got))
	for phone, id := range got {
		out[phone] = id.String()
	}
	return out, nil
}
