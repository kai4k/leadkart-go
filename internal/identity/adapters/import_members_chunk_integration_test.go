//go:build integration

// arch-test:no-timeout-needed — each test bounds its own run with context.WithTimeout; the
//   package-level `task ci:test:int -timeout=15m` bounds the rest.
//
//
// arch-test:no-synctest — real Postgres transactions; the pool limit is the proof, which a
//   virtual clock cannot model.

// Plan 2 Task 3: a team import chunk committed through the real repositories, on a pool of ONE
// connection. The import holds the tenant authority lock and the persons it names from its first
// read to its commit, so it completes only when every read and write inside it (the fresh actor,
// the persons, the members, the roles, the people's other companies, the inserts, the reporting
// history and the outbox) runs on the import's own transaction.
//
// Plan 2 fix round 1 (I1): a full chunk costs a fixed number of statements, however many of its
// rows are already members and however many existing managers it names.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// importIntegrationRig is a company registered through the real repositories on a pool of the
// test's own, its owner as the importing actor and the sales role ids.
type importIntegrationRig struct {
	pool          *pgxpool.Pool
	tx            *pg.Transactor
	persons       *adapters.PersonRepository
	members       *adapters.MembershipRepository
	roles         *adapters.RoleRepository
	history       *adapters.ReportingHistoryPG
	now           func() time.Time
	addr          func(local string) string
	home          command.RegisterTenantResult
	owner         authority.Actor
	manager, exec string
	chunk         uuid.UUID
	suffix        string
}

func newImportIntegrationRig(t *testing.T, configure func(*pgxpool.Config)) *importIntegrationRig {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(sharedPG.AppDSN(t))
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	configure(cfg)
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	suffix := ids.NewV7().String()[24:]
	r := &importIntegrationRig{pool: pool, tx: tx,
		persons: adapters.NewPersonRepository(pool, tx), members: adapters.NewMembershipRepository(pool, tx), roles: adapters.NewRoleRepository(pool, tx),
		history: adapters.NewReportingHistoryPG(pool, tx),
		now:     func() time.Time { return time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) },
		addr:    func(local string) string { return local + "-" + suffix + "@import.test" },
		chunk:   uuid.New(), suffix: suffix,
	}
	r.home = r.register(t, "home")
	byName := map[string]role.ID{}
	all, err := r.roles.ListByTenant(t.Context(), r.home.TenantID)
	if err != nil {
		t.Fatalf("roles: %v", err)
	}
	for _, rl := range all {
		byName[rl.Name()] = rl.ID()
	}
	r.manager, r.exec = byName[role.SystemRoles.Tenant.SalesManager].String(), byName[role.SystemRoles.Tenant.SalesExecutive].String()
	r.owner = ownerOf(t, r.home)
	return r
}

// ownerOf is the owner of a registered company as an actor.
func ownerOf(t *testing.T, company command.RegisterTenantResult) authority.Actor {
	t.Helper()
	rank := authority.RankOwner.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: company.MembershipID, TenantID: company.TenantID, Rank: &rank,
		EffectivePermissions: importAdminEffective(), MayManageRoles: true})
	if err != nil {
		t.Fatalf("actor: %v", err)
	}
	return a
}

func (r *importIntegrationRig) register(t *testing.T, name string) command.RegisterTenantResult {
	t.Helper()
	sl, err := slug.New("import-" + name + "-" + r.suffix)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	admin, err := email.New(r.addr(name))
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	res, err := command.NewRegisterTenantHandler(r.tx, adapters.NewTenantRepository(r.pool, r.tx), r.persons, r.members, r.roles,
		adapters.NewRefreshTokenFamilyRepository(r.pool, r.tx), adapters.NewLoginRepository(r.pool, r.tx), testNewStamp, r.now,
		func() tenancy.ID { return tenancy.ID(ids.NewV7().String()) },
		func() person.ID { return person.ID(ids.NewV7().String()) },
		func() memberid.ID { return memberid.ID(ids.NewV7().String()) },
	).WithBreachChecker(passwordpolicy.Noop{}).Handle(t.Context(), command.RegisterTenantCommand{
		Slug: sl, LegalName: "Import " + name + " Pharma Pvt Ltd", DisplayName: "Import " + name,
		AdminEmail: admin, AdminPassword: importOwnerPassword, AdminFirstName: "Owner", AdminLastName: name,
	})
	if err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	return res
}

