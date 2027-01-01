//go:build integration

// arch-test:no-synctest — a real Postgres read; no clock to advance.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-parallel — the leads are platform-wide and the browse counts them.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

type browseFixture struct {
	pool    *pgxpool.Pool
	t       *testing.T
	tx      *pg.Transactor
	leads   *adapters.PlatformLeadRepository
	contact *adapters.UnverifiedContactRepository
	reader  *adapters.BrowseReader
	handler query.BrowseMarketplaceHandler
	seq     int
}

type seedSpec struct {
	name, mobile, gst, pincode, city, state string
	order                                   leadform.OrderValue
	pub                                     platformlead.Publish
	verifiedAt                              time.Time
}

func newBrowseFixture(t *testing.T) *browseFixture {
	t.Helper()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	reader := adapters.NewBrowseReader(pool, tx)
	return &browseFixture{
		t: t, pool: pool, tx: tx, reader: reader,
		leads:   adapters.NewPlatformLeadRepository(pool, tx),
		contact: adapters.NewUnverifiedContactRepository(pool, tx),
		handler: query.NewBrowseMarketplaceHandler(reader, nowUTC),
	}
}

// seed publishes one lead (and its source contact) and answers its id and its contact id.
func (f *browseFixture) seed(s seedSpec) (platformlead.ID, unverifiedcontact.ID) {
	f.t.Helper()
	f.seq++
	if s.name == "" {
		s.name = fmt.Sprintf("Ramesh Traders %d", f.seq)
	}
	if s.mobile == "" {
		s.mobile = fmt.Sprintf("+9198765%05d", f.seq)
	}
	if s.pincode == "" {
		s.pincode = "411001"
	}
	if s.city == "" {
		s.city = "Pune"
	}
	if s.state == "" {
		s.state = "Maharashtra"
	}
	if s.order == "" {
		s.order = leadform.OrderValueUpto25000
	}
	if s.pub.Tier == "" {
		s.pub = platformleadtest.Publish()
	}
	if s.verifiedAt.IsZero() {
		s.verifiedAt = nowUTC().Add(-time.Duration(f.seq) * time.Hour)
	}
	form, err := leadform.New(leadform.Input{
		ContactName: s.name, MobileE164: s.mobile, Email: fmt.Sprintf("raw%d@secret.test", f.seq), Pincode: s.pincode,
		City: s.city, District: s.city, State: s.state, Street: "12 Hidden Lane",
		HasGst: s.gst != "", GstNumber: s.gst, BusinessType: leadform.BusinessTypePCD,
		MedicineSystem: leadform.MedicineSystemAllopathic, ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"},
		OrderValue: s.order, BuyTimeline: leadform.BuyTimelineWithin15Days,
	})
	if err != nil {
		f.t.Fatalf("form: %v", err)
	}
	agent := unverifiedcontact.MembershipID(ids.NewV7().String())
	cid := unverifiedcontact.ID(ids.NewV7().String())
	c, err := unverifiedcontact.New(cid, form, agent, s.verifiedAt)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.tx.WithinTx(f.t.Context(), pg.TxScopePlatform, func(ctx context.Context) error { return f.contact.Add(ctx, c) }); err != nil {
		f.t.Fatalf("seed contact: %v", err)
	}
	id := platformlead.ID(ids.NewV7().String())
	l, err := platformlead.NewFromUnverifiedContact(id, cid, form, agent, s.pub, s.verifiedAt)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.tx.WithinTx(f.t.Context(), pg.TxScopePlatform, func(ctx context.Context) error { return f.leads.Add(ctx, l) }); err != nil {
		f.t.Fatalf("seed lead: %v", err)
	}
	return id, cid
}

func (f *browseFixture) buy(id platformlead.ID, tenant platformlead.TenantID) {
	f.t.Helper()
	err := f.leads.UpdateByID(f.t.Context(), id, func(l *platformlead.PlatformLead) (bool, error) {
		return true, platformleadtest.Buy(l, ids.NewV7().String(), tenant, unverifiedcontact.MembershipID(ids.NewV7().String()), 50000, nowUTC())
	})
	if err != nil {
		f.t.Fatalf("buy: %v", err)
	}
}

