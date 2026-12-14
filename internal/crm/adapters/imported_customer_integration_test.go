//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — reads the definition of the phone index from pg_indexes (the predicate is
// the contract under test, preflight m7), seeds 60,000 leads in one statement as the schema owner and
// plans the SHIPPED statement text, and writes a row the domain would refuse to prove the CHECK.

package adapters_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var importedAt = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func importedLeadRepo(t *testing.T) *adapters.CrmLeadRepository {
	t.Helper()
	pool := crmRepoFixture(t)
	return adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
}

// importedCustomer is a customer of import importID with profile p; an operator writes it when
// operator is set, else the member membership.
func importedCustomer(t *testing.T, tid tenant.ID, p crmlead.Profile, importID, membership string, operator uuid.UUID) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tid, p, bulkimport.Origin{ImportID: uuid.MustParse(importID), SourceKey: ids.NewV7().String()}, membership, operator, importedAt)
	require.NoError(t, err)
	return l
}

// Several customers without a phone land in one chunk: the one-phone-per-company index skips a lead
// without a phone. NULLs are distinct in a unique index anyway, so the test also pins the predicate
// (preflight m7).
func TestLeadRepository_TwoImportedCustomersWithoutPhoneBothLand(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importID, operator := ids.NewV7().String(), uuid.New()
	a := importedCustomer(t, tid, crmlead.Profile{ContactName: "Sharma Medicals", City: "Pune", GSTIN: "27ABCDE1234F1Z5",
		AddressLine1: "Shop 4", AddressLine2: "MG Road", DrugLicenceNumbers: "20B-1", ContactPerson: "Ravi"}, importID, "", operator)
	b := importedCustomer(t, tid, crmlead.Profile{ContactName: "Gupta Pharma"}, importID, "", operator)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{a, b}))

	got, err := repo.GetByID(ctx, tid, a.ID())
	require.NoError(t, err)
	require.Equal(t, crmlead.SourceImported, got.Source())
	require.Equal(t, crmlead.StageConverted, got.Stage())
	require.Equal(t, importID, got.ImportID())
	require.Equal(t, operator, got.OperatorPersonID())
	require.Empty(t, got.CreatedByMembershipID(), "an operator wrote it, not a member")
	p := got.Profile()
	require.Empty(t, p.PhoneE164)
	require.Equal(t, []string{"27ABCDE1234F1Z5", "Shop 4", "MG Road", "20B-1", "Ravi"},
		[]string{p.GSTIN, p.AddressLine1, p.AddressLine2, p.DrugLicenceNumbers, p.ContactPerson})
	_, err = repo.GetByID(ctx, tid, b.ID())
	require.NoError(t, err)

	var def string
	require.NoError(t, sharedPG.Pool().QueryRow(ctx,
		`SELECT indexdef FROM pg_indexes WHERE schemaname = 'crm' AND indexname = 'uq_crm_leads_tenant_manual_phone'`).Scan(&def))
	require.Contains(t, def, "UNIQUE")
	require.Contains(t, def, "source_purchase_id IS NULL")
	require.Contains(t, def, "phone_e164 IS NOT NULL")
}

// A phone stays one lead's per company: an imported customer with a phone a lead already holds is
// refused, as a second hand-entered lead is.
func TestLeadRepository_OnePhonePerCompanyStillHolds(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	member := uuid.NewString()
	held, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Held", PhoneE164: "+919876500001"}, member, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, held))

	dup := importedCustomer(t, tid, crmlead.Profile{ContactName: "Again", PhoneE164: "+919876500001"}, ids.NewV7().String(), member, uuid.Nil)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{dup}), crmlead.ErrPhoneTaken)

	second, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Second", PhoneE164: "+919876500001"}, member, importedAt)
	require.NoError(t, err)
	require.ErrorIs(t, repo.Add(ctx, second), crmlead.ErrPhoneTaken)

	_, err = repo.GetByID(ctx, tid, dup.ID())
	require.ErrorIs(t, err, crmlead.ErrNotFound, "the refused chunk wrote nothing")
}