func (r *importIntegrationRig) handler(newPersonID func() person.ID, newMembershipID func() memberid.ID) command.ImportMembersHandler {
	return command.NewImportMembersHandler(r.tx, r.persons, r.members, r.roles, r.history, adapters.NewAuthorityLockPG(), adapters.NewOutboxEnqueuer(),
		r.now, newPersonID, newMembershipID, func() uuid.UUID { return r.chunk })
}

func newV7PersonID() person.ID       { return person.ID(ids.NewV7().String()) }
func newV7MembershipID() memberid.ID { return memberid.ID(ids.NewV7().String()) }

func (r *importIntegrationRig) importRows(ctx context.Context, dryRun bool, rows []command.ImportMemberRow) (command.ImportMembersResult, error) {
	return importChunk(ctx, r.handler(newV7PersonID, newV7MembershipID), r.home.TenantID, r.owner, dryRun, rows)
}

func importChunk(ctx context.Context, h command.ImportMembersHandler, tenantID tenancy.ID, actor authority.Actor, dryRun bool, rows []command.ImportMemberRow) (command.ImportMembersResult, error) {
	return h.Handle(ctx, command.ImportMembersCommand{TenantID: tenantID, Actor: actor, CommandID: uuid.New(),
		Request: bulkimport.Request[command.ImportMemberRow]{ImportID: uuid.New(), FileName: "team.csv", LastChunk: true, DryRun: dryRun, Rows: rows},
	})
}

func TestImportMembers_CommitsOnTheImportsOwnConnection(t *testing.T) {
	t.Parallel()
	r := newImportIntegrationRig(t, func(cfg *pgxpool.Config) { cfg.MaxConns = 1 })
	addr := r.addr
	elsewhere := r.register(t, "elsewhere")
	logins := adapters.NewLoginRepository(r.pool, r.tx)
	before, err := r.persons.GetByID(t.Context(), elsewhere.PersonID)
	if err != nil {
		t.Fatalf("person elsewhere: %v", err)
	}
	loginBefore, err := logins.GetByID(t.Context(), elsewhere.MembershipID)
	if err != nil {
		t.Fatalf("their login elsewhere: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	res, err := r.importRows(ctx, false, []command.ImportMemberRow{
		{FirstName: "Rep", LastName: "One", Email: addr("rep"), RoleIDs: []string{r.exec}, ManagerEmail: addr("lead")},
		{FirstName: "Lead", LastName: "Two", Email: addr("lead"), RoleIDs: []string{r.manager}},
		{FirstName: "Other", LastName: "Name", Email: addr("elsewhere"), RoleIDs: []string{r.exec}, ManagerEmail: addr("home")},
	})
	if err != nil {
		t.Fatalf("commit on a one-connection pool: %v (a read or write inside the import waited for a second connection)", err)
	}
	results := res.Results
	if len(results) != 3 || !results[0].OK || !results[1].OK || !results[2].OK {
		t.Fatalf("results = %+v, want three ok rows", results)
	}
	if len(results[2].Warnings) != 0 || len(results[0].Warnings) != 0 {
		t.Errorf("warnings = %v / %v, want none (ADR 0079 amendment: person_existed is gone)", results[0].Warnings, results[2].Warnings)
	}
	rep, err := r.members.GetByID(t.Context(), r.home.TenantID, memberid.ID(results[0].ID))
	if err != nil {
		t.Fatalf("the report: %v", err)
	}
	if rep.Status() != membership.StatusInactive || rep.ReportsTo() != memberid.ID(results[1].ID) {
		t.Errorf("report status %v reports to %q, want Inactive under %q", rep.Status(), rep.ReportsTo(), results[1].ID)
	}
	joined, err := r.members.GetByID(t.Context(), r.home.TenantID, memberid.ID(results[2].ID))
	if err != nil || joined.PersonID() != elsewhere.PersonID || joined.ReportsTo() != r.home.MembershipID {
		t.Fatalf("joined member %v (err %v), want the existing person under the owner", joined, err)
	}
	after, err := r.persons.GetByID(t.Context(), elsewhere.PersonID)
	if err != nil || after.FirstName() != before.FirstName() {
		t.Errorf("the person of another company changed (err %v)", err)
	}
	if l, err := logins.GetByID(t.Context(), elsewhere.MembershipID); err != nil || l.PasswordHash() != loginBefore.PasswordHash() {
		t.Errorf("their login in the other company changed (err %v)", err)
	}
	for _, id := range []string{results[0].ID, results[2].ID} {
		if _, err := logins.GetByID(t.Context(), memberid.ID(id)); !errors.Is(err, login.ErrNotFound) {
			t.Errorf("imported membership %s: %v, want no login until activation", id, err)
		}
	}
	rows, err := r.history.ListForMember(t.Context(), r.home.TenantID, rep.ID(), pagination.FirstPageSortValue(), pagination.FirstPageID, 10)
	if err != nil || len(rows) != 1 || rows[0].BatchID != r.chunk.String() || rows[0].ChangedBy != r.home.MembershipID {
		t.Errorf("history = %+v (err %v), want one row of this chunk by the owner", rows, err)
	}
}