func newTenant() platformlead.TenantID { return platformlead.TenantID(ids.NewV7().String()) }

var newestDesc = listquery.Sort{Key: query.SortLastVerifiedAt, Dir: listquery.Desc}

func (f *browseFixture) browse(tenant platformlead.TenantID, sort listquery.Sort, flt query.MarketplaceFilter) []query.MarketplaceLead {
	f.t.Helper()
	p, err := f.handler.Handle(f.t.Context(), query.BrowseMarketplaceQuery{TenantID: tenant, Sort: sort, Filter: flt, PageSize: 100})
	if err != nil {
		f.t.Fatalf("browse: %v", err)
	}
	return p.Items
}

func idsOf(rows []query.MarketplaceLead) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func contains(rows []query.MarketplaceLead, id platformlead.ID) bool {
	for _, r := range rows {
		if r.ID == id.String() {
			return true
		}
	}
	return false
}

func TestBrowse_OwnedLeadsLeftOut(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	owned, _ := f.seed(seedSpec{})
	other, _ := f.seed(seedSpec{})
	a, b := newTenant(), newTenant()
	f.buy(owned, a)

	if rows := f.browse(a, newestDesc, query.MarketplaceFilter{}); contains(rows, owned) || !contains(rows, other) {
		t.Fatalf("buyer sees %v", idsOf(rows))
	}
	if rows := f.browse(b, newestDesc, query.MarketplaceFilter{}); !contains(rows, owned) || !contains(rows, other) {
		t.Fatalf("another company sees %v", idsOf(rows))
	}
}

func TestBrowse_UnlistedLeadIsNotBrowsable(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	id, _ := f.seed(seedSpec{})
	owner, other := newTenant(), newTenant()
	f.buy(id, owner)
	err := f.leads.UpdateByID(t.Context(), id, func(l *platformlead.PlatformLead) (bool, error) {
		return true, l.Unlist("test", nowUTC())
	})
	if err != nil {
		t.Fatal(err)
	}
	if rows := f.browse(other, newestDesc, query.MarketplaceFilter{}); contains(rows, id) {
		t.Fatal("an unlisted lead is browsable")
	}
	if _, err := f.reader.GetMarketplaceLead(t.Context(), other, id); !errors.Is(err, platformlead.ErrNotFound) {
		t.Fatalf("other company reads an unlisted lead: %v", err)
	}
	d, err := f.reader.GetMarketplaceLead(t.Context(), owner, id)
	if err != nil {
		t.Fatalf("the owner reads its lead: %v", err)
	}
	if d.PurchaseID == "" {
		t.Fatal("owner's detail lacks its purchase")
	}
}

func TestBrowse_SoldOutNotOwnedIsNotFound(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	pub := platformleadtest.Publish()
	pub.SaleLimit = 1
	id, _ := f.seed(seedSpec{pub: pub})
	f.buy(id, newTenant())
	other := newTenant()
	if rows := f.browse(other, newestDesc, query.MarketplaceFilter{}); contains(rows, id) {
		t.Fatal("a sold out lead is browsable")
	}
	if _, err := f.reader.GetMarketplaceLead(t.Context(), other, id); !errors.Is(err, platformlead.ErrNotFound) {
		t.Fatalf("sold out and not owned: %v", err)
	}
}

