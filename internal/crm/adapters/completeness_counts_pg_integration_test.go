//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// nonZeroCounts is the counted fields some record misses.
func nonZeroCounts(counts []completeness.Count) map[string]int64 {
	out := map[string]int64{}
	for _, c := range counts {
		if c.Records > 0 {
			out[c.Field] = c.Records
		}
	}
	return out
}

// The counts' SQL predicates are the domain rule's mirror: for each customer gap field, one imported
// customer that misses exactly that field is the domain's [field], counts as {field, 1}, and is what the
// lead list's ?missing= filter finds.
//
// SQL-contract: CompletenessCustomerCounts against CrmLead.MissingFields and ListCustomerCrmLeadsPage's
// missing filter.
func TestCompletenessCounts_Crm_MatchTheDomain(t *testing.T) {
	t.Parallel()
	repo := importedLeadRepo(t)
	pool := crmRepoFixture(t)
	counter := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool))

	for _, field := range crmlead.GapFields() {
		// arch-test:serial — integration cases run one at a time (ADR 0062); each seeds a company of its own.
		t.Run(field, func(t *testing.T) {
			ctx := t.Context()
			tid := tenant.ID(ids.NewV7().String())
			p := crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919876500011", Pincode: "411001", AddressLine1: "Shop 4", StateCode: "27"}
			switch field {
			case crmlead.FieldPhone:
				p.PhoneE164 = ""
			case crmlead.FieldPincode:
				p.Pincode = ""
			case crmlead.FieldAddress:
				p.AddressLine1 = ""
			case crmlead.FieldStateCode:
				p.StateCode = ""
			case crmlead.FieldOwner:
			default:
				t.Fatalf("no case for customer field %q", field)
			}
			l := importedCustomer(t, tid, p, ids.NewV7().String(), "", uuid.New())
			if field != crmlead.FieldOwner {
				ownedBy(t, l, uuid.NewString())
			}
			require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{l}))

			require.Equal(t, []string{field}, completeness.Fields(l.MissingFields()))
			totals, counts, err := counter.Counts(ctx, tenancy.ID(tid))
			require.NoError(t, err)
			require.Equal(t, []completeness.Total{{Kind: completeness.KindCustomer, Records: 1, Incomplete: 1}}, totals)
			require.Equal(t, map[string]int64{field: 1}, nonZeroCounts(counts))
			page, err := repo.ListPage(ctx, tid, crmlead.ListFilter{Missing: field}, pagination.Cursor{}, 50)
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			require.Equal(t, l.ID(), page.Items[0].ID())
		})
	}
}

// The population is the customers, leads at stage converted (preflight M13; review t4: a lead's own
// missing_fields name its gaps at any stage, the counts stay the customers'): a prospect without a
// pincode or an address is no customer with gaps.
//
// SQL-contract: CompletenessCustomerCounts' stage = 'converted' filter.
func TestCompletenessCounts_Crm_CountsCustomersOnly(t *testing.T) {
	t.Parallel()
	repo := importedLeadRepo(t)
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	prospect, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "Prospect", PhoneE164: "+919876500012"},
		uuid.NewString(), importedAt)
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, prospect))
	require.NotEmpty(t, prospect.MissingFields(), "the prospect has gaps of its own")

	totals, counts, err := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool)).Counts(ctx, tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindCustomer}}, totals)
	require.Empty(t, nonZeroCounts(counts))
}

// The counts count customers, not gaps: a complete customer is counted and not incomplete; one missing
// two fields is one incomplete customer and one per field.
//
// SQL-contract: CompletenessCustomerCounts' incomplete against its per-field counts.
func TestCompletenessCounts_Crm_CountRecordsNotGaps(t *testing.T) {
	t.Parallel()
	repo := importedLeadRepo(t)
	pool := crmRepoFixture(t)
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	full := crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919876500013", Pincode: "411001", AddressLine1: "Shop 4", StateCode: "27"}
	complete := importedCustomer(t, tid, full, ids.NewV7().String(), "", uuid.New())
	ownedBy(t, complete, uuid.NewString())
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{complete}))
	require.Empty(t, complete.MissingFields())

	totals, counts, err := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool)).Counts(ctx, tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindCustomer, Records: 1}}, totals)
	require.Empty(t, nonZeroCounts(counts))

	twoGaps := full
	twoGaps.PhoneE164, twoGaps.Pincode, twoGaps.AddressLine1 = "+919876500014", "", ""
	gappy := importedCustomer(t, tid, twoGaps, ids.NewV7().String(), "", uuid.New())
	ownedBy(t, gappy, uuid.NewString())
	require.NoError(t, repo.AddMany(ctx, tid, []*crmlead.CrmLead{gappy}))
	require.ElementsMatch(t, []string{crmlead.FieldPincode, crmlead.FieldAddress}, completeness.Fields(gappy.MissingFields()))

	totals, counts, err = adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool)).Counts(ctx, tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindCustomer, Records: 2, Incomplete: 1}}, totals)
	require.Equal(t, map[string]int64{crmlead.FieldPincode: 1, crmlead.FieldAddress: 1}, nonZeroCounts(counts))
}
