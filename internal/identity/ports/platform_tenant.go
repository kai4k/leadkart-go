package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// NewPlatformTenantResolver adapts the GetTenantBySlug query to authn.PlatformTenantFunc: the id of the
// tenant whose slug is "platform", read from the database. The platform tenant's id never changes, so a
// found id is cached for the life of the process. Not found is not cached (the tenant may be created
// after start-up) and answers ""; any other lookup failure is logged and returned.
func NewPlatformTenantResolver(log *slog.Logger, a app.Application) authn.PlatformTenantFunc {
	var cached atomic.Pointer[tenancy.ID]
	return func(ctx context.Context) (tenancy.ID, error) {
		if id := cached.Load(); id != nil {
			return *id, nil
		}
		s, err := slug.New(tenancy.PlatformSlug)
		if err != nil {
			return "", fmt.Errorf("platform tenant slug: %w", err)
		}
		v, err := a.Queries.GetTenantBySlug.Handle(ctx, query.GetTenantBySlugQuery{Slug: s})
		if errors.Is(err, tenant.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			log.WarnContext(ctx, "platform tenant lookup failed", "err", err)
			return "", fmt.Errorf("platform tenant lookup: %w", err)
		}
		id := tenancy.ID(v.ID)
		cached.Store(&id)
		return id, nil
	}
}
