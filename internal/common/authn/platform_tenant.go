package authn

import (
	"context"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PlatformTenantFunc resolves the id of LeadKart's own tenant (slug "platform") from the database.
// "" with no error means no platform tenant is registered yet. A func type, not an interface: ports/
// never declares interfaces.
type PlatformTenantFunc func(ctx context.Context) (tenancy.ID, error)

type (
	platformResolverKey struct{}
	platformTenantKey   struct{}
)

// WithPlatformTenant returns ctx carrying the platform tenant's id, which [FactsFrom] reads.
func WithPlatformTenant(ctx context.Context, id tenancy.ID) context.Context {
	return context.WithValue(ctx, platformTenantKey{}, id)
}

// PlatformTenant installs the resolver on every request behind it. Wrap the whole mux, next to
// [TenantScope]. The id never comes from the request: the resolver reads the database. Only an
// authenticated request calls it ([RequireFreshStamp]), so health and public routes do not depend on it.
func PlatformTenant(resolve PlatformTenantFunc) func(http.Handler) http.Handler {
	if resolve == nil {
		panic("authn: PlatformTenant resolver required")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), platformResolverKey{}, resolve)))
		})
	}
}

// resolvePlatformTenant puts the resolver's answer on the request. A failed lookup is the caller's to
// refuse: an unknown platform tenant would be authorized as a company.
func resolvePlatformTenant(r *http.Request) (*http.Request, error) {
	resolve, ok := r.Context().Value(platformResolverKey{}).(PlatformTenantFunc)
	if !ok {
		return r, nil
	}
	id, err := resolve(r.Context())
	if err != nil {
		return nil, err
	}
	return r.WithContext(WithPlatformTenant(r.Context(), id)), nil
}

// platformTenantFor is the platform tenant's id for the caller: the resolved one when there is one,
// else the token's own tenant when its slug is the platform slug, else unknown (empty).
func platformTenantFor(ctx context.Context, tokenTenantID, tokenSlug string) tenancy.ID {
	if id, ok := ctx.Value(platformTenantKey{}).(tenancy.ID); ok && id != "" {
		return id
	}
	if tokenSlug == PlatformTenantSlug {
		return tenancy.ID(tokenTenantID)
	}
	return ""
}
