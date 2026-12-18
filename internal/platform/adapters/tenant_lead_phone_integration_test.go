//go:build integration

// arch-test:no-synctest — the proofs run against a real Postgres; there is no clock-only seam to fake.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-parallel — the fixtures truncate the shared database.
// arch-test:raw-sql-justified — the plan gate sets the seeded leads' phone stand-ins in one statement as the schema owner (the repository keys one lead at a time).

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// browseTestKeyer keys the fixtures' leads and the projection alike, as cmd/api and cmd/worker share one secret.
var browseTestKeyer = adapters.NewPhoneKeyer([]byte("browse-test-secret"))

func ids1() string { return ids.NewV7().String() }

// The projection answers "does this company hold this lead's number": a number it holds is flagged on the browse and the lead's own
// page, left out by hide_in_crm, replaced when the CRM lead's number changes, never replaced by an older event, and never the
// company's neighbour's.
func TestTenantLeadPhones_FlagHideReplaceAndOrder(t *testing.T) {
	f := newBrowseFixture(t)
	phones := adapters.NewTenantLeadPhones(platformPool(t), f.tx, browseTestKeyer)
	const mobile = "+919811100123"
	lead, _ := f.seed(seedSpec{mobile: mobile})
	company, neighbour := newTenant(), newTenant()
	crmLead := ids1()
	t0 := nowUTC()

	held, err := phones.Holds(t.Context(), company, lead)
	require.NoError(t, err)
	require.False(t, held, "nothing projected yet")

	require.NoError(t, phones.Upsert(t.Context(), company, []command.LeadPhone{{LeadID: crmLead, PhoneE164: mobile}}, t0))
	require.NoError(t, phones.Upsert(t.Context(), company, []command.LeadPhone{{LeadID: crmLead, PhoneE164: mobile}}, t0), "a replay writes the same row")
	held, _ = phones.Holds(t.Context(), company, lead)
	require.True(t, held)
	held, _ = phones.Holds(t.Context(), neighbour, lead)
	require.False(t, held, "another company's CRM does not hold it")

	got := f.browse(company, newestDesc, query.MarketplaceFilter{})
	require.Len(t, got, 1)
	require.True(t, got[0].InCrm)
	require.False(t, f.browse(neighbour, newestDesc, query.MarketplaceFilter{})[0].InCrm)
	hide := true
	require.Empty(t, f.browse(company, newestDesc, query.MarketplaceFilter{HideInCrm: &hide}), "hide_in_crm leaves out what the CRM holds")
	require.Len(t, f.browse(neighbour, newestDesc, query.MarketplaceFilter{HideInCrm: &hide}), 1)
	detail, err := f.reader.GetMarketplaceLead(t.Context(), company, lead)
	require.NoError(t, err)
	require.True(t, detail.Lead.InCrm)

	// the CRM lead's number changes: the old number no longer marks the lead
	require.NoError(t, phones.Upsert(t.Context(), company, []command.LeadPhone{{LeadID: crmLead, PhoneE164: "+919811100124"}}, t0.Add(time.Minute)))
	held, _ = phones.Holds(t.Context(), company, lead)
	require.False(t, held)
	// an event older than the row changes nothing
	require.NoError(t, phones.Upsert(t.Context(), company, []command.LeadPhone{{LeadID: crmLead, PhoneE164: mobile}}, t0))
	held, _ = phones.Holds(t.Context(), company, lead)
	require.False(t, held, "the older event must not bring the old number back")
	// a lead whose number is cleared holds none
	require.NoError(t, phones.Upsert(t.Context(), company, []command.LeadPhone{{LeadID: crmLead}}, t0.Add(2*time.Minute)))
	held, _ = phones.Holds(t.Context(), company, lead)
	require.False(t, held)
}

// The two reads of the projection probe their keys: the page's leads by their key against the company's own rows (its key prefix, the lead policy reading
// the company's purchases), and the purchase's question by the one lead's key then the company's (company, number key): no Seq Scan beside a realistic table.
func TestTenantLeadPhoneStatements_ProbeTheirKeys(t *testing.T) {
	// arch-test:no-parallel — plans on one owner connection and ANALYZEs the tables
	tenantSeed := seedBrowseGate(t)
	conn, err := platformPool(t).Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	owner := ownerConn(t)
	// the leads' phone stand-ins: the seed's leads carry none, so the browsing company's CRM leads are matched to a tenth of them
	execAll(t, owner, tenantSeed.String(), `UPDATE platform.platform_leads SET phone_key = sha256(('n' || (abs(hashtext(id::text)) % 10000))::bytea)`)
	sharedPG.Analyze(t, "platform.platform_leads")
	var leadIDs []string
	require.NoError(t, func() error {
		rows, err := owner.Query(t.Context(), `SELECT id::text FROM platform.platform_leads ORDER BY id LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			leadIDs = append(leadIDs, id)
		}
		return rows.Err()
	}())
	require.Len(t, leadIDs, 50)

	rows := []pgtest.SortGateRow{
		{
			Name: "ListLeadsInCrm", Statement: pgtest.ShippedStatement(t, "sql/marketplace_browse.sql", "ListLeadsInCrm"),
			Named: map[string]any{"tenant": tenantSeed.String(), "ids": leadIDs}, Tenant: tenantSeed.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"idx_lp_tenant_purchased", "platform_leads_pkey", "tenant_lead_phones_pkey"},
		},
		{
			Name: "TenantHoldsLeadPhone", Statement: pgtest.ShippedStatement(t, "sql/tenant_lead_phones.sql", "TenantHoldsLeadPhone"),
			Named: map[string]any{"tenant_id": tenantSeed.String(), "lead_id": leadIDs[0]}, Tenant: tenantSeed.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"idx_lp_lead", "idx_tlp_tenant_phone", "platform_leads_pkey"},
		},
	}
	pgtest.SortGate(t, conn.Conn(), rows)
}

// A purchase keeps the CRM lead it landed on (and whether it was the company's already), found again by the purchase id alone.
func TestPurchaseCrmLink_PersistsAndIsFoundByPurchase(t *testing.T) {
	f := newBrowseFixture(t)
	lead, _ := f.seed(seedSpec{})
	company := newTenant()
	purchase := platformlead.PurchaseID(ids1())
	require.NoError(t, f.leads.UpdateByID(t.Context(), lead, func(l *platformlead.PlatformLead) (bool, error) {
		return true, platformleadtest.Buy(l, purchase.String(), company, unverifiedcontact.MembershipID(ids1()), 50000, nowUTC())
	}))

	found, err := f.leads.LeadIDByPurchase(t.Context(), purchase)
	require.NoError(t, err)
	require.Equal(t, lead, found)
	_, err = f.leads.LeadIDByPurchase(t.Context(), platformlead.PurchaseID(ids1()))
	require.ErrorIs(t, err, platformlead.ErrNotFound)

	crmLead := ids1()
	require.NoError(t, f.leads.UpdateByID(t.Context(), lead, func(l *platformlead.PlatformLead) (bool, error) {
		return l.LinkCrmLead(purchase, crmLead, true)
	}))
	// the purchases are hydrated by the locked read of an update, not by a plain read
	require.NoError(t, f.leads.UpdateByID(t.Context(), lead, func(l *platformlead.PlatformLead) (bool, error) {
		p, ok := l.Purchase(purchase)
		require.True(t, ok)
		require.Equal(t, crmLead, p.CRMLeadID())
		require.True(t, p.CRMLinkedExisting())
		return false, nil
	}))
}
