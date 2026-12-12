package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
)

// MemberNames binds Orders' approval reads (who asked, who decided) to Identity's member directory,
// one call per page. A leaver's name still resolves.
type MemberNames struct {
	Identity homequery.IdentityReader
}

// MemberNames answers each membership id's display name.
func (b MemberNames) MemberNames(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]string, error) {
	got, err := b.Identity.MemberNames(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(got))
	for id, m := range got {
		out[id] = m.Name
	}
	return out, nil
}