// importBoundedStatements is the most statements one chunk may run, whatever it holds: the
// authority lock and fresh actor, one read each of persons, members (with their roles and
// overrides), roles, other companies and manager depths, and the batched writes.
const importBoundedStatements = 30

// A chunk of 500 rows costs a fixed number of statements: rows that are already members, and
// 400 new rows under 100 distinct existing managers, read their members and managers in a few
// set statements, never one (or a chain walk) per row or per manager.
func TestImportMembers_AFullChunkRunsABoundedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := pgtest.NewQueryCounter()
	r := newImportIntegrationRig(t, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = counter })
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	managers := make([]command.ImportMemberRow, 0, 100)
	for i := range 100 {
		managers = append(managers, command.ImportMemberRow{FirstName: "Lead", LastName: fmt.Sprintf("N%03d", i), Email: r.addr(fmt.Sprintf("lead%03d", i)),
			RoleIDs: []string{r.manager}, ManagerEmail: r.addr("home")})
	}
	reps := func(prefix string) []command.ImportMemberRow {
		out := make([]command.ImportMemberRow, 0, 400)
		for i := range 400 {
			out = append(out, command.ImportMemberRow{FirstName: "Rep", LastName: fmt.Sprintf("N%03d", i), Email: r.addr(fmt.Sprintf("%s%03d", prefix, i)),
				RoleIDs: []string{r.exec}, ManagerEmail: r.addr(fmt.Sprintf("lead%03d", i%100))})
		}
		return out
	}
	full := append(slices.Clone(managers), reps("rep")...)
	measure := func(name string, dryRun bool, rows []command.ImportMemberRow, wantOK bool) {
		t.Helper()
		counter.Reset()
		start := time.Now()
		res, err := r.importRows(ctx, dryRun, rows)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i, row := range res.Results {
			if row.OK != wantOK {
				t.Fatalf("%s: row %d = %+v, want ok %v", name, i, row, wantOK)
			}
		}
		counts := counter.Counts()
		t.Logf("%s: %d rows in %v, %d statements: %v", name, len(rows), elapsed, counter.Total(), counts)
		delete(counts, "")
		named := 0
		for q, n := range counts {
			named += n
			if n > 3 {
				t.Errorf("%s: %s ran %d times, want a fixed number whatever the chunk holds", name, q, n)
			}
		}
		if named > importBoundedStatements {
			t.Errorf("%s: %d named statements, want at most %d", name, named, importBoundedStatements)
		}
	}

	measure("commit 100 managers and 400 reports (in-chunk managers)", false, full, true)
	measure("dry run 500 rows that are all members", true, full, false)
	measure("commit 400 reports under 100 existing managers", false, reps("more"), true)
}

// pausingPersons is the activation's person store: its first row lock (the first member's person)
// is held until the test lets it go on.
type pausingPersons struct {
	person.Repository
	once    *sync.Once
	locked  chan<- struct{}
	proceed <-chan struct{}
}

