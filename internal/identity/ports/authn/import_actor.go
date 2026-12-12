package authn

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// ImportActor is who lands a bulk import's rows in the effective company (bulkimport.Actor, ADR 0080,
// preflight H1): the caller's membership there ([ActorMembershipID]), or, for LeadKart staff importing
// through an impersonation session (their membership is the platform's), the operator person. False
// without claims or when the ids do not parse: the caller answers 401.
func ImportActor(ctx context.Context) (bulkimport.Actor, bool) {
	c, ok := ClaimsFromContext(ctx)
	if !ok || c == nil {
		return bulkimport.Actor{}, false
	}
	if m := ActorMembershipID(ctx); m != "" {
		id, err := uuid.Parse(m)
		return bulkimport.Actor{MembershipID: id}, err == nil
	}
	p, err := uuid.Parse(operatorPerson(c).String())
	if err != nil || p == uuid.Nil {
		return bulkimport.Actor{}, false
	}
	return bulkimport.Actor{OperatorPersonID: p}, true
}

// ImportCaller is the company a bulk import chunk lands in and its author (bulkimporthttp.Caller): the
// effective company ([EffectiveTenantID]) and [ImportActor]. False when the request carries either
// not: the route answers 401.
func ImportCaller(ctx context.Context) (tenancy.ID, bulkimport.Actor, bool) {
	tid, ok := EffectiveTenantID(ctx)
	if !ok || tid == "" {
		return "", bulkimport.Actor{}, false
	}
	actor, ok := ImportActor(ctx)
	if !ok {
		return "", bulkimport.Actor{}, false
	}
	return tenancy.ID(tid), actor, true
}

// importPermission is the permission that imports each per-row kind (design 2026-12-12 D5): the module's
// own import permission, the one the kind's bulk route is gated by.
var importPermission = map[bulkimport.Kind]string{
	bulkimport.KindUsers:              permission.IdentityPermissions.Users.Import,
	bulkimport.KindSuppliers:          permission.IdentityPermissions.Purchase.Suppliers.Import,
	bulkimport.KindProducts:           permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindBatches:            permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindCustomers:          permission.IdentityPermissions.Crm.Customers.Import,
	bulkimport.KindCustomerAccounts:   permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningReceivables: permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningPayables:    permission.IdentityPermissions.Purchase.Suppliers.Import,
}

// ImportableKinds are the kinds the caller on ctx may import, in [bulkimport.Kinds] order: the cascade
// of a retry releases the rows waiting on what it lands only for these (design §4.2.3). Empty without
// claims.
func ImportableKinds(ctx context.Context) []bulkimport.Kind {
	var out []bulkimport.Kind
	for _, k := range bulkimport.Kinds() {
		if perm, ok := importPermission[k]; ok && Satisfies(ctx, perm) {
			out = append(out, k)
		}
	}
	return out
}
