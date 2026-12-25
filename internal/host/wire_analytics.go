// wire_analytics.go — the composition root of the Analytics module (rep activity, scorecards).

package host

import (
	"context"

	analyticsapp "github.com/leadkart/leadkart-go/internal/analytics/app"
	analyticsservice "github.com/leadkart/leadkart-go/internal/analytics/service"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// WireAnalytics wires the Analytics module over its real neighbours.
func WireAnalytics(deps Deps) analyticsapp.Application {
	policy := ordersadapters.NewPolicyReplicaRepository(deps.Pool, deps.Tx)
	return analyticsservice.NewApplication(deps.Pool, deps.Tx, analyticsservice.Neighbours{
		Team:    NewProductionHierarchyReader(deps.Tx),
		Members: bridges.NewActivityMembers(deps.Tx),
		Offset:  bridges.CrmBusinessDay{Policy: policy}.OffsetMinutes,
		Now:     deps.Now,
		Sellers: bridges.NewTargetPeople(deps.Tx).Sellers,
		Basis: func(ctx context.Context, tenantID tenancy.ID) (string, error) {
			v, err := policy.ReadPolicy(ctx, tenantID)
			// policy-reads: targets.basis
			return v.Policy.Targets.Basis, err
		},
		SalesTargets: bridges.ActivitySalesTargets(wireOrdersTargets(deps)),
	})
}