func (p pausingPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	return p.Repository.UpdateByID(ctx, id, func(x *person.Person) (bool, error) {
		p.once.Do(func() { close(p.locked); <-p.proceed })
		return fn(x)
	})
}

// Review round 1: an import chunk and a multi-member activation in another company over the same
// two people both complete. The activation locks its members' persons one by one in membership id
// order (FOR NO KEY UPDATE), here the person with the higher id first; the import reads the chunk's
// persons in person id order FOR KEY SHARE. The activation is held after its first person lock
// while the import runs: KEY SHARE does not conflict, so the import completes, then the
// activation locks the second person. (Under FOR SHARE the import would wait on the first person
// while holding the second, and the activation's second lock would close a deadlock.)
func TestImportMembers_AndAnActivationOfTheSamePeopleElsewhereBothComplete(t *testing.T) {
	t.Parallel()
	r := newImportIntegrationRig(t, func(*pgxpool.Config) {})
	elsewhere := r.register(t, "elsewhere")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	// Two Inactive members of the other company: person ids ascending, membership ids descending.
	pids := []person.ID{newV7PersonID(), newV7PersonID()}
	mids := []memberid.ID{newV7MembershipID(), newV7MembershipID()}
	seq := func(xs ...string) func() string {
		i := -1
		return func() string { i++; return xs[i] }
	}
	nextPerson := seq(pids[0].String(), pids[1].String())
	nextMember := seq(mids[1].String(), mids[0].String())
	elsewhereRoles, err := r.roles.ListByTenant(ctx, elsewhere.TenantID)
	if err != nil {
		t.Fatalf("roles elsewhere: %v", err)
	}
	var elsewhereExec string
	for _, rl := range elsewhereRoles {
		if rl.Name() == role.SystemRoles.Tenant.SalesExecutive {
			elsewhereExec = rl.ID().String()
		}
	}
	people := []string{r.addr("first"), r.addr("second")}
	seed, err := importChunk(ctx, r.handler(func() person.ID { return person.ID(nextPerson()) }, func() memberid.ID { return memberid.ID(nextMember()) }),
		elsewhere.TenantID, ownerOf(t, elsewhere), false, []command.ImportMemberRow{
			{FirstName: "First", LastName: "Person", Email: people[0], RoleIDs: []string{elsewhereExec}},
			{FirstName: "Second", LastName: "Person", Email: people[1], RoleIDs: []string{elsewhereExec}},
		})
	if err != nil || seed.Results[0].ID != mids[1].String() || seed.Results[1].ID != mids[0].String() {
		t.Fatalf("seed the other company: %+v (err %v), want the ids in reverse order", seed, err)
	}

	locked, proceed := make(chan struct{}), make(chan struct{})
	persons := pausingPersons{Repository: r.persons, once: &sync.Once{}, locked: locked, proceed: proceed}
	activation := command.NewActivateUsersHandler(r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, persons,
		adapters.NewLoginRepository(r.pool, r.tx), testNewStamp, adapters.NewRefreshTokenFamilyRepository(r.pool, r.tx), adapters.NewTenantRepository(r.pool, r.tx), noAttemptLimit{}, r.now)
	type activationOutcome struct {
		res command.ActivateUsersResult
		err error
	}
	activated := make(chan activationOutcome, 1)
	go func() {
		res, err := activation.Handle(ctx, command.ActivateUsersCommand{TenantID: elsewhere.TenantID, MembershipIDs: []memberid.ID{mids[1], mids[0]},
			Reason: "back at work", Actor: ownerOf(t, elsewhere)})
		activated <- activationOutcome{res, err}
	}()
	select {
	case <-locked:
	case out := <-activated:
		t.Fatalf("the activation ended before its first person lock: %+v", out)
	}

	imported := make(chan error, 1)
	go func() {
		res, err := r.importRows(ctx, false, []command.ImportMemberRow{
			{FirstName: "First", LastName: "Person", Email: people[0], RoleIDs: []string{r.exec}},
			{FirstName: "Second", LastName: "Person", Email: people[1], RoleIDs: []string{r.exec}},
		})
		if err == nil && (len(res.Results) != 2 || !res.Results[0].OK || !res.Results[1].OK) {
			err = fmt.Errorf("results %+v, want two ok rows", res.Results)
		}
		imported <- err
	}()
	var importErr error
	select {
	case importErr = <-imported:
		close(proceed)
	case <-time.After(5 * time.Second):
		t.Error("the import waited for the activation's person lock")
		close(proceed)
		importErr = <-imported
	}
	out := <-activated
	if out.err != nil || len(out.res.Activated) != 2 {
		t.Errorf("activation = %+v (err %v), want both members activated", out.res, out.err)
	}
	if importErr != nil {
		t.Errorf("import: %v", importErr)
	}
}

