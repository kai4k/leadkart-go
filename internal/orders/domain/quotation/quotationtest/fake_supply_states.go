package quotationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// HomeState is the state the zero [SupplyStates] answers for both sides: a company registered in
// Karnataka selling within Karnataka (CGST + SGST).
const HomeState = "29"

// The names the fake gives the parties.
const (
	CompanyName  = "Medisun Pharma"
	CustomerName = "City Medicos"
)

// SupplyStates answers the sale-party questions of the quotation and invoice handlers with fixed
// facts. The zero value is a registered company with a recorded state and a customer, both in
// [HomeState]; Company and Customer override either state, NoGSTIN / NoCompanyState / NoCustomerState
// take that fact away (a company without a GSTIN or a recorded state, a lead whose state is not
// recorded).
type SupplyStates struct {
	Company         string
	Customer        string
	NoGSTIN         bool
	NoCompanyState  bool
	NoCustomerState bool
	// ByLead answers a lead it holds with that customer state instead of Customer ("" = not recorded).
	ByLead map[string]string
}

// Seller answers the company.
func (s SupplyStates) Seller(_ context.Context, tenantID tenant.ID) (quotation.Seller, error) {
	out := quotation.Seller{ID: tenantID.String(), Name: CompanyName, GSTState: orHome(s.Company), HasState: !s.NoCompanyState}
	if s.NoGSTIN {
		out.GSTState = ""
	}
	return out, nil
}

// Buyer answers the customer lead.
func (s SupplyStates) Buyer(_ context.Context, _ tenant.ID, leadID string) (quotation.Buyer, error) {
	out := quotation.Buyer{LeadID: leadID, Name: CustomerName, State: orHome(s.Customer)}
	if s.NoCustomerState {
		out.State = ""
	}
	if c, ok := s.ByLead[leadID]; ok {
		out.State = c
	}
	return out, nil
}

func orHome(code string) string {
	if code == "" {
		return HomeState
	}
	return code
}
