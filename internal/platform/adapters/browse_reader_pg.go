package adapters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// BrowseReader is the pgx/sqlc read model of the marketplace browse and the lead detail ([query.MarketplaceBrowser],
// [query.MarketplaceLeadGetter]). It reads under the company's own scope, so row level security shows it only the leads it
// may see, and its statements select the public facts only: the real name, mobile, email, GSTIN, PAN, street and full
// pincode are never read (the masked name and masked pincode are columns of the lead). Each offered sort is a statement of
// its own over its own partial index; the filters are optional arms folded by a custom plan.
type BrowseReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewBrowseReader wires the reader.
func NewBrowseReader(pool *pgxpool.Pool, tx *pg.Transactor) *BrowseReader {
	return &BrowseReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.MarketplaceBrowser    = (*BrowseReader)(nil)
	_ query.MarketplaceLeadGetter = (*BrowseReader)(nil)
)

// BrowseMarketplace answers up to limit rows of the sort after cursor that the company has not bought.
func (r *BrowseReader) BrowseMarketplace(
	ctx context.Context, tenant platformlead.TenantID, sort listquery.Sort, f query.MarketplaceFilter, cursor pagination.Cursor, limit int,
) ([]query.MarketplaceLead, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return nil, fmt.Errorf("browse reader: tenant id: %w", err)
	}
	a := browseArgsOf(tid, f, limit)
	var out []query.MarketplaceLead
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenant.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var err error
		switch sort.String() {
		case "last_verified_at:desc":
			rows, e := q.BrowseNewest(ctx, a.newest(cursor))
			out, err = mapRows(rows, e, browseLead)
		case "price:asc":
			rows, e := q.BrowsePriceAsc(ctx, a.priceAsc(cursor))
			out, err = mapRows(rows, e, func(r db.BrowsePriceAscRow) query.MarketplaceLead { return browseLead(db.BrowseNewestRow(r)) })
		case "price:desc":
			rows, e := q.BrowsePriceDesc(ctx, a.priceDesc(cursor))
			out, err = mapRows(rows, e, func(r db.BrowsePriceDescRow) query.MarketplaceLead { return browseLead(db.BrowseNewestRow(r)) })
		case "slots:desc":
			rows, e := q.BrowseSlots(ctx, a.slots(cursor))
			out, err = mapRows(rows, e, func(r db.BrowseSlotsRow) query.MarketplaceLead { return browseLead(db.BrowseNewestRow(r)) })
		case "order_value:desc":
			rows, e := q.BrowseOrderValue(ctx, a.orderValue(cursor))
			out, err = mapRows(rows, e, func(r db.BrowseOrderValueRow) query.MarketplaceLead { return browseLead(db.BrowseNewestRow(r)) })
		default:
			err = fmt.Errorf("sort %q is not offered", sort.String())
		}
		if err == nil {
			err = markInCrm(ctx, q, a.tenant, out)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("browse reader: %w", err)
	}
	return out, nil
}

// GetMarketplaceLead answers one lead the company may see, with its verification history: the lead is read under the
// company's scope (a lead it may not see is no row), its calls under the platform's, after the lead was found.
func (r *BrowseReader) GetMarketplaceLead(ctx context.Context, tenant platformlead.TenantID, id platformlead.ID) (query.MarketplaceLeadDetail, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return query.MarketplaceLeadDetail{}, fmt.Errorf("browse reader: tenant id: %w", err)
	}
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return query.MarketplaceLeadDetail{}, platformlead.ErrNotFound
	}
	var (
		row     db.GetMarketplaceLeadRow
		found   bool
		inCrm   bool
		detail  query.MarketplaceLeadDetail
		contact pgtype.UUID
	)
	err = r.tx.JoinTxPgxTenant(ctx, tenant.String(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = r.q.WithTx(tx).GetMarketplaceLead(ctx, db.GetMarketplaceLeadParams{Tenant: pgconv.PgUUID(tid), ID: pgconv.PgUUID(lid)})
		switch {
		case err == nil:
			found = true
			held, herr := r.q.WithTx(tx).TenantHoldsLeadPhone(ctx, db.TenantHoldsLeadPhoneParams{TenantID: pgconv.PgUUID(tid), LeadID: pgconv.PgUUID(lid)})
			inCrm = held
			return herr
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		}
		return err
	})
	if err != nil {
		return detail, fmt.Errorf("browse reader: lead: %w", err)
	}
	if !found {
		return detail, platformlead.ErrNotFound
	}
	contact = row.SourceContactID
	detail = leadDetailOf(row)
	detail.Lead.InCrm = inCrm
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		calls, err := r.q.WithTx(tx).ListLeadVerificationHistory(ctx, contact)
		for _, c := range calls {
			detail.Calls = append(detail.Calls, query.VerificationCall{At: pgconv.TimeFromPg(c.LoggedAt), Outcome: c.OutcomeCode})
		}
		return err
	})
	if err != nil {
		return detail, fmt.Errorf("browse reader: verification history: %w", err)
	}
	return detail, nil
}

