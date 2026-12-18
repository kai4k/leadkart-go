//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds 60,000 leads in one statement as the schema owner and plans the SHIPPED
// statement text of the imported slice (the partial index is the contract under test).

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A leads-workbook lead lands at its stage with its lost reason, product ranges, dosage forms and the next
// step its row named; PendingSteps reads that step back and ClearStep forgets it, idempotently.
func TestLeadRepository_ImportedLeadsKeepTheirStateAndNextStep(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	importID, member := uuid.New(), ids.NewV7().String()
	due := time.Date(2027, 1, 5, 4, 30, 0, 0, time.UTC)
	mk := func(key string, st crmlead.ImportedState, p crmlead.Profile) *crmlead.CrmLead {
		l, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tid, p, bulkimport.Origin{ImportID: importID, SourceKey: key}, st, member, uuid.Nil, importedAt)
		require.NoError(t, err)
		return l
	}
	live := mk("L1", crmlead.ImportedState{Stage: crmlead.StageNegotiation, Temperature: crmlead.TemperatureHot, PendingNote: "met at the fair", PendingFollowUpAt: due},
		crmlead.Profile{ContactName: "Asha Pharma", ProductRanges: []string{"Cardiac", "Derma"}, DosageForms: []string{"Tablet"}})
	lost := mk("L2", crmlead.ImportedState{Stage: crmlead.StageLost, Temperature: crmlead.TemperatureDead, LostReason: "bought elsewhere"}, crmlead.Profile{ContactName: "Gone Pharma"})
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{live, lost}))

	got, err := repo.GetByID(ctx, tid, live.ID())
	require.NoError(t, err)
	require.Equal(t, crmlead.StageNegotiation, got.Stage())
	require.Equal(t, crmlead.TemperatureHot, got.Temperature())
	require.Equal(t, []string{"Cardiac", "Derma"}, got.Profile().ProductRanges)
	require.Equal(t, []string{"Tablet"}, got.Profile().DosageForms)
	gotLost, err := repo.GetByID(ctx, tid, lost.ID())
	require.NoError(t, err)
	require.Equal(t, crmlead.StageLost, gotLost.Stage())
	require.Equal(t, "bought elsewhere", gotLost.LostReason())
	require.Equal(t, member, gotLost.LostByMembershipID())
	require.False(t, gotLost.LostAt().IsZero())

	steps, err := repo.PendingSteps(ctx, tid, []string{live.ID().String(), lost.ID().String()})
	require.NoError(t, err)
	require.Len(t, steps, 1, "the lost lead named no step")
	require.Equal(t, live.ID().String(), steps[0].LeadID)
	require.Equal(t, "met at the fair", steps[0].Note)
	require.True(t, due.Equal(steps[0].FollowUpAt))
	require.Equal(t, member, steps[0].Importer)
	require.Empty(t, steps[0].Owner)
	require.Equal(t, importID, steps[0].ImportID)
	require.Equal(t, "L1", steps[0].SourceKey)

	require.NoError(t, repo.ClearStep(ctx, tid, live.ID().String()))
	require.NoError(t, repo.ClearStep(ctx, tid, live.ID().String()), "forgetting twice is fine")
	steps, err = repo.PendingSteps(ctx, tid, []string{live.ID().String()})
	require.NoError(t, err)
	require.Empty(t, steps)
}

// ?source=imported in a company of 60,000 leads, a tenth of them imported, reads the imported slice in order through
// its own partial index, no Sort (the ordinary statement; it no longer routes to the customers statement, which
// holds converted leads only). The scoped form (one member's leads, the LATERAL arm of a rep or team list) reads the
// member's imported leads in order through the stored imported_assignee column's index, no Sort, whatever the
// owners look like: imported leads spread over eight members (a few pages each), or one member holding most of
// them (several pages).
func TestImportedLeadsRead_SpreadOverManyOwners(t *testing.T) {
	rows := importedSliceRows(t, "il", `md5('ia' || ((g / 10) % 8))::uuid`)
	require.Len(t, rows, 2, "the company read and the member-scoped read")
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}

func TestImportedLeadsRead_ConcentratedOnOneOwner(t *testing.T) {
	rows := importedSliceRows(t, "ic", `CASE WHEN (g / 10) % 10 < 8 THEN md5('ia0')::uuid ELSE md5('ia' || ((g / 10) % 30))::uuid END`)
	require.Len(t, rows, 2, "the company read and the member-scoped read")
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}

