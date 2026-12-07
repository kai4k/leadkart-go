package membership

import (
	"context"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrNotFound is returned by Repository read methods when no Membership matches.
var ErrNotFound = errs.New(errs.KindNotFound, "membership", "membership not found")

// ErrLeft refuses SwitchOff and Activate on a member who has left (ADR 0079): the way back is
// Reactivate.
var ErrLeft = errs.New(errs.KindConflict, "membership", "the member has left; reactivate them")

// ErrNotLeft refuses Reactivate on a switched-off (Inactive) member (ADR 0079): the way back is
// Activate.
var ErrNotLeft = errs.New(errs.KindConflict, "membership", "the member has not left; activate them")

// ErrAlreadyMember is returned when a caller attempts to create a Membership for a Person
// who already has one in that tenant, in any status (re-review 2 OOS-A): the way back for a
// former member is a reactivation. The unique index uq_memberships_person_tenant is the
// authoritative enforcement; the adapter surfaces its violation as this error.
var ErrAlreadyMember = errs.New(errs.KindConflict, "membership", "person already has a membership in this tenant")

// MemberByEmail is a membership of a tenant with the email of the person behind it (the bulk
// import's duplicate check: an email already a member of THIS company, any status).
type MemberByEmail struct {
	Email      email.Address
	Membership *Membership
}

// Ref names one Membership of a Person: its id, its tenant and its status.
type Ref struct {
	ID       ID
	TenantID tenant.ID
	Status   Status
}

// RefOf is m's [Ref].
func RefOf(m *Membership) Ref { return Ref{ID: m.ID(), TenantID: m.TenantID(), Status: m.Status()} }

// CurrentElsewhere reports whether refs hold a CURRENT membership (Active or Inactive, never Left)
// in a company other than t (owner decision 2026-12-08, review C1(a) and M9): the person is still
// with that company, so the one login they share is that company's too. It is the one predicate of
// every check that guards a credential, an email or a security stamp a company would change: such a
// person keeps their login when a company joins or activates them, and no company admin resets,
// re-issues or re-addresses it (only the person, or LeadKart staff).
func CurrentElsewhere(refs []Ref, t tenant.ID) bool {
	return slices.ContainsFunc(refs, func(r Ref) bool { return r.TenantID != t && r.Status.IsCurrent() })
}

// CurrentIn reports whether refs hold a current membership (Active or Inactive) in t: the
// person is still with that company. LeadKart staff are the current members of the platform
// tenant, whose emails no company attaches (owner decision 2026-12-08).
func CurrentIn(refs []Ref, t tenant.ID) bool {
	return slices.ContainsFunc(refs, func(r Ref) bool { return r.TenantID == t && r.Status.IsCurrent() })
}

// ActiveElsewhere reports whether refs hold an ACTIVE membership in a company other than t: the
// person signs in there. Only a departure asks it (whether the person-wide temporary password stays
// usable); every credential guard asks [CurrentElsewhere].
func ActiveElsewhere(refs []Ref, t tenant.ID) bool {
	return slices.ContainsFunc(refs, func(r Ref) bool { return r.TenantID != t && r.Status == StatusActive })
}

// Repository persists Membership aggregates.
//
// Membership IS tenant-scoped — RLS policies on `identity.tenant_memberships`
// (per ADR 0006) restrict reads to the current tenant's membership rows.
// Cross-tenant resolution for the login path lives in
// [command.AuthRouter] (a separate concern that JOINs persons +
// tenant_memberships in one indexed roundtrip — current canon over
// the legacy denormalised auth_routing-table approach).
// A Person may be Active in several tenants at once (ADR 0079): the
// cross-tenant reads here list them ([Repository.ListActiveForPerson]) or
// answer the one of a given tenant ([Repository.GetActiveForPersonInTenant]).
type Repository interface {
	// Add persists a brand-new Membership from [New]. Returns
	// [ErrAlreadyMember] if the PersonID already has a Membership in the
	// tenant, in any status. The aggregate carries TenantID — no explicit
	// parameter needed.
	Add(ctx context.Context, m *Membership) error

	// AddMany persists brand-new Memberships of ONE tenant from [NewImported] (a bulk import's
	// chunk): the rows and their role assignments, one multi-row statement each, in the
	// caller's unit of work. Imported memberships carry no domain events, so none are drained.
	// Returns [ErrAlreadyMember] (and writes nothing) when any person already has a membership
	// in the tenant, in any status (uq_memberships_person_tenant). Every membership must belong
	// to tenantID. A membership carrying events, a profile or permission overrides is refused
	// (this path would lose them).
	AddMany(ctx context.Context, tenantID tenant.ID, ms []*Membership) error

	// ListByEmails returns the memberships of tenantID (any status) whose person has one of the
	// emails, with that email; an email with no membership in the tenant is absent. The tenant is
	// an explicit predicate of the read, not only row-level security: the import's unit of work
	// runs under the platform scope, where row-level security is bypassed.
	ListByEmails(ctx context.Context, tenantID tenant.ID, es []email.Address) ([]MemberByEmail, error)

	// ListCurrentRefsForPersons returns, for each person who is a current (Active or Inactive)
	// member of some tenant, those memberships (one statement over every person, ordered by
	// tenant); a person current nowhere is absent. Cross-tenant read under the platform scope.
	// The bulk import refuses a LeadKart staff row on it and warns person_existed for a person who
	// keeps their login (owner decision 2026-12-08).
	ListCurrentRefsForPersons(ctx context.Context, personIDs []person.ID) (map[person.ID][]Ref, error)

	// UpdateByID loads, mutates via updateFn, persists, drains events.
	// Per ADR 0004 + TDL Sep 2024 UpdateFn pattern. Per ADR 0062 the
	// tenantID is an explicit parameter — the SQL adapter binds it
	// onto the tx GUC for RLS; the fake filters by it for parity.
	// Returns [ErrNotFound] if the Membership doesn't exist OR exists
	// in a different tenant scope (RLS-hidden — same observable
	// behaviour as truly missing).
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, updateFn func(*Membership) (bool, error)) error

	// GetByID returns the Membership or [ErrNotFound]. Per ADR 0062
	// tenantID is an explicit parameter — the SQL adapter binds it
	// onto the tx GUC for RLS; the fake filters by it for parity.
	// Returns [ErrNotFound] when the row exists in a different tenant.
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*Membership, error)

	// GetActiveForPersonInTenant returns the Person's Active Membership in
	// tenantID, fully hydrated, or [ErrNotFound] when they hold none there
	// (none at all, or Inactive or Left). Runs under the tenant's scope. Backs
	// the refresh of a session, which stays in its family's tenant.
	GetActiveForPersonInTenant(ctx context.Context, tenantID tenant.ID, personID person.ID) (*Membership, error)

	// ListActiveForPerson returns every Active Membership the Person holds
	// across ALL tenants, fully hydrated, ordered by tenant id; empty (not
	// [ErrNotFound]) when there is none. Cross-tenant read under the platform
	// scope, backed by the partial index idx_memberships_person_active.
	ListActiveForPerson(ctx context.Context, personID person.ID) ([]*Membership, error)

	// ListForTenant returns all Memberships under the current tenant scope.
	// Used by tenant admin UIs ("manage users").
	ListForTenant(ctx context.Context, tenantID tenant.ID) ([]*Membership, error)

	// ListForTenantPage returns the next keyset-paginated slice of ACTIVE
	// Memberships under the current tenant scope, per ADR 0038.
	//
	// Cursor semantics: (beforeJoinedAt, beforeID) is the previous-page
	// boundary. First page supplies sentinels — a future timestamp +
	// the all-ones UUID — so the tuple comparison admits every row.
	//
	// limit MUST be the caller's desired page_size + 1 (the "peek one
	// extra" trick from ADR 0038); the caller drops the extra row when
	// present + uses it to set next_cursor.
	//
	// Returns only Memberships with status='active' — matches the
	// partial composite index idx_memberships_tenant_active_joined.
	// The other statuses read through [Repository.ListForTenantPageByStatus].
	//
	// Primitive types here (time.Time + string + int) keep the domain
	// layer free of pagination-package coupling per ADR 0002. The
	// application-layer query handler is responsible for cursor
	// encode/decode + sentinel construction.
	ListForTenantPage(ctx context.Context, tenantID tenant.ID, beforeJoinedAt time.Time, beforeID string, limit int) ([]*Membership, error)

	// ListForTenantPageByStatus is ListForTenantPage for any [StatusFilter]:
	// FilterActive is exactly ListForTenantPage (same index), FilterInactive the
	// switched-off members, FilterLeft those who left, FilterAll every status. Same keyset cursor, order
	// (joined_at DESC, id DESC) and peek-one-extra limit.
	ListForTenantPageByStatus(ctx context.Context, tenantID tenant.ID, filter StatusFilter, beforeJoinedAt time.Time, beforeID string, limit int) ([]*Membership, error)

	// ListForTenantPageFiltered is ListForTenantPageByStatus narrowed by [ListFilter] (direct
	// reports of one member, no manager or an inactive one, holders of one role): the same keyset
	// cursor, order (joined_at DESC, id DESC) and peek-one-extra limit. The filters combine with
	// AND and apply to every status the listing allows. The members list's flags (ADR 0076 L8).
	ListForTenantPageFiltered(ctx context.Context, tenantID tenant.ID, f ListFilter, beforeJoinedAt time.Time, beforeID string, limit int) ([]*Membership, error)

	// CountByStatus returns how many Memberships the tenant has in each status
	// (the counts behind the users list's status chips).
	CountByStatus(ctx context.Context, tenantID tenant.ID) (StatusCounts, error)

	// ListAllForPerson returns every Membership (Active + Inactive) the
	// supplied Person holds across ALL tenants. Cross-tenant read —
	// platform-only path. Used by:
	//   - Platform operator "show all of this user's tenants" UI
	//   - Person-level cascades (global suspend) where the
	//     handler needs to enumerate the affected memberships before
	//     dispatching per-tenant fanout events.
	//
	// Implementation: backed by the cross-tenant ListMembershipsForPerson
	// query under the platform scope (RLS bypassed). Returns an empty slice
	// (not ErrNotFound) when the Person has no Memberships.
	ListAllForPerson(ctx context.Context, personID person.ID) ([]*Membership, error)

	// ListCurrentRefsForPersonInTx returns the id, tenant and status of every
	// CURRENT (Active or Inactive) Membership the Person holds across ALL
	// tenants, ordered by tenant, read ON
	// THE CALLER'S UNIT OF WORK: it never takes a connection of its own, and it
	// refuses to run when ctx carries no transaction. Whatever scope that unit
	// of work has (one tenant's, or the platform's), it has the same scope when
	// this returns.
	//
	// It exists for TWO callers, the person change guard and the join of an
	// existing person (re-review 3 N1): each re-reads the person's memberships
	// while it holds a tenant authority lock and the person row, and a read that
	// asked the pool for a second connection there stalls the API for every
	// tenant once the pool's other connections are held by requests waiting on
	// those locks. A fitness test pins that nothing else calls it; every other
	// cross-tenant read uses [Repository.ListAllForPerson].
	ListCurrentRefsForPersonInTx(ctx context.Context, personID person.ID) ([]Ref, error)

	// HasActiveSuperAdmin reports whether the supplied tenant has any
	// active Membership holding a role flagged is_super_admin=true.
	//
	// Backstop for the platform-tenant guard: tenants holding
	// any SuperAdmin role-holder cannot be Suspended via the standard
	// lifecycle commands — the platform would lose its god-mode operator
	// surface if accidentally suspended.
	//
	// Cross-tenant query — runs under TxScopePlatform. Uses the partial
	// index idx_roles_super_admin (O(1) where-clause) so the call is
	// cheap enough to execute on every lifecycle command.
	HasActiveSuperAdmin(ctx context.Context, tenantID tenant.ID) (bool, error)

	// GetByIDs returns the Memberships of the tenant with the given ids, any
	// status, in no particular order; an id with no row in the tenant is absent
	// (not an error). One read however many ids: the batched form of GetByID.
	GetByIDs(ctx context.Context, tenantID tenant.ID, ids []ID) ([]*Membership, error)

	// ListHoldingRole returns every Membership of the tenant (active or not)
	// that holds roleID, fully hydrated. Powers the role-in-use rule of
	// DeleteRole; the caller holds the tenant authority lock.
	ListHoldingRole(ctx context.Context, tenantID tenant.ID, roleID role.ID) ([]*Membership, error)

	// ListReportingLinks returns the Memberships of the tenant (any status) that
	// are the direct manager of, or a direct report of, any of ids, excluding the
	// ids themselves. The result is bounded by the reporting lines of ids (their
	// direct reports plus their distinct managers), never by the size of the
	// tenant. Powers the re-level reporting rule; the caller holds the tenant
	// authority lock.
	ListReportingLinks(ctx context.Context, tenantID tenant.ID, ids []ID) ([]*Membership, error)

	// ListDirectReports returns the Memberships of the tenant (any status) whose
	// manager is managerID, joined_at then id ascending, fully hydrated. Powers the
	// leaver's reports transfer (ADR 0076 L8); the caller holds the tenant
	// authority lock.
	ListDirectReports(ctx context.Context, tenantID tenant.ID, managerID ID) ([]*Membership, error)

	// GetSubtreeHeight is the number of levels under id in the reporting tree, any
	// status: 0 for a member nobody reports to, 1 when only direct reports exist, and so
	// on. The walk is cycle-safe and capped at hierarchy.MaxReportingDepth. Powers the
	// tree-depth rule of the manager command (ADR 0076 H8); the caller holds the
	// tenant authority lock.
	GetSubtreeHeight(ctx context.Context, tenantID tenant.ID, id ID) (int, error)

	// GetDepths answers, for each of the tenant's memberships in ids, how many members sit above
	// it in the reporting tree, any status, in one read whatever len(ids) is. A chain deeper than
	// hierarchy.MaxReportingDepth answers MaxReportingDepth + 1 (so does a loop written by raw
	// SQL); a manager that is no member of the tenant ends the chain. An id the tenant does not
	// hold has no entry. Powers the bulk import's depth rule for every existing manager of a
	// chunk at once (ADR 0076 H8); the caller holds the tenant authority lock.
	GetDepths(ctx context.Context, tenantID tenant.ID, ids []ID) (map[ID]int, error)
}

// StatusFilter selects which Memberships a tenant listing returns: the membership's own vocabulary,
// because a membership has three states (ADR 0079) where products, roles and schedule classes have two
// (lifecycle.StatusFilter).
type StatusFilter string

// The listings of the users endpoint (?status=).
const (
	FilterActive   StatusFilter = "active"
	FilterInactive StatusFilter = "inactive"
	FilterLeft     StatusFilter = "left"
	FilterAll      StatusFilter = "all"
)

// ParseStatusFilter reads the ?status= query value; an empty value is [FilterActive]. The bool is false
// for any other value.
func ParseStatusFilter(s string) (StatusFilter, bool) {
	switch f := StatusFilter(s); f {
	case "":
		return FilterActive, true
	case FilterActive, FilterInactive, FilterLeft, FilterAll:
		return f, true
	}
	return "", false
}

// StatusCounts is how many Memberships a tenant has in each status.
type StatusCounts struct {
	Active   int
	Inactive int
	Left     int
}
