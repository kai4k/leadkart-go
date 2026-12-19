package ports

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// resolveScope is how far into the company's leads the caller reads documents of kind e. A kind
// without a lead scope covers the whole company.
func resolveScope(ctx context.Context, team app.TeamReader, e kind.Entry) (leadscope.Scope, error) {
	if e.LeadScope == (leadscope.Perms{}) {
		return leadscope.Resolve(leadscope.Input{All: true}, nil), nil
	}
	return authn.ResolveLeadScope(ctx, team, e.LeadScope)
}
