//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — reads the definition of the phone index from pg_indexes: the predicate is
// the contract under test (preflight m7), and no repository method exposes it.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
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
	l, err := crmlead.NewImported(crmlead.ID(ids.NewV7().String()), tid, p, importID, membership, operator, importedAt)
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