// pausingLookup holds the import after it has read the persons its chunk names, and records the
// backend of the import's transaction.
type pausingLookup struct {
	person.Repository
	read, proceed chan struct{}
	holder        *uint32
}

func (p pausingLookup) GetManyByEmail(ctx context.Context, es []email.Address) ([]*person.Person, error) {
	out, err := p.Repository.GetManyByEmail(ctx, es)
	if tx, ok := pg.TxFromContext(ctx); ok {
		*p.holder = tx.Conn().PgConn().PID()
	}
	close(p.read)
	<-p.proceed
	return out, err
}

// A person-level change waits for an import that is joining the person to a company, and then
// decides on the new membership: the import's KEY SHARE must conflict with the guard's lock.
func TestPersonChangeGuard_WaitsForAnImportJoiningThePerson(t *testing.T) {
	t.Parallel()
	r := newImportIntegrationRig(t, func(*pgxpool.Config) {})
	elsewhere := r.register(t, "elsewhere")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	addr := r.addr("joiner")
	pid := newV7PersonID()
	row := func(roleID string) []command.ImportMemberRow {
		return []command.ImportMemberRow{{FirstName: "Joining", LastName: "Person", Email: addr, RoleIDs: []string{roleID}}}
	}
	roles, err := r.roles.ListByTenant(ctx, elsewhere.TenantID)
	if err != nil {
		t.Fatalf("roles elsewhere: %v", err)
	}
	var theirExec string
	for _, rl := range roles {
		if rl.Name() == role.SystemRoles.Tenant.SalesExecutive {
			theirExec = rl.ID().String()
		}
	}
	seed, err := importChunk(ctx, r.handler(func() person.ID { return pid }, newV7MembershipID), elsewhere.TenantID, ownerOf(t, elsewhere), false, row(theirExec))
	if err != nil || !seed.Results[0].OK {
		t.Fatalf("seed the other company: %+v (err %v)", seed, err)
	}

	paused := pausingLookup{Repository: r.persons, read: make(chan struct{}), proceed: make(chan struct{}), holder: new(uint32)}
	joining := command.NewImportMembersHandler(r.tx, paused, r.members, r.roles, r.history, adapters.NewAuthorityLockPG(), adapters.NewOutboxEnqueuer(),
		r.now, newV7PersonID, newV7MembershipID, func() uuid.UUID { return r.chunk })
	imported := make(chan error, 1)
	go func() {
		res, err := importChunk(ctx, joining, r.home.TenantID, r.owner, false, row(r.exec))
		if err == nil && !res.Results[0].OK {
			err = fmt.Errorf("results %+v, want one ok row", res.Results)
		}
		imported <- err
	}()
	select {
	case <-paused.read:
	case err := <-imported:
		t.Fatalf("the import ended before it read its persons: %v", err)
	}

	guard := command.NewPersonChangeGuard(r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, r.persons,
		adapters.NewLoginRepository(r.pool, r.tx), testNewStamp, r.now)
	seen := 0
	var guardErr error
	guarded := make(chan struct{})
	go func() {
		defer close(guarded)
		guardErr = guard.Run(ctx, pid, func(ctx context.Context) error {
			refs, err := r.members.ListCurrentRefsForPersonInTx(ctx, pid)
			seen = len(refs)
			return err
		})
	}()
	if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%GetPersonByIDExclusive%", *paused.holder, guarded); err != nil {
		t.Errorf("the guard never waited for the import joining the person: %v", err)
	}
	close(paused.proceed)
	<-guarded
	if err := <-imported; err != nil {
		t.Errorf("import: %v", err)
	}
	if guardErr != nil || seen != 2 {
		t.Errorf("the guard's change saw %d memberships (err %v), want 2", seen, guardErr)
	}
}