func leadDetailOf(row db.GetMarketplaceLeadRow) query.MarketplaceLeadDetail {
	base := row.BasePricePaisa
	if row.PriceOverridePaisa != nil {
		base = *row.PriceOverridePaisa
	}
	d := query.MarketplaceLeadDetail{
		Lead: query.MarketplaceLead{
			ID: pgconv.UUIDFromPg(row.ID).String(), MaskedName: row.MaskedName, MaskedPincode: row.MaskedPincode, City: row.City,
			District: row.District, State: row.StateGeo, BusinessType: row.BusinessType, MedicineSystem: row.MedicineSystem,
			ProductRanges: row.ProductRanges, DosageForms: row.DosageForms, OrderValue: row.OrderValue, BuyTimeline: row.BuyTimeline,
			HasDrugLicence: row.HasDrugLicence, HasGst: row.HasGst, GstVerified: row.GstVerified, Tier: row.Tier,
			SaleLimit: int(row.SaleLimit), PurchaseCount: int(row.PurchaseCount), PriceNowPaisa: row.CurrentPricePaisa,
			OrderValueRank: int(row.OrderValueRank), LastVerifiedAt: pgconv.TimeFromPg(row.LastVerifiedAt), VerifiedVia: row.VerifiedVia,
		},
		PublicNote: row.PublicNote, ConsentRecorded: row.ConsentRecorded, BasePaisa: base,
	}
	if row.PurchaseID.Valid {
		d.PurchaseID = pgconv.UUIDFromPg(row.PurchaseID).String()
	}
	return d
}

// mapRows maps a statement's rows to the read model.
func mapRows[R any](rows []R, err error, to func(R) query.MarketplaceLead) ([]query.MarketplaceLead, error) { // arch-test:bare-any-generic — a row mapper over the five generated row types.
	if err != nil {
		return nil, err
	}
	out := make([]query.MarketplaceLead, 0, len(rows))
	for _, r := range rows {
		out = append(out, to(r))
	}
	return out, nil
}

func browseLead(r db.BrowseNewestRow) query.MarketplaceLead {
	return query.MarketplaceLead{
		ID: pgconv.UUIDFromPg(r.ID).String(), MaskedName: r.MaskedName, MaskedPincode: r.MaskedPincode, City: r.City, District: r.District,
		State: r.StateGeo, BusinessType: r.BusinessType, MedicineSystem: r.MedicineSystem, ProductRanges: r.ProductRanges,
		DosageForms: r.DosageForms, OrderValue: r.OrderValue, BuyTimeline: r.BuyTimeline, HasDrugLicence: r.HasDrugLicence,
		HasGst: r.HasGst, GstVerified: r.GstVerified, Tier: r.Tier, SaleLimit: int(r.SaleLimit), PurchaseCount: int(r.PurchaseCount),
		PriceNowPaisa: r.CurrentPricePaisa, OrderValueRank: int(r.OrderValueRank), LastVerifiedAt: pgconv.TimeFromPg(r.LastVerifiedAt),
		VerifiedVia: r.VerifiedVia,
	}
}

// browseArgs are the filter arguments every statement shares, the optional ones nil when off.
type browseArgs struct {
	tenant                                                           pgtype.UUID
	states, districts, cities, pincodePrefixes                       []string
	businessTypes, medicineSystems, orderValues, buyTimelines, tiers []string
	productRanges, dosageForms, qTokens                              []string
	hasDrugLicence, hasGst, gstVerified, exclusive, hideInCrm        *bool
	priceMin, priceMax                                               *int64
	verifiedSince                                                    pgtype.Timestamptz
	slotsMin                                                         *int32
	pageSize                                                         int32
}