// ?missing= keeps the customers (converted leads) that lack the field; a prospect without one is not a
// customer. ?source=imported keeps the imported ones.
func TestListLeads_MissingFilter(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	member := uuid.NewString()
	noPhone := importedCustomer(t, tid, crmlead.Profile{ContactName: "No Phone", Pincode: "411001", AddressLine1: "Shop 1", StateCode: "27"},
		ids.NewV7().String(), member, uuid.Nil)
	withPhone := importedCustomer(t, tid, crmlead.Profile{ContactName: "With Phone", PhoneE164: "+919876500002"},
		ids.NewV7().String(), member, uuid.Nil)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{noPhone, withPhone}))
	prospect, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Prospect", PhoneE164: "+919876500003"}, member, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, prospect))

	list := func(f crmlead.ListFilter) []string {
		t.Helper()
		page, err := repo.ListPage(ctx, tid, f, pagination.Cursor{}, 50)
		require.NoError(t, err)
		var names []string
		for _, l := range page.Items {
			names = append(names, l.Profile().ContactName)
		}
		return names
	}
	require.Equal(t, []string{"No Phone"}, list(crmlead.ListFilter{Missing: crmlead.FieldPhone}))
	require.Equal(t, []string{"With Phone"}, list(crmlead.ListFilter{Missing: crmlead.FieldPincode}), "a prospect is no customer")
	require.Equal(t, []string{"With Phone"}, list(crmlead.ListFilter{Missing: crmlead.FieldAddress}))
	require.Equal(t, []string{"With Phone"}, list(crmlead.ListFilter{Missing: crmlead.FieldStateCode}))
	require.ElementsMatch(t, []string{"No Phone", "With Phone"}, list(crmlead.ListFilter{Source: crmlead.SourceImported}))
	require.Equal(t, []string{"Prospect"}, list(crmlead.ListFilter{Source: crmlead.SourceManual}))
}

// ?missing= and ?source=imported read the customers (converted leads) through their own partial index,
// under a custom AND a generic plan: in a company of 10,000 leads, 100 are customers, and they are the
// oldest, so a walk of the company's keyset would pass every prospect to fill a page (the RG2-M14
// class). Never a scan of the table.
func TestCustomerLeadsRead_UsesItsPartialIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "cu")
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, import_id, source_key, operator_person_id, created_at)
		SELECT gen_random_uuid(), md5('cu' || (g % 6))::uuid,
		       CASE WHEN g > 59400 THEN 'converted' ELSE 'new' END, 'warm', 'Lead ' || g,
		       CASE WHEN g > 59400 AND g % 2 = 0 THEN NULL ELSE '+9196' || lpad(g::text, 8, '0') END,
		       CASE WHEN g > 59400 THEN md5('ci' || (g % 6))::uuid END,
		       CASE WHEN g > 59400 THEN 'k' || g END,
		       CASE WHEN g > 59400 THEN md5('co')::uuid END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("cu", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('cu0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListCustomerCrmLeadsPage")
	customers := []string{"idx_crm_leads_tenant_customers_created"}
	for _, tc := range []struct {
		named map[string]any
		want  [][]string // the plan reads exactly one of these index sets: only the customers
	}{
		// a lead without a phone is an imported customer: the (tenant, phone) index finds them by
		// "phone_e164 IS NULL" just as narrowly, and sorts that slice
		{map[string]any{"missing": crmlead.FieldPhone, "imported_only": false}, [][]string{customers, {"idx_crm_leads_tenant_phone"}}},
		{map[string]any{"missing": crmlead.FieldPincode, "imported_only": false}, [][]string{customers}},
		{map[string]any{"missing": "", "imported_only": true}, [][]string{customers}},
	} {
		named := tc.named
		named["page_size"], named["self_unassigned"], named["purchased_only"] = 51, false, false
		args := st.Args(t, []any{tenantID}, named)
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
			read := pgtest.IndexNames(got)
			require.True(t, slices.ContainsFunc(tc.want, func(w []string) bool { return slices.Equal(w, read) }),
				"%v (%s) reads %v, not only the customers:\n%s", named, mode, read, got)
			require.NotContains(t, got, "Seq Scan", "%v (%s) scans the whole table:\n%s", named, mode, got)
		}
	}
}

