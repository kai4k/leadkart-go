package bridges

import (
	"context"

	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OwnerDirectory binds CRM's owner match of imported customers (lane OW) to Identity's answers: the
// current members holding owner keys, the keys members hold, and the companies a person is a
// current member of (the fan-out of a staff email change). Identity owns the members and the rule
// (a member who left matches nothing); CRM only asks.
type OwnerDirectory struct {
	ByKeys  identityquery.CurrentMembersByOwnerKeysHandler
	KeysOf  identityquery.OwnerKeysOfMembersHandler
	Persons identityquery.CurrentMembershipsOfPersonHandler
}

var (
	_ crmcommand.OwnerDirectory         = OwnerDirectory{}
	_ crmcommand.PersonMembershipReader = OwnerDirectory{}
)

// MembersByOwnerKeys satisfies the CRM command.OwnerDirectory.
func (d OwnerDirectory) MembersByOwnerKeys(ctx context.Context, tenantID tenant.ID, keys crmlead.OwnerKeySet) (crmcommand.OwnerMatches, error) {
	m, err := d.ByKeys.Handle(ctx, identityquery.CurrentMembersByOwnerKeysQuery{TenantID: tenantID, Mobiles: keys.Mobiles, Emails: keys.Emails})
	if err != nil {
		return crmcommand.OwnerMatches{}, err
	}
	out := crmcommand.OwnerMatches{ByMobile: make(map[string]string, len(m.ByMobile)), ByEmail: make(map[string]string, len(m.ByEmail))}
	for k, id := range m.ByMobile {
		out.ByMobile[k] = id.String()
	}
	for k, id := range m.ByEmail {
		out.ByEmail[k] = id.String()
	}
	return out, nil
}

// OwnerKeysOf satisfies the CRM command.OwnerDirectory.
func (d OwnerDirectory) OwnerKeysOf(ctx context.Context, tenantID tenant.ID, members []string) (map[string]crmlead.OwnerKeys, error) {
	ids := make([]membership.ID, 0, len(members))
	for _, m := range members {
		ids = append(ids, membership.ID(m))
	}
	held, err := d.KeysOf.Handle(ctx, identityquery.OwnerKeysOfMembersQuery{TenantID: tenantID, Members: ids})
	if err != nil {
		return nil, err
	}
	out := make(map[string]crmlead.OwnerKeys, len(held))
	for id, k := range held {
		out[id.String()] = crmlead.OwnerKeys{Mobile: k.Mobile, Email: k.Email}
	}
	return out, nil
}

// CurrentMembershipsOf satisfies the CRM command.PersonMembershipReader.
func (d OwnerDirectory) CurrentMembershipsOf(ctx context.Context, personID string) (map[tenant.ID][]string, error) {
	byCompany, err := d.Persons.Handle(ctx, identityquery.CurrentMembershipsOfPersonQuery{PersonID: person.ID(personID)})
	if err != nil {
		return nil, err
	}
	out := make(map[tenant.ID][]string, len(byCompany))
	for tid, ms := range byCompany {
		for _, m := range ms {
			out[tid] = append(out[tid], m.String())
		}
	}
	return out, nil
}