func browseArgsOf(tenant uuid.UUID, f query.MarketplaceFilter, limit int) browseArgs {
	a := browseArgs{
		tenant: pgconv.PgUUID(tenant), states: nilIfEmptySlice(f.States), districts: nilIfEmptySlice(f.Districts), cities: nilIfEmptySlice(f.Cities),
		pincodePrefixes: nilIfEmptySlice(f.PincodePrefixes), businessTypes: nilIfEmptySlice(f.BusinessTypes),
		medicineSystems: nilIfEmptySlice(f.MedicineSystems), orderValues: nilIfEmptySlice(f.OrderValues),
		buyTimelines: nilIfEmptySlice(f.BuyTimelines), tiers: nilIfEmptySlice(f.Tiers), productRanges: nilIfEmptySlice(f.ProductRanges),
		dosageForms: nilIfEmptySlice(f.DosageForms), qTokens: nilIfEmptySlice(f.Q),
		hasDrugLicence: f.HasDrugLicence, hasGst: f.HasGst, gstVerified: f.GstVerified, exclusive: f.Exclusive, hideInCrm: f.HideInCrm,
		priceMin: f.PriceMinPaisa, priceMax: f.PriceMaxPaisa,
		pageSize: int32(min(limit, pagination.MaxPageSize+1)), //nolint:gosec // G115: a page size, at most MaxPageSize+1
	}
	if f.VerifiedSince != nil {
		a.verifiedSince = pgconv.PgRequiredTimestamp(*f.VerifiedSince)
	}
	if f.SlotsMin != nil {
		n := int32(min(*f.SlotsMin, math.MaxInt32)) //nolint:gosec // G115: clamped
		a.slotsMin = &n
	}
	return a
}

// first-page bounds: the keyset of every statement is a row comparison against these, never a NULL catch-all.
func bound(c pagination.Cursor, desc bool) (time.Time, int64, uuid.UUID) {
	t, n, id := pagination.FirstPageTime(desc), pagination.FirstPageNum(desc), uuid.Max
	if !desc {
		id = uuid.Nil
	}
	if c.ID == "" {
		return t, n, id
	}
	id = cursorID(c)
	if !c.SortValue.IsZero() {
		t = c.SortValue
	}
	if c.Num != nil {
		n = *c.Num
	}
	return t, n, id
}

func (a browseArgs) newest(c pagination.Cursor) db.BrowseNewestParams {
	t, _, id := bound(c, true)
	return db.BrowseNewestParams{
		Tenant: a.tenant, States: a.states, Districts: a.districts, Cities: a.cities, PincodePrefixes: a.pincodePrefixes,
		BusinessTypes: a.businessTypes, MedicineSystems: a.medicineSystems, OrderValues: a.orderValues, BuyTimelines: a.buyTimelines,
		Tiers: a.tiers, ProductRanges: a.productRanges, DosageForms: a.dosageForms, HasDrugLicence: a.hasDrugLicence, HasGst: a.hasGst,
		GstVerified: a.gstVerified, Exclusive: a.exclusive, HideInCrm: a.hideInCrm, PriceMin: a.priceMin, PriceMax: a.priceMax, VerifiedSince: a.verifiedSince,
		SlotsMin: a.slotsMin, QTokens: a.qTokens, CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: a.pageSize,
	}
}

func (a browseArgs) priceAsc(c pagination.Cursor) db.BrowsePriceAscParams {
	_, n, id := bound(c, false)
	return db.BrowsePriceAscParams{
		Tenant: a.tenant, States: a.states, Districts: a.districts, Cities: a.cities, PincodePrefixes: a.pincodePrefixes,
		BusinessTypes: a.businessTypes, MedicineSystems: a.medicineSystems, OrderValues: a.orderValues, BuyTimelines: a.buyTimelines,
		Tiers: a.tiers, ProductRanges: a.productRanges, DosageForms: a.dosageForms, HasDrugLicence: a.hasDrugLicence, HasGst: a.hasGst,
		GstVerified: a.gstVerified, Exclusive: a.exclusive, HideInCrm: a.hideInCrm, PriceMin: a.priceMin, PriceMax: a.priceMax, VerifiedSince: a.verifiedSince,
		SlotsMin: a.slotsMin, QTokens: a.qTokens, CursorNum: n, CursorID: pgconv.PgUUID(id), PageSize: a.pageSize,
	}
}

