// alert_recipients.go — the Notifications ports of the alert addressees (stock, receivables,
// purchase), bound to Identity's ActiveHoldersOfHandler (who holds a permission) and CRM's
// LeadOwnerHandler (who owns a lead). Notifications cannot read the identity or CRM schema.
package bridges

import (
	"context"

	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// holdersOf asks Identity for the Active members holding any of the permissions.
func holdersOf(ctx context.Context, q identityquery.ActiveHoldersOfHandler, tenantID tenant.ID, permissions ...string) ([]membership.ID, error) {
	got, err := q.Handle(ctx, identityquery.ActiveHoldersOfQuery{TenantID: tenantID, Permissions: permissions})
	if err != nil {
		return nil, err
	}
	out := make([]membership.ID, len(got))
	for i, id := range got {
		out[i] = membership.ID(id)
	}
	return out, nil
}

// StockAlertRecipients binds the Notifications port of the stock alert addressees to Identity's holders.
type StockAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

// StockAlertRecipients satisfies the Notifications stock alert port: administrators and stock managers.
func (r StockAlertRecipients) StockAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Inventory.Stock.Manage)
}

// ReceivableAlertRecipients binds the Notifications port of the receivable alert addressees to Identity's
// holders of the receivables permissions and CRM's owner of a lead.
type ReceivableAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
	Leads   LeadOwner
}

// AccountsRecipients are the administrators and the holders of the credit and cheque permissions.
func (r ReceivableAlertRecipients) AccountsRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Orders.Credit.Manage, p.Orders.Cheques.Reconcile)
}

// LeadOwner is the member a customer lead is assigned to.
func (r ReceivableAlertRecipients) LeadOwner(ctx context.Context, tenantID tenant.ID, leadID string) (membership.ID, bool, error) {
	return r.Leads.OwnerOf(ctx, tenantID, leadID)
}

// PurchaseAlertRecipients binds the Notifications port of the purchase alert addressees to Identity's holders.
type PurchaseAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

// OrderAlertRecipients are the administrators and the readers of purchase orders.
func (r PurchaseAlertRecipients) OrderAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Purchase.Orders.Read)
}

// PaymentAlertRecipients are the administrators and the readers of supplier payments.
func (r PurchaseAlertRecipients) PaymentAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Purchase.Payments.Read)
}
