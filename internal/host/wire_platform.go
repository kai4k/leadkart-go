// wire_platform.go — the composition root of the Platform module (ADR 0059).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformservice "github.com/leadkart/leadkart-go/internal/platform/service"
)

// WirePlatform builds the Platform application with the real bridges to its neighbours.
func WirePlatform(deps Deps) platformapp.Application {
	return platformservice.NewApplication(deps.Pool, deps.Tx, deps.Now, platformservice.Neighbours{
		// the buyer's reach judges who a purchase may be assigned to (ADR 0076 W5), as the CRM's own assign does
		Tree:      NewProductionHierarchyReader(deps.Tx),
		Companies: bridges.NewLeadAccountCompany(deps.Tx),
	})
}
