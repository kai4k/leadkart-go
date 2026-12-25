// wire_analytics.go — the composition root of the Analytics module (rep activity, PBI-32).

package host

import (
	analyticsapp "github.com/leadkart/leadkart-go/internal/analytics/app"
	analyticsservice "github.com/leadkart/leadkart-go/internal/analytics/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// WireAnalytics wires the Analytics module over its real neighbours.
func WireAnalytics(deps Deps) analyticsapp.Application {
	return analyticsservice.NewApplication(deps.Pool, deps.Tx, analyticsservice.Neighbours{
		Team:    NewProductionHierarchyReader(deps.Tx),
		Members: bridges.NewActivityMembers(deps.Tx),
		Offset:  bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(deps.Pool, deps.Tx)}.OffsetMinutes,
		Now:     deps.Now,
	})
}
