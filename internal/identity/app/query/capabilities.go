package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CapabilitiesView is the DB-enrichment for GET /v1/auth/me/capabilities.
// JWT-resident fields are projected by the HTTP layer; this struct holds
// the fields that require a DB lookup: Person profile + resolved Roles.
// Cache key includes security_stamp — stamp rotation (password change,
// role grant/revoke) invalidates automatically (ADR 0028 + 0042).
type CapabilitiesView struct {
	Email     string
	FirstName string
	LastName  string
	Roles     []CapabilityRoleView
}

// CapabilityRoleView is one resolved Role in the capabilities bundle.
type CapabilityRoleView struct {
	ID           string
	Name         string
	IsSuperAdmin bool
}

// GetCapabilitiesQuery resolves enrichment for one membership.
// SecurityStamp is from the JWT and used only as a cache-key component.
type GetCapabilitiesQuery struct {
	PersonID      person.ID
	MembershipID  membership.ID
	TenantID      tenant.ID
	SecurityStamp string
}

// GetCapabilitiesHandler is the un-cached resolver: two DB round-trips
// (Person.GetByID + RoleRepo.GetByIDs). Wrap with
// CachedGetCapabilitiesHandler at the composition root.
type GetCapabilitiesHandler struct {
	persons     person.Repository
	memberships membership.Repository
	roles       role.Repository
}

// NewGetCapabilitiesHandler wires the un-cached handler.
func NewGetCapabilitiesHandler(p person.Repository, m membership.Repository, r role.Repository) GetCapabilitiesHandler {
	if p == nil {
		panic("query: NewGetCapabilitiesHandler persons repository required")
	}
	if m == nil {
		panic("query: NewGetCapabilitiesHandler memberships repository required")
	}
	if r == nil {
		panic("query: NewGetCapabilitiesHandler roles repository required")
	}
	return GetCapabilitiesHandler{persons: p, memberships: m, roles: r}
}

// Handle resolves the enrichment for the supplied membership.
func (h GetCapabilitiesHandler) Handle(ctx context.Context, q GetCapabilitiesQuery) (CapabilitiesView, error) {
	if q.PersonID.IsZero() {
		return CapabilitiesView{}, errors.New("get_capabilities: person id required")
	}
	if q.MembershipID.IsZero() {
		return CapabilitiesView{}, errors.New("get_capabilities: membership id required")
	}
	if q.TenantID == "" {
		return CapabilitiesView{}, errors.New("get_capabilities: tenant id required")
	}

	p, err := h.persons.GetByID(ctx, q.PersonID)
	if err != nil {
		// Valid JWT but Person absent = data-integrity violation; surface
		// as error so operators see it in logs rather than silently empty.
		return CapabilitiesView{}, fmt.Errorf("get_capabilities: load person: %w", err)
	}

	m, err := h.memberships.GetByID(ctx, q.TenantID, q.MembershipID)
	if err != nil {
		return CapabilitiesView{}, fmt.Errorf("get_capabilities: load membership: %w", err)
	}

	roleIDs := m.RoleAssignments()
	var rolesViews []CapabilityRoleView
	if len(roleIDs) > 0 {
		roles, rerr := h.roles.GetByIDs(ctx, m.TenantID(), roleIDs)
		if rerr != nil {
			return CapabilitiesView{}, fmt.Errorf("get_capabilities: load roles: %w", rerr)
		}
		rolesViews = make([]CapabilityRoleView, 0, len(roles))
		for _, r := range roles {
			rolesViews = append(rolesViews, CapabilityRoleView{
				ID:           r.ID().String(),
				Name:         r.Name(),
				IsSuperAdmin: r.IsSuperAdmin(),
			})
		}
	}

	return CapabilitiesView{
		Email:     p.Email().String(),
		FirstName: p.FirstName(),
		LastName:  p.LastName(),
		Roles:     rolesViews,
	}, nil
}

// CachedGetCapabilitiesHandler is the cache-wrapped facade (ADR 0042).
// Keyed by (tenant_id, membership_id, security_stamp); stamp rotation
// is the invalidation mechanism — TTL is just a memory bound.
type CachedGetCapabilitiesHandler struct {
	facade *cache.Facade[capabilitiesCacheKey, CapabilitiesView]
}

// capabilitiesCacheKey scopes the cache entry to (tenant_id, membership_id,
// security_stamp). TenantID is explicit per ADR 0062 (no ctx-scope smuggling).
type capabilitiesCacheKey struct {
	TenantID      string
	MembershipID  string
	SecurityStamp string
}

