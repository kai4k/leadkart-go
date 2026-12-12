// targets.go — the sales targets' (Orders) reads of other modules: the people of the tree with their
// rank (Identity), who sells (Identity's holders and CRM's lead owners) and the product names
// (Inventory). The rank is Identity's; nothing here computes it.
package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// TargetPeople answers targetplan.MemberLister: the members and their rank from Identity's
// TargetPeopleHandler; who sells from Identity's holders of crm.leads.manage and CRM's lead owners.
type TargetPeople struct {
	People  identityquery.TargetPeopleHandler
	Holders identityquery.ActiveHoldersOfHandler
	Owners  crmquery.LeadOwnersAmongHandler
}

var _ targetplan.MemberLister = TargetPeople{}

// Members satisfies targetplan.MemberLister.
func (b TargetPeople) Members(ctx context.Context, tenantID tenant.ID, ids []string, all bool) ([]targetplan.Member, error) {
	asked := make([]membership.ID, len(ids))
	for i, id := range ids {
		asked[i] = membership.ID(id)
	}
	got, err := b.People.Handle(ctx, identityquery.TargetPeopleQuery{TenantID: tenantID, IDs: asked, All: all})
	if err != nil {
		return nil, err
	}
	out := make([]targetplan.Member, len(got))
	for i, p := range got {
		out[i] = targetplan.Member{
			MembershipID: p.MembershipID.String(), PersonID: p.PersonID.String(), Name: p.Name, Active: p.Active,
			ReportsTo: p.ReportsTo.String(), Rank: p.Rank,
		}
	}
	return out, nil
}

// Sellers satisfies targetplan.MemberLister: the members whose roles hold crm.leads.manage (one read of
// the company's holders), then, of the others, those a lead is assigned to now (one probe). Two reads
// whatever the number of members.
func (b TargetPeople) Sellers(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	holders, err := b.Holders.Handle(ctx, identityquery.ActiveHoldersOfQuery{TenantID: tenantID, Permissions: []string{permission.IdentityPermissions.Crm.Leads.Manage}})
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(holders))
	for _, h := range holders {
		held[h] = true
	}
	var rest []string
	for _, id := range ids {
		if held[id] {
			out[id] = true
		} else {
			rest = append(rest, id)
		}
	}
	owning, err := b.Owners.Handle(ctx, crmquery.LeadOwnersAmongQuery{TenantID: tenantID, Members: rest})
	if err != nil {
		return nil, err
	}
	for id := range owning {
		out[id] = true
	}
	return out, nil
}

// TargetProducts answers targetplan.Products from Inventory's ProductNamesHandler.
type TargetProducts struct {
	Query inventoryquery.ProductNamesHandler
}

var _ targetplan.Products = TargetProducts{}

// ProductNames satisfies targetplan.Products.
func (b TargetProducts) ProductNames(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]string, error) {
	got, err := b.Query.Handle(ctx, inventoryquery.ProductNamesQuery{TenantID: tenantID, IDs: ids})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(got))
	for id, n := range got {
		out[id] = n.Name
	}
	return out, nil
}

// ActiveProducts satisfies targetplan.Products.
func (b TargetProducts) ActiveProducts(ctx context.Context, tenantID tenant.ID, ids []string) (map[string]bool, error) {
	got, err := b.Query.Handle(ctx, inventoryquery.ProductNamesQuery{TenantID: tenantID, IDs: ids, ActiveOnly: true})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(got))
	for id := range got {
		out[id] = true
	}
	return out, nil
}

// HomeTargets answers homequery.TargetCounter with Orders' count of the members still without a
// target (the same people and reach the targets grid uses).
type HomeTargets struct {
	Count ordersquery.CountTargetsToSetHandler
}

var _ homequery.TargetCounter = HomeTargets{}

// ToSet satisfies homequery.TargetCounter.
func (h HomeTargets) ToSet(ctx context.Context, tenantID tenancy.ID, reach leadscope.Reach, period string) (int64, error) {
	return h.Count.Handle(ctx, ordersquery.CountTargetsToSetQuery{TenantID: tenant.ID(tenantID), Reach: reach, Period: period})
}
