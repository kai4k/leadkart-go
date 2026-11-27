//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:parallel-safe — the race inside TestCreateLead_ConcurrentSamePhone is INTERNAL (goroutines against
// one fresh tenant); the test itself stays serial like every other integration test in this package.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and reads the plan of
// the SHIPPED statement text (read out of the sqlc file); the repository inserts one aggregate at a time.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// everyoneActive is a command.ActiveMemberChecker for which every member is active (these tests hand no
// lead to anyone but its creator).
type everyoneActive struct{}

func (everyoneActive) IsActiveMember(context.Context, tenancy.ID, string) (bool, error) {
	return true, nil
}

type manualLeadWorld struct {
	leads   *adapters.CrmLeadRepository
	history *adapters.AssignmentHistoryRepository
	create  command.CreateLeadHandler
	update  command.UpdateLeadProfileHandler
	tid     tenant.ID
	now     time.Time
}

func newManualLeadWorld(t *testing.T) manualLeadWorld {
	t.Helper()
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	w := manualLeadWorld{
		leads:   adapters.NewCrmLeadRepository(pool, tx),
		history: adapters.NewAssignmentHistoryRepository(pool, tx),
		tid:     tenant.ID(ids.NewV7().String()),
		now:     time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC),
	}
	clock := func() time.Time { return w.now }
	w.create = command.NewCreateLeadHandler(w.leads, w.leads, w.history, tx, everyoneActive{}, clock,
		func() crmlead.ID { return crmlead.ID(ids.NewV7().String()) },
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	w.update = command.NewUpdateLeadProfileHandler(w.leads, w.leads, tx, clock)
	return w
}

func asDuplicate(err error) (command.DuplicatePhoneError, bool) {
	return errors.AsType[command.DuplicatePhoneError](err)
}

func errorsIsPhoneTaken(err error) bool { return errors.Is(err, crmlead.ErrPhoneTaken) }

func handProfile(phone string) crmlead.Profile {
	return crmlead.Profile{ContactName: "Mahesh Agarwal", PhoneE164: phone, City: "Indore", Pincode: "452001"}
}

// LB-3 and LB-4 on a real database: the lead, its first assignment and the history row land together;
// a second lead with the phone is refused with its holder; an edit is stamped and persists.
func TestManualLead_CreateEditAndPhoneRefusal(t *testing.T) {
	w := newManualLeadWorld(t)
	ctx := t.Context()
	creator, editor := uuid.NewString(), uuid.NewString()

	id, err := w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile("+919876543210"), CreatedByMembershipID: creator})
	require.NoError(t, err)
	l, err := w.leads.GetByID(ctx, w.tid, id)
	require.NoError(t, err)
	require.Equal(t, crmlead.StageNew, l.Stage())
	require.Equal(t, crmlead.SourceManual, l.Source())
	require.Equal(t, creator, l.AssigneeMembershipID())
	require.EqualValues(t, 1, l.AssignmentVersion(), "the first assignment is version 1 in the row too, so a later reassignment fences correctly")
	page, err := w.history.ListPageByLead(ctx, w.tid, id, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)

	_, err = w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile("+919876543210"), CreatedByMembershipID: editor})
	dup, ok := asDuplicate(err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, id, dup.ExistingLeadID)
	require.Equal(t, creator, dup.ExistingAssigneeMembershipID)

	city := "Ujjain"
	require.NoError(t, w.update.Handle(ctx, command.UpdateLeadProfileCommand{
		TenantID: w.tid, LeadID: id, Patch: crmlead.ProfilePatch{City: &city}, ChangedByMembershipID: editor,
	}))
	l, err = w.leads.GetByID(ctx, w.tid, id)
	require.NoError(t, err)
	require.Equal(t, "Ujjain", l.Profile().City)
	require.Equal(t, editor, l.ProfileUpdatedByMembershipID())
	require.True(t, l.ProfileUpdatedAt().Equal(w.now))
}

// Two creates racing past the look-up with one phone: the database's guard lets exactly one in and the
// other is refused as a duplicate (with or without the holder), never stored twice.
func TestCreateLead_ConcurrentSamePhone(t *testing.T) {
	w := newManualLeadWorld(t)
	const racers = 6
	results := make(chan error, racers)
	var wg sync.WaitGroup
	for range racers {
		wg.Go(func() {
			_, err := w.create.Handle(t.Context(), command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile("+919811100011"), CreatedByMembershipID: uuid.NewString()})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	created := 0
	for err := range results {
		if err == nil {
			created++
			continue
		}
		_, dup := asDuplicate(err)
		require.True(t, dup || errorsIsPhoneTaken(err), "a loser must be refused as a duplicate, got %v", err)
	}
	require.Equal(t, 1, created)
}

// The phone look-up before a create or an edit is a point read on (tenant, phone), under a custom and a
// generic plan.
func TestFindLeadHoldingPhone_UsesItsIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
		SELECT gen_random_uuid(), md5('ph' || (g % 6))::uuid, 'new', 'warm', 'Phone Lead ' || g,
		       '+9198' || lpad((g % 100000000)::text, 8, '0'), now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ph0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "FindLeadHoldingPhone")
	args := st.Args([]any{tenantID, "+919800000006"}, nil)
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		require.Contains(t, got, "idx_crm_leads_tenant_phone", "%s plan does not use the phone index:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}
