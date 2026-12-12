package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// MemberNames binds Orders' approval reads (who asked, who decided) to Identity's name resolution. A
// leaver's name still resolves. Identity answers at most [identityquery.MaxMemberNames] ids a call, so a
// longer list is asked in slices.
type MemberNames struct {
	Query identityquery.ResolveMemberNamesHandler
}

var _ ordersquery.MemberNameReader = MemberNames{}

// MemberNames answers each membership id's display name; an id the company does not have is absent.
func (b MemberNames) MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for from := 0; from < len(ids); from += identityquery.MaxMemberNames {
		batch := ids[from:min(from+identityquery.MaxMemberNames, len(ids))]
		asked := make([]membership.ID, len(batch))
		for i, id := range batch {
			asked[i] = membership.ID(id)
		}
		got, err := b.Query.Handle(ctx, identityquery.ResolveMemberNamesQuery{TenantID: tenant.ID(tenantID), IDs: asked})
		if err != nil {
			return nil, err
		}
		for _, n := range got {
			out[n.ID] = n.DisplayName
		}
	}
	return out, nil
}
