//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:parallel-safe — a fresh tenant per test on the shared container.
// arch-test:raw-sql-justified — sets the tenant GUC on the owner connection, which RLS does not bind, to see
// the statement's own tenant predicate.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// The reports walk names its company itself, so it does not rest on RLS alone.
func TestListPermissionRequestUnder_AnswersOnlyTheTransactionsCompany(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	tn, other := seedTenant(t, tenants), seedTenant(t, tenants)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	member := func(email string) membership.ID {
		p := seedPerson(t, persons, email)
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), "", testNow)
		if err != nil {
			t.Fatalf("membership.New: %v", err)
		}
		if err := memberships.Add(ctx, m); err != nil {
			t.Fatalf("Add membership: %v", err)
		}
		return m.ID()
	}
	boss, mine := member("under-boss@example.test"), member("under-mine@example.test")
	if err := memberships.UpdateByID(ctx, tn.ID(), mine, func(m *membership.Membership) (bool, error) {
		return true, m.AssignManager(boss, testNow)
	}); err != nil {
		t.Fatalf("assign manager: %v", err)
	}

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	for _, tc := range []struct {
		company string
		want    int
	}{{tn.ID().String(), 1}, {other.ID().String(), 0}} {
		if _, err := owner.Exec(t.Context(), `SELECT set_config('app.tenant_id', $1, false)`, tc.company); err != nil {
			t.Fatalf("set company: %v", err)
		}
		got, err := db.New(owner).ListPermissionRequestUnder(t.Context(), pgconv.PgUUID(uuid.MustParse(boss.String())))
		if err != nil || len(got) != tc.want {
			t.Fatalf("under the manager in company %s = %d rows, %v; want %d", tc.company, len(got), err, tc.want)
		}
	}
}

// The requester's history hands out a cursor bound to its sort, so a second sort cannot take it.
func TestPermissionRequestRepository_ListByRequester_CursorIsBoundToItsSort(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	memberships := adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	reqs := adapters.NewPermissionRequestRepository(pool, tx)
	tn := seedTenant(t, tenants)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	p := seedPerson(t, persons, "history-cursor@example.test")
	m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), "", testNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	if err := memberships.Add(ctx, m); err != nil {
		t.Fatalf("Add membership: %v", err)
	}
	perms := permission.IdentityPermissions
	for _, perm := range []string{perms.Crm.Leads.Read, perms.Crm.Leads.Assign} {
		r, err := permissionrequest.New(permissionrequest.ID(ids.NewV7().String()), tn.ID(), m.ID(), permission.FromConstant(perm), 7, "needed for the quarterly close", testNow)
		if err != nil {
			t.Fatalf("permissionrequest.New: %v", err)
		}
		if err := reqs.Add(ctx, r); err != nil {
			t.Fatalf("Add request: %v", err)
		}
	}
	page, err := reqs.ListByRequester(ctx, tn.ID(), m.ID(), 1, pagination.Cursor{})
	if err != nil || !page.HasMore {
		t.Fatalf("first page: has_more %v, %v", page.HasMore, err)
	}
	bind := pagination.BindTenant(pagination.ListIdentityMyPermissionRequests, tn.ID())
	cursor, err := pagination.DecodeFor(page.NextCursor, bind, "created:desc", pagination.ValueTime)
	if err != nil {
		t.Fatalf("the cursor is not the created:desc sort's: %v", err)
	}
	next, err := reqs.ListByRequester(ctx, tn.ID(), m.ID(), 1, cursor)
	if err != nil || len(next.Items) != 1 || next.HasMore || next.Items[0].ID() == page.Items[0].ID() {
		t.Fatalf("second page = %v, %v; want the other request", ids3(next), err)
	}
}
