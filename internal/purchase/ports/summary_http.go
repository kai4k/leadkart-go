package ports

import (
	"net/http"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// getSummary answers GET /api/v1/purchase/summary: what waits to be received, billed and paid. It is the
// landing of the Purchase app and the data the Home facts of the owner, the office and accounts are built
// from (the Home lanes themselves are the integrator's).
func (s server) getSummary(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	today, ok := s.today(w, r)
	if !ok {
		return
	}
	pu := permission.IdentityPermissions.Purchase
	sections := query.SummarySections{Orders: hasPermission(r, pu.Orders.Read), Billing: hasPermission(r, pu.Bills.Read),
		Payables: hasPermission(r, pu.Payments.Read), Materials: hasPermission(r, pu.Materials.Read)}
	v, err := s.a.Queries.Summary.Handle(r.Context(), query.SummaryQuery{TenantID: tid, Today: today, Sections: sections})
	if err != nil {
		s.fail(w, r, err, "purchase summary")
		return
	}
	writeOK(w, summaryDto(v))
}