// The browse answers the mask, never the raw name or pincode, and no search arm confirms a raw value.
func TestBrowse_IdentityMaskedAndNotSearchable(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	id, _ := f.seed(seedSpec{name: "Ramesh Kumar Medical Stores", mobile: "+919812345678", gst: "27AAAAA0000A1Z5", pincode: "411057"})
	rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{})
	if len(rows) != 1 || rows[0].ID != id.String() {
		t.Fatalf("rows %v", idsOf(rows))
	}
	got := fmt.Sprintf("%+v", rows[0])
	if rows[0].MaskedName != "R*** K*** Medical Stores" || rows[0].MaskedPincode != "411***" {
		t.Fatalf("mask %q %q", rows[0].MaskedName, rows[0].MaskedPincode)
	}
	for _, raw := range []string{"Ramesh", "Kumar", "9812345678", "27AAAAA0000A1Z5", "411057", "secret.test", "Hidden Lane"} {
		if strings.Contains(got, raw) {
			t.Errorf("the card carries %q: %s", raw, got)
		}
	}
	for _, q := range [][]string{{"ramesh"}, {"kumar"}, {"9812345678"}, {"27aaaaa0000a1z5"}, {"411057"}} {
		if rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{Q: q}); len(rows) != 0 {
			t.Errorf("search %v confirms the lead", q)
		}
	}
	if rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{Q: []string{"pun"}}); len(rows) != 1 {
		t.Errorf("a city prefix finds %d", len(rows))
	}
	if rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{PincodePrefixes: []string{"411"}}); len(rows) != 1 {
		t.Errorf("the pincode prefix finds %d", len(rows))
	}
	if rows := f.browse(newTenant(), newestDesc, query.MarketplaceFilter{PincodePrefixes: []string{"412"}}); len(rows) != 0 {
		t.Errorf("another prefix finds %d", len(rows))
	}
	d, err := f.reader.GetMarketplaceLead(t.Context(), newTenant(), id)
	if err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprintf("%+v", d); strings.Contains(s, "Ramesh") || strings.Contains(s, "411057") || strings.Contains(s, "9812345678") {
		t.Fatalf("the detail carries a raw value: %s", s)
	}
}

func TestBrowse_Filters(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	prem := platformleadtest.Publish()
	prem.Tier, prem.SaleLimit, prem.BasePricePaisa = platformlead.TierPremium, 1, 90000
	pune, _ := f.seed(seedSpec{})
	goa, _ := f.seed(seedSpec{city: "Panaji", state: "Goa", pincode: "403001", gst: "30AAAAA0000A1Z5", pub: prem, order: leadform.OrderValueAbove50000})
	t1 := newTenant()
	cases := []struct {
		name string
		flt  query.MarketplaceFilter
		want []platformlead.ID
	}{
		{"state", query.MarketplaceFilter{States: []string{"Goa"}}, []platformlead.ID{goa}},
		{"tier", query.MarketplaceFilter{Tiers: []string{"premium"}}, []platformlead.ID{goa}},
		{"exclusive", query.MarketplaceFilter{Exclusive: new(true)}, []platformlead.ID{goa}},
		{"has gst", query.MarketplaceFilter{HasGst: new(true)}, []platformlead.ID{goa}},
		{"order value", query.MarketplaceFilter{OrderValues: []string{"Upto25000"}}, []platformlead.ID{pune}},
		{"price max", query.MarketplaceFilter{PriceMaxPaisa: new(int64(60000))}, []platformlead.ID{pune}},
		{"price min", query.MarketplaceFilter{PriceMinPaisa: new(int64(60000))}, []platformlead.ID{goa}},
		{"slots min", query.MarketplaceFilter{SlotsMin: new(2)}, []platformlead.ID{pune}},
		{"product", query.MarketplaceFilter{ProductRanges: []string{"Antibiotics"}}, []platformlead.ID{pune, goa}},
		{"search two words", query.MarketplaceFilter{Q: []string{"pan", "goa"}}, []platformlead.ID{goa}},
		{"one lead", query.MarketplaceFilter{LeadID: goa.String()}, []platformlead.ID{goa}},
		{"one lead outside the filter", query.MarketplaceFilter{LeadID: goa.String(), States: []string{"Kerala"}}, nil},
		{"none", query.MarketplaceFilter{States: []string{"Kerala"}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rows := f.browse(t1, newestDesc, c.flt)
			if len(rows) != len(c.want) {
				t.Fatalf("got %v want %v", idsOf(rows), c.want)
			}
			for _, w := range c.want {
				if !contains(rows, w) {
					t.Fatalf("missing %s in %v", w, idsOf(rows))
				}
			}
		})
	}
}

