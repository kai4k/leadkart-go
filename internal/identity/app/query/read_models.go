package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The read models the query handlers read through. Each lists only what its handlers call; the
// PG repositories satisfy them structurally, and a handler never sees a write method.

// PersonReader reads one person.
type PersonReader interface {
	GetByID(ctx context.Context, id person.ID) (*person.Person, error)
}

// PersonByEmailReader reads one person by sign-in email.
type PersonByEmailReader interface {
	GetByEmail(ctx context.Context, e email.Address) (*person.Person, error)
}

// PersonBatchReader reads several persons in one query.
type PersonBatchReader interface {
	GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error)
}

// MemberReader reads one member of a company.
type MemberReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*membership.Membership, error)
}

// PersonMembershipsReader lists every membership of a person, in any company.
type PersonMembershipsReader interface {
	ListAllForPerson(ctx context.Context, personID person.ID) ([]*membership.Membership, error)
}

// MemberListReader lists a company's members.
type MemberListReader interface {
	ListForTenant(ctx context.Context, tenantID tenancy.ID) ([]*membership.Membership, error)
}

// MemberPageReadModel is the keyset pages of a company's members, by status or by a filter.
type MemberPageReadModel interface {
	ListForTenantPageByStatus(ctx context.Context, tenantID tenancy.ID, filter membership.StatusFilter, beforeJoinedAt time.Time, beforeID string, limit int) ([]*membership.Membership, error)
	ListForTenantPageFiltered(ctx context.Context, tenantID tenancy.ID, f membership.ListFilter, beforeJoinedAt time.Time, beforeID string, limit int) ([]*membership.Membership, error)
}

// MemberCountReader counts a company's members by status.
type MemberCountReader interface {
	CountByStatus(ctx context.Context, tenantID tenancy.ID) (membership.StatusCounts, error)
}

// RoleReader reads one role of a company.
type RoleReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id role.ID) (*role.Role, error)
}

// RolesByIDsReader reads live roles by id.
type RolesByIDsReader interface {
	GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []role.ID) ([]*role.Role, error)
}

// RolesIncludingInactiveReader reads roles by id, switched-off ones included.
type RolesIncludingInactiveReader interface {
	GetByIDsIncludingInactive(ctx context.Context, tenantID tenancy.ID, ids []role.ID) ([]*role.Role, error)
}

// RoleListReader lists a company's roles.
type RoleListReader interface {
	ListByTenant(ctx context.Context, tenantID tenancy.ID) ([]*role.Role, error)
}

// RoleParentReader reads the active hierarchy edge above a role.
type RoleParentReader interface {
	GetActiveByChild(ctx context.Context, tenantID tenancy.ID, childRoleID role.ID) (*rolehierarchy.Edge, error)
}

// CompanyBySlugReader reads one company by slug.
type CompanyBySlugReader interface {
	GetBySlug(ctx context.Context, s slug.Slug) (*tenant.Tenant, error)
}

// CompanyPageReadModel is the operator's companies list: a keyset page, a lookup by slug and the
// counts by status.
type CompanyPageReadModel interface {
	CompanyBySlugReader
	ListPage(ctx context.Context, f tenant.PageFilter, beforeCreatedAt time.Time, beforeID string, limit int) ([]*tenant.Tenant, error)
	CountByStatus(ctx context.Context) (tenant.StatusCounts, error)
}

// PreferenceReader reads a person's look settings.
type PreferenceReader interface {
	GetByPersonID(ctx context.Context, id preference.PersonID) (*preference.Preferences, error)
}

// ActiveSessionReader lists a person's active refresh-token families.
type ActiveSessionReader interface {
	ListActiveForPerson(ctx context.Context, personID person.ID) ([]*refreshtoken.Family, error)
}

// EmailChangeRequestReader reads one email-change request.
type EmailChangeRequestReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id emailchange.ID) (*emailchange.Request, error)
}

// EmailChangeHistoryReader pages a requester's email-change requests.
type EmailChangeHistoryReader interface {
	ListByRequester(ctx context.Context, tenantID tenancy.ID, requester memberid.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error)
}

// PermissionRequestReader reads one permission request.
type PermissionRequestReader interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id permissionrequest.ID) (*permissionrequest.Request, error)
}

// PermissionRequestHistoryReader pages a requester's permission requests.
type PermissionRequestHistoryReader interface {
	ListByRequester(ctx context.Context, tenantID tenancy.ID, requester memberid.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*permissionrequest.Request], error)
}

// HandoverRequestReadModel is the pending permission requests a hand-over preview counts.
type HandoverRequestReadModel interface {
	ListOldestPending(ctx context.Context, tenantID tenancy.ID, filter permissionrequest.PendingFilter, rows, window int) (permissionrequest.OldestPending, error)
	GetPendingForMembership(ctx context.Context, tenantID tenancy.ID, m memberid.ID) ([]*permissionrequest.Request, error)
}
