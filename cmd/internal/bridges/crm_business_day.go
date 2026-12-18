// crm_business_day.go — the company's business-day offset for CRM's lists. CRM keeps no commerce-policy
// replica of its own; Orders replicates the policy, so the offset is read there.
package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// InvoiceTermsReader is the one read of Orders' policy replica this bridge uses.
type InvoiceTermsReader interface {
	InvoiceTerms(ctx context.Context, tenantID tenant.ID) (termsDays, offsetMinutes int, err error)
}

// CrmBusinessDay answers CRM's query.BusinessDayReader from Orders' policy replica (the defaults when the
// company has none).
type CrmBusinessDay struct {
	Policy InvoiceTermsReader
}

// OffsetMinutes satisfies crm's query.BusinessDayReader.
func (b CrmBusinessDay) OffsetMinutes(ctx context.Context, tenantID tenant.ID) (int, error) {
	_, off, err := b.Policy.InvoiceTerms(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("read the business day: %w", err)
	}
	return off, nil
}
