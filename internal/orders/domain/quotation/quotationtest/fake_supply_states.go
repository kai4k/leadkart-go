package quotationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SupplyStates answers the quotation handlers' supply-state question with fixed codes: the company's
// state and the customer's ("" = unknown). The zero value knows neither (a supply within the state).
type SupplyStates struct {
	Company  string
	Customer string
	// ByLead answers a lead it holds with that customer state instead of Customer.
	ByLead map[string]string
}

// SupplyStates answers the company's and the lead's GST state codes.
func (s SupplyStates) SupplyStates(_ context.Context, _ tenant.ID, leadID string) (company, customer string, err error) {
	if c, ok := s.ByLead[leadID]; ok {
		return s.Company, c, nil
	}
	return s.Company, s.Customer, nil
}