// Every offered sort walks the whole set in pages without a row twice or missing, ties on the sort value included.
func TestBrowse_EachSortPagesWithNoRowTwice(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	const n = 8
	for i := range n {
		pub := platformleadtest.Publish()
		pub.SaleLimit = 2 + i%3
		pub.BasePricePaisa = int64(40000 + (i%3)*10000) // ties on the price
		order := []leadform.OrderValue{leadform.OrderValueBelow5000, leadform.OrderValueUpto25000, leadform.OrderValueAbove50000}[i%3]
		f.seed(seedSpec{pub: pub, order: order, verifiedAt: nowUTC().Add(-time.Duration(i/2) * time.Hour)}) // ties on the time
	}
	kinds := map[string]pagination.ValueKind{
		query.SortLastVerifiedAt: pagination.ValueTime, query.SortPrice: pagination.ValueNum,
		query.SortSlots: pagination.ValueTimeNum, query.SortOrderValue: pagination.ValueTimeNum,
	}
	for _, s := range []listquery.Sort{
		newestDesc,
		{Key: query.SortPrice, Dir: listquery.Asc}, {Key: query.SortPrice, Dir: listquery.Desc},
		{Key: query.SortSlots, Dir: listquery.Desc}, {Key: query.SortOrderValue, Dir: listquery.Desc},
	} {
		t.Run(s.String(), func(t *testing.T) {
			t.Parallel()
			tenant := newTenant()
			seen := map[string]bool{}
			var cur pagination.Cursor
			for range n + 2 {
				p, err := f.handler.Handle(t.Context(), query.BrowseMarketplaceQuery{TenantID: tenant, Sort: s, Cursor: cur, PageSize: 3})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range p.Items {
					if seen[r.ID] {
						t.Fatalf("%s twice", r.ID)
					}
					seen[r.ID] = true
				}
				if !p.HasMore {
					break
				}
				if cur, err = pagination.DecodeFor(p.NextCursor, pagination.BindTenant(pagination.ListPlatformMarketplaceLeads, tenant), s.String(), kinds[s.Key]); err != nil {
					t.Fatal(err)
				}
			}
			if len(seen) != n {
				t.Fatalf("walked %d of %d", len(seen), n)
			}
		})
	}
}

func TestLeadDetail_ShowsTheCallsWithoutNotes(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	id, cid := f.seed(seedSpec{})
	calls := adapters.NewVerificationCallRepository(platformPool(t), f.tx)
	c, err := verificationcall.New(verificationcall.ID(ids.NewV7().String()), cid, verificationcall.OutcomeVerified,
		"owner said call back about 12 Hidden Lane", time.Time{}, time.Time{}, unverifiedcontact.MembershipID(ids.NewV7().String()), nowUTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error { return calls.Add(ctx, c) }); err != nil {
		t.Fatal(err)
	}
	d, err := f.reader.GetMarketplaceLead(t.Context(), newTenant(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Calls) != 1 || d.Calls[0].Outcome != "verified" {
		t.Fatalf("calls %+v", d.Calls)
	}
	if strings.Contains(fmt.Sprintf("%+v", d), "Hidden Lane") {
		t.Fatal("a call note reached the detail")
	}
}

// The light existence probe agrees with the detail read: a listed lead is visible, an unlisted one is not (to a company that does not
// hold it), a sold-out one is visible only to its buyer, and an id that names nothing is not.
func TestBrowse_TheVisibilityProbeAgreesWithTheDetailRead(t *testing.T) {
	t.Parallel()
	f := newBrowseFixture(t)
	listed, _ := f.seed(seedSpec{})
	pub := platformleadtest.Publish()
	pub.SaleLimit = 1
	soldOut, _ := f.seed(seedSpec{pub: pub})
	buyer, other := newTenant(), newTenant()
	f.buy(soldOut, buyer)
	for name, c := range map[string]struct {
		tenant platformlead.TenantID
		id     platformlead.ID
		want   bool
	}{
		"listed, anyone":       {other, listed, true},
		"sold out, its buyer":  {buyer, soldOut, true},
		"sold out, a stranger": {other, soldOut, false},
		"no such lead":         {other, platformlead.ID(ids.NewV7().String()), false},
		"not a uuid":           {other, "nope", false},
	} {
		got, err := f.reader.MarketplaceLeadVisible(t.Context(), c.tenant, c.id)
		if err != nil || got != c.want {
			t.Fatalf("%s: visible = %v, %v; want %v", name, got, err, c.want)
		}
	}
}
