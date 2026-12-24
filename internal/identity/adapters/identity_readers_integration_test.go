//go:build integration

//
// SQL-CONTRACT COVERAGE (design 4.5): the members-with-roles read ranks each member by the roles the
// SQL returns (the Owner 0, a level-0 non-owner 50, the lowest live level, an inactive role skipped,
// none 99); the two new SELECTs read nothing of another company inside a session bound to a
// different tenant, and a write naming another company is refused by RLS; the ranked-holder reader
// answers the asked company's holders and never another company's.
//
// SQL-CONTRACT COVERAGE (design 4.5): the members-with-roles read ranks each member by the roles the
// SQL returns (the Owner 0, a level-0 non-owner 50, the lowest live level, an inactive role skipped,
// none 99); the two new SELECTs read nothing of another company inside a session bound to a
// different tenant, and a write naming another company is refused by RLS; the ranked-holder reader
// answers the asked company's holders and never another company's.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

type readersWorld struct {
	t           *testing.T
	persons     *adapters.PersonRepository
	members     *adapters.MembershipRepository
	roles       *adapters.RoleRepository
	tnA, tnB    tenancy.ID
	seededRoles map[string]role.ID
}

func (w *readersWorld) role(tn tenancy.ID, name string, system bool, level int, perms ...string) *role.Role {
	w.t.Helper()
	var ps []*permission.Permission
	for _, p := range perms {
		ps = append(ps, permission.FromConstant(p))
	}
	r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tn, name, system, level, false, ps, testNow)
	require.NoError(w.t, err)
	return r
}

func (w *readersWorld) add(tn tenancy.ID, first string, roles ...*role.Role) memberid.ID {
	w.t.Helper()
	ctx := tenancy.WithID(w.t.Context(), tenancy.ID(tn.String()))
	for _, r := range roles {
		require.NoError(w.t, w.roles.Add(ctx, r))
	}
	base := newPerson(w.t, "ir-"+ids.NewV7().String()+"@example.test")
	p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: "Reader", IsActive: true, CreatedAt: testNow})
	require.NoError(w.t, w.persons.Add(w.t.Context(), p))
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn, memberid.ID(""), testNow)
	require.NoError(w.t, err)
	for _, r := range roles {
		require.NoError(w.t, m.AssignRole(r.ID(), testNow))
	}
	require.NoError(w.t, w.members.Add(ctx, m))
	return m.ID()
}

