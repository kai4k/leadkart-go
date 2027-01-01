// wire_purchase.go — the Purchase module handed its real neighbours: what it asks of Inventory, company
// settings, Identity and the Import inbox goes through bridges (modules never import each other).
package host

import (
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/host/bridges"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchaseservice "github.com/leadkart/leadkart-go/internal/purchase/service"
)

// WirePurchase wires the Purchase module ([purchaseservice.NewApplication]).
func WirePurchase(deps Deps) purchaseapp.Application {
	tx, now := deps.Tx, deps.Now
	return purchaseservice.NewApplication(deps.Pool, tx, now, purchaseservice.Neighbours{
		Products:   bridges.NewPurchaseProducts(tx),
		Judge:      bridges.NewPurchaseReceiptJudge(tx, now),
		Quarantine: bridges.NewPurchaseQuarantine(tx, now),
		LowStock:   bridges.NewPurchaseLowStock(tx),
		Company:    bridges.NewPurchaseCompany(tx),
		Seller:     bridges.NewPurchaseSeller(tx),
		Members:    bridges.NewMemberNames(tx),
		HeldRows:   deps.HeldRows,
		Log:        slog.Default(),
	})
}