// NewCachedGetCapabilitiesHandler builds the facade. On cache miss the
// factory reads the membership first (1 DB hit) to resolve PersonID,
// then delegates to the inner handler — same cost as un-cached.
// Cache hit ratio is high per ADR 0042 (same user hits this on every page load).
func NewCachedGetCapabilitiesHandler(inner GetCapabilitiesHandler, hc *cache.HybridCache, m membership.Repository) CachedGetCapabilitiesHandler {
	if hc == nil {
		panic("query: NewCachedGetCapabilitiesHandler hybrid cache required")
	}
	if m == nil {
		panic("query: NewCachedGetCapabilitiesHandler memberships repository required for factory")
	}
	facade := cache.NewFacade[capabilitiesCacheKey, CapabilitiesView](
		hc, "capabilities",
		func(k capabilitiesCacheKey) string {
			return "leadkart:capabilities:t=" + k.TenantID + ":m=" + k.MembershipID + ":s=" + k.SecurityStamp
		},
		func(ctx context.Context, k capabilitiesCacheKey) (CapabilitiesView, error) {
			// One DB hit per miss to resolve PersonID; TenantID explicit per ADR 0062.
			mem, err := m.GetByID(ctx, tenant.ID(k.TenantID), membership.ID(k.MembershipID))
			if err != nil {
				return CapabilitiesView{}, fmt.Errorf("capabilities cache factory: load membership: %w", err)
			}
			return inner.Handle(ctx, GetCapabilitiesQuery{
				PersonID:      mem.PersonID(),
				MembershipID:  mem.ID(),
				TenantID:      mem.TenantID(),
				SecurityStamp: k.SecurityStamp,
			})
		},
		cache.WithTTL(cache.CapabilitiesTTL()),
	)
	return CachedGetCapabilitiesHandler{facade: facade}
}

// Handle returns the cached enrichment. On miss the factory runs;
// on hit the cached view returns immediately.
func (h CachedGetCapabilitiesHandler) Handle(ctx context.Context, q GetCapabilitiesQuery) (CapabilitiesView, error) {
	return h.facade.Get(ctx, capabilitiesCacheKey{
		TenantID:      q.TenantID.String(),
		MembershipID:  q.MembershipID.String(),
		SecurityStamp: q.SecurityStamp,
	})
}

// ----- The caller's companies (ADR 0079) ---------------------------------------

// SignInCompanyLister lists the companies a person is Active in, each with their login's stamp,
// by the company's name (case-insensitive) then the membership id. Cross-tenant: the adapter
// reads under the platform scope.
type SignInCompanyLister interface {
	ListSignInCompanies(ctx context.Context, personID person.ID) ([]StampedCompany, error)
}

// SessionProofReader reads what a session's sign-in proved: the refresh family's proven set
// (ADR 0079 amendment). refreshtoken.Repository implements it.
type SessionProofReader interface {
	GetByID(ctx context.Context, id refreshtoken.FamilyID) (*refreshtoken.Family, error)
}

// GetMyCompaniesQuery is the signed-in person and the session (refresh family) asking.
type GetMyCompaniesQuery struct {
	PersonID person.ID
	Session  refreshtoken.FamilyID
}

// MyCompanyView is one company a session may switch to.
type MyCompanyView struct {
	MembershipID membership.ID
	TenantID     tenant.ID
	DisplayName  string
}

// GetMyCompaniesHandler answers the companies a signed-in person may switch to (ADR 0079 and its
// amendment): the ones they are Active in whose members may sign in now and whose login the
// session's sign-in proved, its stamp unchanged since, the current one included. Read fresh on
// every call (never from the capabilities cache): a company suspended, a membership switched off
// or a password reset a moment ago is not offered. A session that is gone offers none.
type GetMyCompaniesHandler struct {
	lister   SignInCompanyLister
	sessions SessionProofReader
}

// NewGetMyCompaniesHandler wires the handler.
func NewGetMyCompaniesHandler(l SignInCompanyLister, sessions SessionProofReader) GetMyCompaniesHandler {
	if l == nil || sessions == nil {
		panic("query: NewGetMyCompaniesHandler lister and sessions required")
	}
	return GetMyCompaniesHandler{lister: l, sessions: sessions}
}

// Handle answers the companies the session may switch to. See [GetMyCompaniesHandler].
func (h GetMyCompaniesHandler) Handle(ctx context.Context, q GetMyCompaniesQuery) ([]MyCompanyView, error) {
	personID, session := q.PersonID, q.Session
	if h.lister == nil || h.sessions == nil {
		return nil, errors.New("my companies: not wired")
	}
	f, err := h.sessions.GetByID(ctx, session)
	switch {
	case errors.Is(err, refreshtoken.ErrNotFound):
		return []MyCompanyView{}, nil
	case err != nil:
		return nil, fmt.Errorf("my companies: read the session: %w", err)
	case f.PersonID() != personID:
		return []MyCompanyView{}, nil
	}
	all, err := h.lister.ListSignInCompanies(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("my companies: %w", err)
	}
	var proven []signin.Company
	for _, c := range all {
		// The session's own company is proven by the session itself (review T15 M3: a role change
		// there rotates its login's stamp, and it must still be listed).
		if c.TenantID == f.TenantID() || f.Proves(c.MembershipID.String(), c.Stamp) {
			proven = append(proven, c.Company)
		}
	}
	open := signin.Open(proven)
	out := make([]MyCompanyView, len(open))
	for i, c := range open {
		out[i] = MyCompanyView{MembershipID: c.MembershipID, TenantID: c.TenantID, DisplayName: c.DisplayName}
	}
	return out, nil
}