// A lead that no import brought always has a phone: the database refuses one without, whatever the
// writer (the domain refuses it first).
func TestLeadRepository_ANonImportedLeadWithoutAPhoneIsRefusedByTheDatabase(t *testing.T) {
	ctx := t.Context()
	tid := ids.NewV7().String()
	tx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	rlstest.SetSessionTenant(t, ctx, tx, tid)
	_, err = tx.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, created_at)
		VALUES ($1, $2, 'new', 'warm', 'No Phone', now())`, ids.NewV7().String(), tid)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "23514", pgErr.Code)
	require.Equal(t, "chk_crm_leads_phone_unless_imported", pgErr.ConstraintName)
}

// Two customers of one chunk with one phone: the index refuses the second, and the chunk writes
// nothing (the importer's dry run names the row before it lands, Task 8).
func TestLeadRepository_OneChunkWithOnePhoneTwiceWritesNothing(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importID, member := ids.NewV7().String(), uuid.NewString()
	a := importedCustomer(t, tid, crmlead.Profile{ContactName: "First", PhoneE164: "+919876500009"}, importID, member, uuid.Nil)
	b := importedCustomer(t, tid, crmlead.Profile{ContactName: "Second", PhoneE164: "+919876500009"}, importID, member, uuid.Nil)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{a, b}), crmlead.ErrPhoneTaken)
	_, err := repo.GetByID(ctx, tid, a.ID())
	require.ErrorIs(t, err, crmlead.ErrNotFound)
}

// The adapter and crmleadtest.FakeRepository agree on phones (the fake's tests run the same cases):
// uq_crm_leads_tenant_manual_phone leaves purchased leads out, so an imported customer lands beside a
// purchased lead of the same phone, and ListByPhones names the oldest holder, the purchased one
// included (the workbook import asks it first and sends such a row back to be fixed).
func TestLeadRepository_AnImportedCustomerMayShareAPurchasedLeadsPhone(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	snap := newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String())
	snap.MobileE164 = "+919829012345"
	bought, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, snap, importedAt.Add(-time.Hour))
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, bought))

	c := importedCustomer(t, tid, crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919829012345"}, ids.NewV7().String(), uuid.NewString(), uuid.Nil)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{c}))

	held, err := repo.ListByPhones(ctx, tid, []string{"+919829012345", "", "+919000000000"})
	require.NoError(t, err)
	require.Equal(t, map[string]crmlead.ID{"+919829012345": bought.ID()}, held, "the oldest holder, the purchased lead")

	other := tenant.ID(ids.NewV7().String())
	held, err = repo.ListByPhones(ctx, other, []string{"+919829012345"})
	require.NoError(t, err)
	require.Empty(t, held, "another company's leads are not named")
}

// A chunk whose phone an earlier chunk landed is refused whole by the index (the import pre-checks it
// with ListByPhones and names the row instead).
func TestLeadRepository_APhoneAnEarlierChunkLandedIsTaken(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	member := uuid.NewString()
	first := importedCustomer(t, tid, crmlead.Profile{ContactName: "First", PhoneE164: "+919829012346"}, ids.NewV7().String(), member, uuid.Nil)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{first}))
	second := importedCustomer(t, tid, crmlead.Profile{ContactName: "Second", PhoneE164: "+919829012346"}, ids.NewV7().String(), member, uuid.Nil)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{second}), crmlead.ErrPhoneTaken)

	held, err := repo.ListByPhones(ctx, tid, []string{"+919829012346"})
	require.NoError(t, err)
	require.Equal(t, map[string]crmlead.ID{"+919829012346": first.ID()}, held)
}

// An imported customer keeps its PAN and email (the extra profile).
func TestLeadRepository_AnImportedCustomerKeepsItsPANAndEmail(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	c := importedCustomer(t, tid, crmlead.Profile{ContactName: "Sharma Medicals",
		Extra: crmlead.ExtraProfile{PanNumber: "ABCDE1234F", HasPan: true, Email: "accounts@sharma.test"}}, ids.NewV7().String(), uuid.NewString(), uuid.Nil)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{c}))
	got, err := repo.GetByID(ctx, tid, c.ID())
	require.NoError(t, err)
	require.Equal(t, crmlead.ExtraProfile{PanNumber: "ABCDE1234F", HasPan: true, Email: "accounts@sharma.test"}, got.Profile().Extra)
}

// The workbook import's phone pre-check (a chunk's phones at once) reads the (tenant, phone) index, under a
// custom and a generic plan: never a scan of the company's leads.
func TestLeadsHoldingPhones_UsesThePhoneIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := crmSeedOwner(t, "hp")
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
		SELECT gen_random_uuid(), md5('hp' || (g % 6))::uuid, 'new', 'warm', 'Phone Lead ' || g,
		       '+9197' || lpad((g % 100000000)::text, 8, '0'), now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail("hp", 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('hp0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/crm_leads.sql", "ListLeadsHoldingPhones")
	phones := make([]string, 0, 500) // a chunk's worth
	for i := range 500 {
		phones = append(phones, "+9197"+fmt.Sprintf("%08d", i*6))
	}
	args := st.Args(t, []any{tenantID}, map[string]any{"phones": phones})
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
		require.Equal(t, []string{"idx_crm_leads_tenant_phone"}, pgtest.IndexNames(got), "%s plan does not read the phone index:\n%s", mode, got)
		require.NotContains(t, got, "Seq Scan", "%s plan scans the whole table:\n%s", mode, got)
	}
}

// A company's source key belongs to one customer: a second lead under the same key (of the same or another
// import) is refused whole, another company may use the key, and the key read answers lead and import.
func TestCrmLeadRepository_SourceKeyIsUnique(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	member := uuid.NewString()
	withKey := func(tid tenant.ID, importID uuid.UUID, key, name string) *crmlead.CrmLead {
		l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: name},
			bulkimport.Origin{ImportID: importID, SourceKey: key}, member, uuid.Nil, importedAt)
		require.NoError(t, err)
		return l
	}
	imp := uuid.New()
	first := withKey(tid, imp, "C1", "First")
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{first}))

	require.ErrorIs(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{withKey(tid, uuid.New(), "C1", "Second")}), crmlead.ErrSourceKeyTaken)
	require.NoError(t, repo.AddMany(ctx, other, []*crmlead.CrmLead{withKey(other, uuid.New(), "C1", "Elsewhere")}))

	got, err := repo.ListIDsBySourceKeys(ctx, tid, []string{"C1", "C2"})
	require.NoError(t, err)
	require.Equal(t, map[string]crmlead.Keyed{"C1": {ID: first.ID(), ImportID: imp}}, got)
}

// A chunk's customers are registered by ONE integration event, however many the chunk lands (design §4.8):
// the Registered events of AddMany reach the outbox in the chunk's transaction as one batch.
//
// arch-test:no-parallel — outbox-observing test; uses TruncateAll.
func TestCrmLeadRepository_AddMany_OneRegisteredEventPerChunk(t *testing.T) {
	sharedPG.TruncateAll(t)
	pool := crmRepoFixture(t)
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid := tenant.ID(ids.NewV7().String())
	imp := uuid.New()
	var ls []*crmlead.CrmLead
	for i := range 3 {
		l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: fmt.Sprintf("Customer %d", i)},
			bulkimport.Origin{ImportID: imp, SourceKey: fmt.Sprintf("C%d", i)}, uuid.NewString(), uuid.Nil, importedAt)
		require.NoError(t, err)
		ls = append(ls, l)
	}
	require.NoError(t, repo.AddMany(t.Context(), tid, ls))

	rows := messagingtest.DrainOutbox(t.Context(), t, pool)
	require.Equal(t, []string{"crm.leads_registered.v1"}, messagingtest.EventTypes(rows))
}