// A new request supersedes the pending one while a staff edit of the same person, which locks the
// person and then cancels that request, is under way: the request waits at the person, holding
// nothing the edit needs. (It locked the old request first: the two deadlocked.)
func TestCreateEmailChangeRequest_AndAStaffEditOfThePersonBothComplete(t *testing.T) {
	t.Parallel()
	r := newImportIntegrationRig(t, func(*pgxpool.Config) {})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	m, err := r.members.GetByID(ctx, r.home.TenantID, r.home.MembershipID)
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	requests := adapters.NewEmailChangeRequestRepository(r.pool, r.tx)
	logins := adapters.NewLoginRepository(r.pool, r.tx)
	create := command.NewEmailChangeRequestHandlers(
		command.NewPersonChangeGuard(r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, r.persons, logins, testNewStamp, r.now),
		r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, r.persons, logins, testNewStamp,
		adapters.NewRefreshTokenFamilyRepository(r.pool, r.tx), requests, r.now,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, newV7PersonID,
	).NewCreate(noAttemptLimit{})
	request := func(local string) error {
		to, err := email.New(r.addr(local))
		if err != nil {
			return err
		}
		_, err = create.Handle(ctx, command.CreateEmailChangeRequestCommand{TenantID: r.home.TenantID, MembershipID: r.home.MembershipID,
			NewEmail: to, Reason: "my address changed", Actor: r.owner})
		return err
	}
	if err := request("older"); err != nil {
		t.Fatalf("the pending request: %v", err)
	}
	pending, err := requests.GetPendingForPerson(ctx, r.home.TenantID, m.PersonID())
	if err != nil {
		t.Fatalf("pending: %v", err)
	}

	var createErr error
	created := make(chan struct{})
	started := false
	editErr := r.tx.WithinTx(ctx, pg.TxScopePlatform, func(txCtx context.Context) error {
		if _, err := r.persons.GetByIDExclusive(txCtx, m.PersonID()); err != nil {
			return err
		}
		tx, ok := pg.TxFromContext(txCtx)
		if !ok {
			return errors.New("no transaction")
		}
		started = true
		go func() {
			defer close(created)
			createErr = request("newer")
		}()
		if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", tx.Conn().PgConn().PID(), created); err != nil {
			return err
		}
		return requests.UpdateByID(txCtx, r.home.TenantID, pending.ID(), func(q *emailchange.Request) (bool, error) {
			return true, q.Cancel(emailchange.CancelSuperseded, r.home.MembershipID, r.now())
		})
	})
	if started {
		<-created
	}
	if editErr != nil || createErr != nil {
		t.Fatalf("staff edit: %v; new request: %v, want both to complete", editErr, createErr)
	}
}

// pausedDecision holds one decision where it holds its target and its request row, before it
// writes the decider's id (a foreign key to the operator's person).
type pausedDecision struct {
	emailchange.Repository
	id      emailchange.ID
	at      chan uint32
	release chan struct{}
}

func (p pausedDecision) UpdateByID(ctx context.Context, scope tenancy.ID, id emailchange.ID, fn func(*emailchange.Request) (bool, error)) error {
	return p.Repository.UpdateByID(ctx, scope, id, func(r *emailchange.Request) (bool, error) {
		if tx, ok := pg.TxFromContext(ctx); ok && id == p.id {
			p.at <- tx.Conn().PgConn().PID()
			<-p.release
		}
		return fn(r)
	})
}

