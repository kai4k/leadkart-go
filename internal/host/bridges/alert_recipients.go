// alert_recipients.go — the Notifications ports of the alert addressees (stock, receivables,
// purchase), bound to Identity's ActiveHoldersOfHandler (who holds a permission) and CRM's
// LeadOwnerHandler (who owns a lead). Notifications cannot read the identity or CRM schema.
package bridges

import (
	"context"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// holdersOf asks Identity for the Active members holding any of the permissions.
func holdersOf(ctx context.Context, q identityquery.ActiveHoldersOfHandler, tenantID tenancy.ID, permissions ...string) ([]memberid.ID, error) {
	got, err := q.Handle(ctx, identityquery.ActiveHoldersOfQuery{TenantID: tenantID, Permissions: permissions})
	if err != nil {
		return nil, err
	}
	out := make([]memberid.ID, len(got))
	for i, id := range got {
		out[i] = memberid.ID(id)
	}
	return out, nil
}

// StockAlertRecipients binds the Notifications port of the stock alert addressees to Identity's holders.
type StockAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

// StockAlertRecipients satisfies the Notifications stock alert port: administrators and stock managers.
func (r StockAlertRecipients) StockAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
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
func (r ReceivableAlertRecipients) AccountsRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Orders.Credit.Manage, p.Orders.Cheques.Reconcile)
}

// LeadOwner is the member a customer lead is assigned to.
func (r ReceivableAlertRecipients) LeadOwner(ctx context.Context, tenantID tenancy.ID, leadID string) (memberid.ID, bool, error) {
	return r.Leads.OwnerOf(ctx, tenantID, leadID)
}

// PurchaseAlertRecipients binds the Notifications port of the purchase alert addressees to Identity's holders.
type PurchaseAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

// OrderAlertRecipients are the administrators and the readers of purchase orders.
func (r PurchaseAlertRecipients) OrderAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Purchase.Orders.Read)
}

// PaymentAlertRecipients are the administrators and the readers of supplier payments.
func (r PurchaseAlertRecipients) PaymentAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Purchase.Payments.Read)
}

// JobWorkAlertRecipients are the administrators and the readers of job work.
func (r PurchaseAlertRecipients) JobWorkAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Purchase.JobWork.Read)
}

// ActiveMembers binds Notifications' "can this person be told" to Identity's IsActiveMemberHandler: only an Active
// member is, never one who left or was switched off.
type ActiveMembers struct {
	Query identityquery.IsActiveMemberHandler
}

var _ notificationscommand.ActiveMemberChecker = ActiveMembers{}

// IsActive satisfies the Notifications port.
func (a ActiveMembers) IsActive(ctx context.Context, tenantID tenancy.ID, member memberid.ID) (bool, error) {
	return a.Query.Handle(ctx, identityquery.IsActiveMemberQuery{TenantID: tenantID, Member: member})
}

// LeadConvertedRecipients binds the Notifications port of who is told a lead converted to CRM's owner of the lead
// and Identity's reporting tree: the owner, and the owner's direct manager above them, each only while Active, never
// the one who converted it, never twice.
type LeadConvertedRecipients struct {
	Owners interface {
		OwnerOf(ctx context.Context, tenantID tenancy.ID, leadID string) (memberid.ID, bool, error)
	}
	Managers interface {
		Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]hierarchy.Node, error)
	}
	Active notificationscommand.ActiveMemberChecker
}

var _ notificationscommand.LeadConvertedRecipientResolver = LeadConvertedRecipients{}

// LeadConvertedRecipients satisfies the Notifications port.
func (r LeadConvertedRecipients) LeadConvertedRecipients(ctx context.Context, tenantID tenancy.ID, leadID string, convertedBy memberid.ID) ([]memberid.ID, error) {
	owner, ok, err := r.Owners.OwnerOf(ctx, tenantID, leadID)
	if err != nil || !ok {
		return nil, err // a lead nobody owns tells nobody
	}
	var out []memberid.ID
	add := func(m memberid.ID) error {
		if m == convertedBy || slices.Contains(out, m) {
			return nil
		}
		active, err := r.Active.IsActive(ctx, tenantID, m)
		if err != nil {
			return err
		}
		if active {
			out = append(out, m)
		}
		return nil
	}
	if err := add(owner); err != nil {
		return nil, err
	}
	above, err := r.Managers.Ancestors(ctx, tenancy.ID(tenantID.String()), owner.String())
	if err != nil {
		return nil, err
	}
	if len(above) > 0 && !above[0].Left { // the direct manager only: the next one up is not told in their stead
		if err := add(memberid.ID(above[0].ID)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MarketplaceAlertRecipients binds the Notifications port of the lead allowance alert addressees to Identity's holders.
type MarketplaceAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

var _ notificationscommand.MarketplaceAlertRecipientResolver = MarketplaceAlertRecipients{}

// MarketplaceAlertRecipients are the administrators (who hold every permission by implication) and the holders of
// marketplace.leads.purchase.
func (r MarketplaceAlertRecipients) MarketplaceAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Marketplace.Leads.Purchase)
}

// CompanyAlertRecipients binds the Notifications ports of the new-lead and drug-licence addressees to
// Identity's holders.
type CompanyAlertRecipients struct {
	Holders identityquery.ActiveHoldersOfHandler
}

// LeadAssigners are the administrators and the members who assign leads.
func (r CompanyAlertRecipients) LeadAssigners(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Crm.Leads.Assign)
}

// CompanyAdmins are the administrators and the members who may change the company's details.
func (r CompanyAlertRecipients) CompanyAdmins(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error) {
	p := permission.IdentityPermissions
	return holdersOf(ctx, r.Holders, tenantID, p.Meta.TenantAdmin, p.Tenants.Update)
}
