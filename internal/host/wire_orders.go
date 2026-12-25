// wire_orders.go — Orders over its real neighbours. The module's own wiring is internal/orders/service.

package host

import (
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/host/bridges"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	ordersservice "github.com/leadkart/leadkart-go/internal/orders/service"
)

func orders(deps Deps) (ordersservice.Platform, ordersservice.Neighbours) {
	log := deps.Log
	if log == nil { // a fixture built without a logger
		log = slog.Default()
	}
	return ordersservice.Platform{Pool: deps.Pool, Tx: deps.Tx, Now: deps.Now, Log: log},
		bridges.NewOrdersNeighbours(deps.Tx, deps.Now, NewProductionHierarchyReader(deps.Tx), deps.HeldRows)
}

// wireOrdersApprovalReads is Orders' discount and write-off request reads, for the Home's approvals window.
func wireOrdersApprovalReads(deps Deps) ordersquery.ApprovalReads {
	return ordersservice.NewApprovalReads(orders(deps))
}

// wireOrdersTargets is Orders' targets board, for the Analytics scorecards' sales targets.
func wireOrdersTargets(deps Deps) ordersquery.GetTargetsHandler {
	return ordersservice.NewTargetsBoard(orders(deps))
}

// WireOrders wires Orders, its workbook kinds included.
func WireOrders(deps Deps) ordersapp.Application {
	return ordersservice.NewApplication(orders(deps))
}
