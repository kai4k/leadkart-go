//go:build integration

// arch-test:no-timeout-needed — the test bounds its own run with context.WithTimeout; the
//   package-level `task ci:test:int -timeout=15m` bounds the rest.
//
// arch-test:parallel-safe — its own one-connection pool on the shared pgtest container, fresh
//   companies and fresh addresses; no cross-test rows are read.
//
// arch-test:no-synctest — real Postgres transactions; the pool limit is the proof, which a
//   virtual clock cannot model.

// Plan 2 Task 3: a team import chunk committed through the real repositories, on a pool of ONE
// connection. The import holds the tenant authority lock and the persons it names from its first
// read to its commit, so it completes only when every read and write inside it (the fresh actor,
// the persons, the members, the roles, the people's other companies, the inserts, the reporting
// history and the outbox) runs on the import's own transaction.

package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestImportMembers_CommitsOnTheImportsOwnConnection(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	persons, members, roles := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx), adapters.NewRoleRepository(pool, tx)
	history := adapters.NewReportingHistoryPG(pool, tx)
	now := func() time.Time { return time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) }
	suffix := ids.NewV7().String()[24:]
	addr := func(local string) string { return local + "-" + suffix + "@import.test" }
	register := func(name, owner string) command.RegisterTenantResult {
		t.Helper()
		sl, err := slug.New("import-" + name + "-" + suffix)
		if err != nil {
			t.Fatalf("slug: %v", err)
		}
		admin, err := email.New(owner)
		if err != nil {
			t.Fatalf("email: %v", err)
		}
		res, err := command.NewRegisterTenantHandler(tx, adapters.NewTenantRepository(pool, tx), persons, members, roles,
			adapters.NewRefreshTokenFamilyRepository(pool, tx), now,
			func() tenant.ID { return tenant.ID(ids.NewV7().String()) },
			func() person.ID { return person.ID(ids.NewV7().String()) },
			func() membership.ID { return membership.ID(ids.NewV7().String()) },
		).WithBreachChecker(passwordpolicy.Noop{}).Handle(t.Context(), command.RegisterTenantCommand{
			Slug: sl, LegalName: "Import " + name + " Pharma Pvt Ltd", DisplayName: "Import " + name,
			AdminEmail: admin, AdminPassword: rigOldPassword, AdminFirstName: "Owner", AdminLastName: name,
		})
		if err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
		return res
	}
	home := register("home", addr("owner"))
	elsewhere := register("elsewhere", addr("elsewhere"))
	before, err := persons.GetByID(t.Context(), elsewhere.PersonID)
	if err != nil {
		t.Fatalf("person elsewhere: %v", err)
	}

	byName := map[string]role.ID{}
	all, err := roles.ListByTenant(t.Context(), home.TenantID)
	if err != nil {
		t.Fatalf("roles: %v", err)
	}
	for _, r := range all {
		byName[r.Name()] = r.ID()
	}
	manager, exec := byName[role.SystemRoles.Tenant.SalesManager].String(), byName[role.SystemRoles.Tenant.SalesExecutive].String()
	rank := authority.RankOwner.Int()
	owner, err := authority.NewActor(authority.ActorInput{MembershipID: home.MembershipID, TenantID: home.TenantID, Rank: &rank,
		EffectivePermissions: tenantAdminEffective(), MayManageRoles: true})
	if err != nil {
		t.Fatalf("actor: %v", err)
	}
	chunk := uuid.New()
	h := command.NewImportMembersHandler(tx, persons, members, roles, history, adapters.NewAuthorityLockPG(), adapters.NewOutboxEnqueuer(),
		unlimitedAttempts{}, now, func() person.ID { return person.ID(ids.NewV7().String()) },
		func() membership.ID { return membership.ID(ids.NewV7().String()) }, func() uuid.UUID { return chunk })

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	res, err := h.Handle(ctx, command.ImportMembersCommand{TenantID: home.TenantID, Actor: owner, CreatedBy: home.MembershipID,
		Request: bulkimport.Request[command.ImportMemberRow]{ImportID: uuid.New(), FileName: "team.csv", LastChunk: true, Rows: []command.ImportMemberRow{
			{FirstName: "Rep", LastName: "One", Email: addr("rep"), RoleIDs: []string{exec}, ManagerEmail: addr("lead")},
			{FirstName: "Lead", LastName: "Two", Email: addr("lead"), RoleIDs: []string{manager}},
			{FirstName: "Other", LastName: "Name", Email: addr("elsewhere"), RoleIDs: []string{exec}, ManagerEmail: addr("owner")},
		}},
	})
	if err != nil {
		t.Fatalf("commit on a one-connection pool: %v (a read or write inside the import waited for a second connection)", err)
	}
	results := res.Results
	if len(results) != 3 || !results[0].OK || !results[1].OK || !results[2].OK {
		t.Fatalf("results = %+v, want three ok rows", results)
	}
	if len(results[2].Warnings) != 1 || results[2].Warnings[0] != command.ImportWarningPersonExisted || len(results[0].Warnings) != 0 {
		t.Errorf("warnings = %v / %v, want person_existed for the owner of another company only", results[0].Warnings, results[2].Warnings)
	}
	rep, err := members.GetByID(t.Context(), home.TenantID, membership.ID(results[0].ID))
	if err != nil {
		t.Fatalf("the report: %v", err)
	}
	if rep.Status() != membership.StatusInactive || rep.ReportsTo() != membership.ID(results[1].ID) {
		t.Errorf("report status %v reports to %q, want Inactive under %q", rep.Status(), rep.ReportsTo(), results[1].ID)
	}
	joined, err := members.GetByID(t.Context(), home.TenantID, membership.ID(results[2].ID))
	if err != nil || joined.PersonID() != elsewhere.PersonID || joined.ReportsTo() != home.MembershipID {
		t.Fatalf("joined member %v (err %v), want the existing person under the owner", joined, err)
	}
	after, err := persons.GetByID(t.Context(), elsewhere.PersonID)
	if err != nil || after.PasswordHash() != before.PasswordHash() || after.FirstName() != before.FirstName() {
		t.Errorf("the person of another company changed (err %v)", err)
	}
	newPerson, err := persons.GetByID(t.Context(), rep.PersonID())
	if err != nil || newPerson.HasCredential() {
		t.Errorf("the new person: err %v, credential %v; want stored without one", err, newPerson != nil && newPerson.HasCredential())
	}
	rows, err := history.ListForMember(t.Context(), home.TenantID, rep.ID(), pagination.FirstPageSortValue(), pagination.FirstPageID, 10)
	if err != nil || len(rows) != 1 || rows[0].BatchID != chunk.String() || rows[0].ChangedBy != home.MembershipID {
		t.Errorf("history = %+v (err %v), want one row of this chunk by the owner", rows, err)
	}
}
