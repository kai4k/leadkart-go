package quotationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// HomeState is the state the zero [SupplyStates] answers for both sides: a company registered in
// Karnataka selling within Karnataka (CGST + SGST).
const HomeState = "29"

// SupplyStates answers the quotation handlers' supply-state question with fixed codes. The zero value
// is a registered company and a customer both in [HomeState]; Company and Customer override either
// side, and NoGSTIN / NoCustomerState answer "" for that side (a company without a GSTIN, a lead whose
// state is not recorded).
type SupplyStates struct {
	Company         string
	Customer        string
	NoGSTIN         bool
	NoCustomerState bool
	// ByLead answers a lead it holds with that customer state instead of Customer ("" = not recorded).
	ByLead map[string]string
}

// SupplyStates answers the company's and the lead's GST state codes.
func (s SupplyStates) SupplyStates(_ context.Context, _ tenant.ID, leadID string) (company, customer string, err error) {
	company, customer = orHome(s.Company), orHome(s.Customer)
	if s.NoGSTIN {
		company = ""
	}
	if s.NoCustomerState {
		customer = ""
	}
	if c, ok := s.ByLead[leadID]; ok {
		customer = c
	}
	return company, customer, nil
}

func orHome(code string) string {
	if code == "" {
		return HomeState
	}
	return code
}