// Two super users deciding each other's requests both complete: each decision locks the two
// persons in ascending order (the decider's by reference, then or before the target's).
func TestStaffDecideEmailChangeRequest_TwoOpposingDecisionsBothComplete(t *testing.T) {
	t.Parallel()
	for name, approve := range map[string]bool{"approve": true, "deny": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newImportIntegrationRig(t, func(*pgxpool.Config) {})
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			requests := adapters.NewEmailChangeRequestRepository(r.pool, r.tx)
			logins := adapters.NewLoginRepository(r.pool, r.tx)
			handlers := func(requests emailchange.Repository) command.EmailChangeRequestHandlers {
				return command.NewEmailChangeRequestHandlers(
					command.NewPersonChangeGuard(r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, r.persons, logins, testNewStamp, r.now),
					r.tx, adapters.NewAuthorityLockPG(), r.members, r.roles, r.persons, logins, testNewStamp,
					adapters.NewRefreshTokenFamilyRepository(r.pool, r.tx), requests, r.now,
					func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, newV7PersonID)
			}
			// pending files a company owner's own request and answers it with their person.
			pending := func(company command.RegisterTenantResult, local string) (person.ID, emailchange.ID) {
				to, err := email.New(r.addr(local))
				if err != nil {
					t.Fatalf("email: %v", err)
				}
				id, err := handlers(requests).NewCreate(noAttemptLimit{}).Handle(ctx, command.CreateEmailChangeRequestCommand{
					TenantID: company.TenantID, MembershipID: company.MembershipID, NewEmail: to, Reason: "my address changed", Actor: ownerOf(t, company)})
				if err != nil {
					t.Fatalf("request: %v", err)
				}
				m, err := r.members.GetByID(ctx, company.TenantID, company.MembershipID)
				if err != nil {
					t.Fatalf("member: %v", err)
				}
				return m.PersonID(), id
			}
			lower, lowerReq := pending(r.home, "lower-new")
			higher, higherReq := pending(r.register(t, "other"), "higher-new")
			if higher < lower {
				lower, lowerReq, higher, higherReq = higher, higherReq, lower, lowerReq
			}
			staffTenant := tenancy.ID(ids.NewV7().String())
			decide := func(h command.EmailChangeRequestHandlers, operator person.ID, req emailchange.ID) error {
				actor, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(ids.NewV7().String()), TenantID: staffTenant,
					IsSuperUser: true, OperatorPersonID: operator})
				if err != nil {
					return err
				}
				return h.DecideAsStaff.Handle(ctx, command.DecideAsStaffCommand{RequestID: req, Approve: approve, DecisionReason: "checked with them", Actor: actor})
			}

			paused := pausedDecision{Repository: requests, id: higherReq, at: make(chan uint32, 1), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(paused.release) })
			defer release()
			first := make(chan error, 1)
			go func() { first <- decide(handlers(paused), lower, higherReq) }()
			var holder uint32
			select {
			case holder = <-paused.at:
			case err := <-first:
				t.Fatalf("the first decision ended before it could pause: %v", err)
			}
			var secondErr error
			second := make(chan struct{})
			go func() {
				defer close(second)
				secondErr = decide(handlers(requests), higher, lowerReq)
			}()
			if err := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%", holder, second); err != nil {
				t.Fatalf("the second decision must wait for the first: %v", err)
			}
			release()
			firstErr := <-first
			<-second
			if firstErr != nil || secondErr != nil {
				t.Fatalf("first: %v; second: %v, want both decisions made", firstErr, secondErr)
			}
		})
	}
}

// Outside a transaction the exclusive read would release its lock as it returns: it is refused.
func TestPersonRepository_TheExclusiveReadNeedsATransaction(t *testing.T) {
	t.Parallel()
	r := newImportIntegrationRig(t, func(*pgxpool.Config) {})
	m, err := r.members.GetByID(t.Context(), r.home.TenantID, r.home.MembershipID)
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	if _, err := r.persons.GetByIDExclusive(t.Context(), m.PersonID()); err == nil {
		t.Fatal("GetByIDExclusive outside a transaction succeeded, its lock already released")
	}
}

const importOwnerPassword = "Correct-Horse-Battery-9!"

type noAttemptLimit struct{}

func (noAttemptLimit) Allow(string) (bool, time.Duration) { return true, 0 }

func importAdminEffective() []string {
	out := []string{permission.IdentityPermissions.Meta.TenantAdmin}
	for _, p := range permission.All() {
		if permission.ImpliedByTenantAdmin(p.Name()) {
			out = append(out, p.Name())
		}
	}
	return out
}