func (a browseArgs) priceDesc(c pagination.Cursor) db.BrowsePriceDescParams {
	_, n, id := bound(c, true)
	return db.BrowsePriceDescParams{
		Tenant: a.tenant, States: a.states, Districts: a.districts, Cities: a.cities, PincodePrefixes: a.pincodePrefixes,
		BusinessTypes: a.businessTypes, MedicineSystems: a.medicineSystems, OrderValues: a.orderValues, BuyTimelines: a.buyTimelines,
		Tiers: a.tiers, ProductRanges: a.productRanges, DosageForms: a.dosageForms, HasDrugLicence: a.hasDrugLicence, HasGst: a.hasGst,
		GstVerified: a.gstVerified, Exclusive: a.exclusive, HideInCrm: a.hideInCrm, PriceMin: a.priceMin, PriceMax: a.priceMax, VerifiedSince: a.verifiedSince,
		SlotsMin: a.slotsMin, QTokens: a.qTokens, CursorNum: n, CursorID: pgconv.PgUUID(id), PageSize: a.pageSize,
	}
}

func (a browseArgs) slots(c pagination.Cursor) db.BrowseSlotsParams {
	t, n, id := bound(c, true)
	return db.BrowseSlotsParams{
		Tenant: a.tenant, States: a.states, Districts: a.districts, Cities: a.cities, PincodePrefixes: a.pincodePrefixes,
		BusinessTypes: a.businessTypes, MedicineSystems: a.medicineSystems, OrderValues: a.orderValues, BuyTimelines: a.buyTimelines,
		Tiers: a.tiers, ProductRanges: a.productRanges, DosageForms: a.dosageForms, HasDrugLicence: a.hasDrugLicence, HasGst: a.hasGst,
		GstVerified: a.gstVerified, Exclusive: a.exclusive, HideInCrm: a.hideInCrm, PriceMin: a.priceMin, PriceMax: a.priceMax, VerifiedSince: a.verifiedSince,
		SlotsMin: a.slotsMin, QTokens: a.qTokens, CursorNum: int32(min(n, math.MaxInt32)), CursorTime: pgconv.PgRequiredTimestamp(t), //nolint:gosec // G115: clamped
		CursorID: pgconv.PgUUID(id), PageSize: a.pageSize,
	}
}

func (a browseArgs) orderValue(c pagination.Cursor) db.BrowseOrderValueParams {
	t, n, id := bound(c, true)
	return db.BrowseOrderValueParams{
		Tenant: a.tenant, States: a.states, Districts: a.districts, Cities: a.cities, PincodePrefixes: a.pincodePrefixes,
		BusinessTypes: a.businessTypes, MedicineSystems: a.medicineSystems, OrderValues: a.orderValues, BuyTimelines: a.buyTimelines,
		Tiers: a.tiers, ProductRanges: a.productRanges, DosageForms: a.dosageForms, HasDrugLicence: a.hasDrugLicence, HasGst: a.hasGst,
		GstVerified: a.gstVerified, Exclusive: a.exclusive, HideInCrm: a.hideInCrm, PriceMin: a.priceMin, PriceMax: a.priceMax, VerifiedSince: a.verifiedSince,
		SlotsMin: a.slotsMin, QTokens: a.qTokens, CursorRank: int16(min(n, math.MaxInt16)), CursorTime: pgconv.PgRequiredTimestamp(t), //nolint:gosec // G115: clamped
		CursorID: pgconv.PgUUID(id), PageSize: a.pageSize,
	}
}

// markInCrm sets InCrm on the page's leads whose number the company's CRM holds: one read for the page's ids, under the same scope.
func markInCrm(ctx context.Context, q *db.Queries, tenant pgtype.UUID, page []query.MarketplaceLead) error {
	if len(page) == 0 {
		return nil
	}
	ids := make([]pgtype.UUID, len(page))
	for i, l := range page {
		id, err := uuid.Parse(l.ID)
		if err != nil {
			return fmt.Errorf("lead id: %w", err)
		}
		ids[i] = pgconv.PgUUID(id)
	}
	held, err := q.ListLeadsInCrm(ctx, db.ListLeadsInCrmParams{Tenant: tenant, Ids: ids})
	if err != nil {
		return fmt.Errorf("in crm: %w", err)
	}
	inCrm := make(map[string]bool, len(held))
	for _, h := range held {
		inCrm[pgconv.UUIDFromPg(h).String()] = true
	}
	for i := range page {
		page[i].InCrm = inCrm[page[i].ID]
	}
	return nil
}