// A member holding less than a page of imported leads (thirty members share the slice): the walk is the same plan, never the
// planner's pick between a walk and a sort of the member's rows (which flipped with the stats sample under -shuffle).
func TestImportedLeadsRead_ASmallBookWalksUnderAPage(t *testing.T) {
	rows := importedSliceRows(t, "is", `md5('ia' || ((g / 30) % 60))::uuid`)
	require.Len(t, rows, 2, "the company read and the member-scoped read")
	pgtest.SortGate(t, sharedPG.Pool(), rows)
}

// importedSliceRows seeds six companies of 10,000 leads under tag, a tenth imported with owners by assignee (SQL over
// g), and returns the SortGate rows of the company and the member-scoped imported reads of company 0 for member ia0.
func importedSliceRows(t *testing.T, tag, assignee string) []pgtest.SortGateRow {
	t.Helper()
	ctx := t.Context()
	owner := crmSeedOwner(t, tag)
	_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, import_id, source_key, import_kind, operator_person_id, assignee_membership_id, created_at)
		SELECT gen_random_uuid(), md5($1::text || (g % 6))::uuid,
		       CASE WHEN g % 10 = 0 THEN 'interested' ELSE 'new' END, 'warm', 'Lead ' || g, '+9198' || lpad(g::text, 8, '0'),
		       CASE WHEN g % 10 = 0 THEN NULL ELSE gen_random_uuid() END,
		       CASE WHEN g % 10 = 0 THEN md5('ii' || (g % 6))::uuid END,
		       CASE WHEN g % 10 = 0 THEN 'k' || g END,
		       CASE WHEN g % 10 = 0 THEN 'leads' END,
		       CASE WHEN g % 10 = 0 THEN md5('io')::uuid END,
		       CASE WHEN g % 10 = 0 THEN `+assignee+` END,
		       now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`, tag)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, crmTail(tag, 6), "crm.crm_leads")
	_, err = owner.Exec(ctx, `ANALYZE crm.crm_leads`)
	require.NoError(t, err)
	var tenantID, member uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || '0')::uuid, md5('ia0')::uuid`, tag).Scan(&tenantID, &member))
	company := leadListNamed(tenantID, map[string]any{"source_set": true, "want_imported": true})
	scoped := leadListNamed(tenantID, map[string]any{"source_set": true, "want_imported": true, "owner_restricted": true, "owner_member": member})
	stmt := pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListCrmLeadsByCreatedDesc")
	walk := pgtest.ShippedStatement(t, "sql/crm_lead_lists.sql", "ListImportedMemberCrmLeadsPage")
	return []pgtest.SortGateRow{
		{Name: "imported company", Statement: stmt, Named: company, Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"idx_crm_leads_tenant_imported_created"}},
		{Name: "imported scoped to one member", Statement: walk, Named: scoped, Tenant: tenantID.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"crm_leads_pkey", "idx_crm_leads_tenant_imported_assignee_created"}},
	}
}

// A customer and a lead may carry the same source key (one key space per import kind); a second lead with the
// key is ErrSourceKeyTaken, and each read names its kind.
func TestLeadRepository_AKeyIsUniquePerImportKind(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	member := ids.NewV7().String()
	origin := bulkimport.Origin{ImportID: uuid.New(), SourceKey: "17"}
	cust, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Customer"}, origin, member, uuid.Nil, importedAt)
	require.NoError(t, err)
	lead, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Lead"}, origin,
		crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, member, uuid.Nil, importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{cust, lead}))

	asCustomers, err := repo.ListIDsBySourceKeys(ctx, tid, bulkimport.KindCustomers, []string{"17"})
	require.NoError(t, err)
	asLeads, err := repo.ListIDsBySourceKeys(ctx, tid, bulkimport.KindLeads, []string{"17"})
	require.NoError(t, err)
	require.Equal(t, cust.ID(), asCustomers["17"].ID)
	require.Equal(t, lead.ID(), asLeads["17"].ID)

	again, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Lead twin"}, origin,
		crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, member, uuid.Nil, importedAt)
	require.NoError(t, err)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{again}), crmlead.ErrSourceKeyTaken)
}

