// alert_recipients.go — the Notifications ports of the alert addressees (stock, receivables,
// purchase), bound to the Identity read of who holds a permission and the CRM read of who owns a
// lead. Notifications cannot read the identity or CRM schema, so the reads are bound here.
package bridges

import (
	"context"

	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// StockAlertRecipients binds the Notifications port of the stock alert addressees
// to the Identity read of who holds a permission.
type StockAlertRecipients struct {
	Holders *identityadapters.PermissionHolderReader
}

// StockAlertRecipients satisfies the Notifications stock alert port: administrators and stock managers.
func (r StockAlertRecipients) StockAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.Holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Inventory.Stock.Manage})
}

// ReceivableAlertRecipients binds the Notifications port of the receivable alert addressees to the
// Identity read of who holds the receivables permissions and the CRM read of who owns a lead.
type ReceivableAlertRecipients struct {
	Holders *identityadapters.PermissionHolderReader
	Leads   LeadOwner
}

// AccountsRecipients are the administrators and the holders of the credit and cheque permissions.
func (r ReceivableAlertRecipients) AccountsRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.Holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Orders.Credit.Manage, p.Orders.Cheques.Reconcile})
}

// LeadOwner is the member a customer lead is assigned to.
func (r ReceivableAlertRecipients) LeadOwner(ctx context.Context, tenantID tenant.ID, leadID string) (membership.ID, bool, error) {
	return r.Leads.OwnerOf(ctx, tenantID, leadID)
}

// PurchaseAlertRecipients binds the Notifications port of the purchase alert addressees to the Identity
// read of who holds a permission.
type PurchaseAlertRecipients struct {
	Holders *identityadapters.PermissionHolderReader
}

// OrderAlertRecipients are the administrators and the readers of purchase orders.
func (r PurchaseAlertRecipients) OrderAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.Holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Purchase.Orders.Read})
}

// PaymentAlertRecipients are the administrators and the readers of supplier payments.
func (r PurchaseAlertRecipients) PaymentAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	p := permission.IdentityPermissions
	return r.Holders.ActiveMembershipsHoldingAny(ctx, tenantID, []string{p.Meta.TenantAdmin, p.Purchase.Payments.Read})
}