func TestIdentityReaders_UnderRLS(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tenants := adapters.NewTenantRepository(pool, tx)
	w := &readersWorld{t: t, persons: adapters.NewPersonRepository(pool, tx), members: adapters.NewMembershipRepository(pool, tx),
		roles: adapters.NewRoleRepository(pool, tx), tnA: seedTenant(t, tenants).ID(), tnB: seedTenant(t, tenants).ID()}
	tnA, tnB := w.tnA, w.tnB

	inactive := w.role(tnA, "Retired Lead", false, 10)
	owner := w.add(tnA, "Olga", w.role(tnA, role.SystemRoles.Tenant.CompanyOwner, true, 0))
	founder := w.add(tnA, "Fred", w.role(tnA, "Founder", true, 0))
	lead := w.add(tnA, "Lena", w.role(tnA, "Sales Lead", false, 20), w.role(tnA, "Sales Rep", false, 30))
	onlyInactive := w.add(tnA, "Ines", inactive)
	require.NoError(t, w.roles.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tnA.String())), tnA, inactive.ID(), func(r *role.Role) (bool, error) {
		return true, r.Deactivate("test", testNow)
	}))
	none := w.add(tnA, "Nora")
	holderB := w.add(tnB, "Eve", w.role(tnB, "Editor", false, 40, permission.IdentityPermissions.Users.Update))
	holderA := w.add(tnA, "Hal", w.role(tnA, "Editor", false, 40, permission.IdentityPermissions.Users.Update))

	// the member-status reader answers a caller that carries no tenant, for its own company only
	statuses := adapters.NewMemberStatuses(w.members, w.persons)
	status, err := statuses.MemberStatus(t.Context(), tnA, lead)
	require.NoError(t, err)
	require.Equal(t, membership.StatusActive, status)
	_, err = statuses.MemberStatus(t.Context(), tnA, holderB)
	require.ErrorIs(t, err, membership.ErrNotFound, "a member of another company")

	rolesRead := adapters.NewMemberRolesPG(pool, tx)
	people, err := query.NewTargetPeopleHandler(rolesRead).Handle(t.Context(), query.TargetPeopleQuery{TenantID: tnA, All: true})
	require.NoError(t, err)
	rank := map[memberid.ID]int{}
	for _, p := range people {
		rank[p.MembershipID] = p.Rank
	}
	require.Len(t, rank, 6, "every member of company A and nothing of company B")
	require.Equal(t, 0, rank[owner], "the Company Owner")
	require.Equal(t, 50, rank[founder], "a level-0 role that is not the Owner counts at the user tier")
	require.Equal(t, 20, rank[lead], "the lowest live level wins")
	require.Equal(t, 99, rank[onlyInactive], "an inactive role confers no rank")
	require.Equal(t, 99, rank[none])
	require.Equal(t, 40, rank[holderA])

	narrow, err := rolesRead.ListMembersWithRoles(t.Context(), tnA, []memberid.ID{lead, holderB}, false)
	require.NoError(t, err)
	require.Len(t, narrow, 1, "an id of another company is not answered")
	require.Equal(t, lead, narrow[0].ID)
	require.Len(t, narrow[0].Roles, 2)

	_, err = rolesRead.ListMembersWithRoles(t.Context(), tenancy.ID("not-a-uuid"), nil, true)
	require.Error(t, err)

	holders, err := adapters.NewPermissionHolderReader(pool, tx).ActiveHoldersWithRank(t.Context(), tnA, []string{permission.IdentityPermissions.Users.Update})
	require.NoError(t, err)
	require.Equal(t, []query.RankedHolder{{ID: holderA, Rank: 40}}, holders, "company A's holder only: company B's is not named")

	// RLS itself: inside a session bound to company B, the new SELECTs name company A explicitly and
	// still read nothing; a write naming company A is refused.
	dbtx, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = dbtx.Rollback(t.Context()) }()
	rlstest.SetSessionTenant(t, t.Context(), dbtx, tenancy.ID(tnB.String()))
	q := db.New(pool).WithTx(dbtx)
	aID := pgconv.PgUUID(uuid.MustParse(tnA.String()))
	rows, err := q.ListAllMembersForRanking(t.Context(), aID)
	require.NoError(t, err)
	require.Empty(t, rows, "a session bound to company B reads no member of company A")
	asked, err := q.ListMembersForRanking(t.Context(), db.ListMembersForRankingParams{TenantID: aID, Ids: []pgtype.UUID{pgconv.PgUUID(uuid.MustParse(lead.String()))}})
	require.NoError(t, err)
	require.Empty(t, asked, "nor one asked by id")
	assigned, err := q.ListRolesOfMembers(t.Context(), db.ListRolesOfMembersParams{TenantID: aID, MemberIds: []pgtype.UUID{pgconv.PgUUID(uuid.MustParse(lead.String()))}})
	require.NoError(t, err)
	require.Empty(t, assigned, "nor the roles assigned to them")
	err = q.InsertRole(t.Context(), db.InsertRoleParams{
		ID: pgconv.PgUUID(uuid.MustParse(ids.NewV7().String())), TenantID: aID, Name: "Sneaky", HierarchyLevel: 40,
		Permissions: []byte("[]"), CreatedAt: pgconv.PgRequiredTimestamp(time.Now()),
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "RLS refuses a write that names another company")
	require.Equal(t, "42501", pgErr.Code, "insufficient_privilege: the row violates the tenant policy")
}