// FilersOf names, per lead, its current owner and its creator (the follow-up author's fallbacks), only for leads of
// the company asked: another company's lead and an unknown id are absent.
func TestLeadRepository_FilersOfNamesOwnerAndCreator(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid, other := tenant.ID(ids.NewV7().String()), tenant.ID(ids.NewV7().String())
	creator, owner := ids.NewV7().String(), ids.NewV7().String()
	mk := func(tn tenant.ID, key string) *crmlead.CrmLead {
		l, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tn, crmlead.Profile{ContactName: key},
			bulkimport.Origin{ImportID: uuid.New(), SourceKey: key}, crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm}, creator, uuid.Nil, importedAt)
		require.NoError(t, err)
		return l
	}
	unowned, owned, foreign := mk(tid, "u"), mk(tid, "o"), mk(other, "f")
	require.NoError(t, owned.Assign(owner, creator, "", importedAt))
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{unowned, owned}))
	require.NoError(t, repo.AddMany(ctx, other, []*crmlead.CrmLead{foreign}))

	got, err := repo.FilersOf(ctx, tid, []crmlead.ID{unowned.ID(), owned.ID(), foreign.ID(), crmlead.ID(ids.NewV7().String())})
	require.NoError(t, err)
	require.Len(t, got, 2, "another company's lead and an unknown id are absent")
	require.Equal(t, crmlead.Filer{Creator: creator}, got[unowned.ID()])
	require.Equal(t, crmlead.Filer{Assignee: owner, Creator: creator}, got[owned.ID()])
	none, err := repo.FilersOf(ctx, tid, nil)
	require.NoError(t, err)
	require.Empty(t, none)
}

// One member's imported leads page newest first through the seek walk: every lead of the member once, none of another member's,
// the cursor the ordinary statement issues, each page filtered like any list (a stage filter drops the rest).
func TestImportedLeadsRead_AMembersBookPagesNewestFirst(t *testing.T) {
	repo := importedLeadRepo(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	mine, other := ids.NewV7().String(), ids.NewV7().String()
	var batch []*crmlead.CrmLead
	var want []string
	for i := range 5 {
		l, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: fmt.Sprintf("Mine %d", i)},
			bulkimport.Origin{ImportID: uuid.New(), SourceKey: fmt.Sprintf("m%d", i)}, crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm},
			mine, uuid.Nil, importedAt.Add(time.Duration(i)*time.Minute))
		require.NoError(t, err)
		batch = append(batch, l)
		want = append([]string{l.Profile().ContactName}, want...) // newest first
	}
	for i := range 2 {
		l, err := crmlead.NewImportedLead(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: fmt.Sprintf("Other %d", i)},
			bulkimport.Origin{ImportID: uuid.New(), SourceKey: fmt.Sprintf("o%d", i)}, crmlead.ImportedState{Stage: crmlead.StageNew, Temperature: crmlead.TemperatureWarm},
			other, uuid.Nil, importedAt.Add(time.Duration(i)*time.Minute))
		require.NoError(t, err)
		batch = append(batch, l)
	}
	require.NoError(t, repo.AddMany(ctx, tid, batch))
	// the import step assigns an imported lead to its owner; here the creating member is the owner
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = created_by_membership_id WHERE tenant_id = $1`, tid.String())
	require.NoError(t, err)

	f := crmlead.ListFilter{Sources: []crmlead.Source{crmlead.SourceImported}, Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{mine}}}
	var got []string
	cursor := pagination.Cursor{}
	for pages := 0; pages < 5; pages++ {
		page, err := repo.ListSorted(ctx, tid, f, listquery.Sort{Key: "created", Dir: listquery.Desc}, cursor, 2)
		require.NoError(t, err)
		for _, l := range page.Items {
			got = append(got, l.Lead.Profile().ContactName)
		}
		if !page.HasMore {
			break
		}
		cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmLeads, tid), "created:desc", pagination.ValueTime)
		require.NoError(t, err)
	}
	require.Equal(t, want, got)

	f.Stages = []crmlead.Stage{crmlead.StageLost}
	page, err := repo.ListSorted(ctx, tid, f, listquery.Sort{Key: "created", Dir: listquery.Desc}, pagination.Cursor{}, 2)
	require.NoError(t, err)
	require.Empty(t, page.Items, "the stage filter applies in every step of the walk")
}
