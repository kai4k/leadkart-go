package adapters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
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
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// CatalogueReader is the pgx/sqlc read model of the staff's catalogue ([query.CatalogueReader]) and its tiers ([query.TierLister]). It
// reads in the platform's scope, so every lead is a row; each offered sort is a statement of its own over its own plain index.
type CatalogueReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCatalogueReader wires the reader.
func NewCatalogueReader(pool *pgxpool.Pool, tx *pg.Transactor) *CatalogueReader {
	return &CatalogueReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.CatalogueReader = (*CatalogueReader)(nil)
	_ query.TierLister      = (*CatalogueReader)(nil)
)

// ListCatalogue answers up to limit rows of the sort after cursor.
func (r *CatalogueReader) ListCatalogue(ctx context.Context, sort listquery.Sort, f query.CatalogueFilter, cursor pagination.Cursor, limit int) ([]query.CatalogueLead, error) {
	a := catalogueArgsOf(f)
	size := int32(min(limit, pagination.MaxPageSize+1)) //nolint:gosec // G115: a page size, at most MaxPageSize+1
	var out []query.CatalogueLead
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.SetCustomPlansOnTx(ctx, tx); err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		if a.mobile != nil {
			rows, err := q.ListCatalogueByMobile(ctx, db.ListCatalogueByMobileParams{
				Mobile: *a.mobile, ListingState: a.listingState, Open: a.open, Tiers: a.tiers, VerifiedVias: a.verifiedVias,
				GstVerified: a.gstVerified, FromAt: a.from, ToAt: a.to, PageSize: size,
			})
			for _, r := range rows {
				out = append(out, catalogueLead(db.ListCatalogueNewestRow(r)))
			}
			return err
		}
		switch sort.String() {
		case "last_verified_at:desc":
			t, _, id := bound(cursor, true)
			rows, err := q.ListCatalogueNewest(ctx, db.ListCatalogueNewestParams{
				ListingState: a.listingState, Open: a.open, Tiers: a.tiers, VerifiedVias: a.verifiedVias, GstVerified: a.gstVerified,
				FromAt: a.from, ToAt: a.to, QTokens: a.q, CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: size,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				out = append(out, catalogueLead(r))
			}
			return nil
		case "purchase_count:desc":
			_, n, id := bound(cursor, true)
			rows, err := q.ListCatalogueMostBought(ctx, db.ListCatalogueMostBoughtParams{
				ListingState: a.listingState, Open: a.open, Tiers: a.tiers, VerifiedVias: a.verifiedVias, GstVerified: a.gstVerified,
				FromAt: a.from, ToAt: a.to, QTokens: a.q, CursorNum: n, CursorID: pgconv.PgUUID(id), PageSize: size,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				out = append(out, catalogueLead(db.ListCatalogueNewestRow(r)))
			}
			return nil
		case "slots:asc":
			_, n, id := bound(cursor, false)
			rows, err := q.ListCatalogueFewestSlots(ctx, db.ListCatalogueFewestSlotsParams{
				ListingState: a.listingState, Open: a.open, Tiers: a.tiers, VerifiedVias: a.verifiedVias, GstVerified: a.gstVerified,
				FromAt: a.from, ToAt: a.to, QTokens: a.q, CursorNum: n, CursorID: pgconv.PgUUID(id), PageSize: size,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				out = append(out, catalogueLead(db.ListCatalogueNewestRow(r)))
			}
			return nil
		}
		return fmt.Errorf("sort %q is not offered", sort.String())
	})
	if err != nil {
		return nil, fmt.Errorf("catalogue reader: %w", err)
	}
	return out, nil
}

type catalogueArgs struct {
	tiers, verifiedVias, q []string
	listingState           *string
	open, gstVerified      *bool
	from, to               pgtype.Timestamptz
	mobile                 *string
}

func catalogueArgsOf(f query.CatalogueFilter) catalogueArgs {
	a := catalogueArgs{
		tiers: nilIfEmptySlice(f.Tiers), verifiedVias: nilIfEmptySlice(f.VerifiedVias),
		q: nilIfEmptySlice(f.Q), open: f.Open, gstVerified: f.GstVerified, listingState: onlyState(f.ListingStates),
	}
	if f.From != nil {
		a.from = pgconv.PgRequiredTimestamp(*f.From)
	}
	if f.To != nil {
		a.to = pgconv.PgRequiredTimestamp(*f.To)
	}
	if f.Mobile != "" {
		m := f.Mobile
		a.mobile = &m
	}
	return a
}

func catalogueLead(r db.ListCatalogueNewestRow) query.CatalogueLead {
	return query.CatalogueLead{
		ID: pgconv.UUIDFromPg(r.ID).String(), SourceContactID: pgconv.UUIDFromPg(r.SourceContactID).String(),
		ContactName: r.ContactName, MobileE164: r.MobileE164, Email: r.Email, Pincode: r.Pincode, City: r.City, District: r.District,
		State: r.StateGeo, BusinessType: r.BusinessType, MedicineSystem: r.MedicineSystem, ProductRanges: r.ProductRanges,
		OrderValue: r.OrderValue, BuyTimeline: r.BuyTimeline, HasDrugLicence: r.HasDrugLicence, HasGst: r.HasGst, GstVerified: r.GstVerified,
		Tier: r.Tier, SaleLimit: int(r.SaleLimit), PurchaseCount: int(r.PurchaseCount), BasePricePaisa: r.BasePricePaisa,
		PriceOverridePaisa: r.PriceOverridePaisa, CurrentPricePaisa: r.CurrentPricePaisa, ListingState: r.ListingState,
		UnlistedReason: r.UnlistedReason, LastVerifiedAt: pgconv.TimeFromPg(r.LastVerifiedAt), VerifiedVia: r.VerifiedVia,
		ConsentRecorded: r.ConsentRecorded, PublicNote: r.PublicNote, DoNotContact: r.DncOn,
	}
}

// GetCatalogueLead answers one lead with the companies that bought it, or [platformlead.ErrNotFound].
func (r *CatalogueReader) GetCatalogueLead(ctx context.Context, id platformlead.ID) (query.CatalogueLeadDetail, error) {
	lid, err := uuid.Parse(id.String())
	if err != nil {
		return query.CatalogueLeadDetail{}, platformlead.ErrNotFound
	}
	var out query.CatalogueLeadDetail
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetCatalogueLead(ctx, pgconv.PgUUID(lid))
		if errors.Is(err, pgx.ErrNoRows) {
			return platformlead.ErrNotFound
		}
		if err != nil {
			return err
		}
		out = query.CatalogueLeadDetail{
			CatalogueLead: catalogueLead(db.ListCatalogueNewestRow{
				ID: row.ID, SourceContactID: row.SourceContactID, ContactName: row.ContactName, MobileE164: row.MobileE164, Email: row.Email,
				Pincode: row.Pincode, City: row.City, District: row.District, StateGeo: row.StateGeo, BusinessType: row.BusinessType,
				MedicineSystem: row.MedicineSystem, ProductRanges: row.ProductRanges, OrderValue: row.OrderValue, BuyTimeline: row.BuyTimeline,
				HasDrugLicence: row.HasDrugLicence, HasGst: row.HasGst, GstVerified: row.GstVerified, Tier: row.Tier, SaleLimit: row.SaleLimit,
				PurchaseCount: row.PurchaseCount, BasePricePaisa: row.BasePricePaisa, PriceOverridePaisa: row.PriceOverridePaisa,
				CurrentPricePaisa: row.CurrentPricePaisa, ListingState: row.ListingState, UnlistedReason: row.UnlistedReason,
				LastVerifiedAt: row.LastVerifiedAt, VerifiedVia: row.VerifiedVia, ConsentRecorded: row.ConsentRecorded,
				PublicNote: row.PublicNote, DncOn: row.DncOn,
			}),
			Street: row.Street, DosageForms: row.DosageForms,
		}
		buyers, err := q.ListLeadBuyers(ctx, pgconv.PgUUID(lid))
		if err != nil {
			return err
		}
		for _, b := range buyers {
			list := b.ListPricePaisa
			mode := ""
			if b.PricingMode != nil {
				mode = *b.PricingMode
			}
			out.Buyers = append(out.Buyers, query.LeadBuyer{
				TenantID: pgconv.UUIDFromPg(b.TenantID).String(), CompanyName: b.CompanyName, PurchasedAt: pgconv.TimeFromPg(b.PurchasedAt),
				State: b.State, PricingMode: mode, AmountPaisa: b.AmountPaisa, ListPricePaisa: &list,
			})
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return query.CatalogueLeadDetail{}, err
		}
		return query.CatalogueLeadDetail{}, fmt.Errorf("catalogue reader: lead: %w", err)
	}
	return out, nil
}

// ListTiers answers every tier's defaults, cheapest first.
func (r *CatalogueReader) ListTiers(ctx context.Context) ([]query.TierView, error) {
	var out []query.TierView
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLeadTiers(ctx)
		for _, t := range rows {
			v := query.TierView{Code: t.Code, DefaultSaleLimit: int(t.DefaultSaleLimit), BasePricePaisa: t.BasePricePaisa, UpdatedAt: pgconv.TimeFromPg(t.UpdatedAt)}
			if t.UpdatedBy.Valid {
				v.UpdatedBy = pgconv.UUIDFromPg(t.UpdatedBy).String()
			}
			out = append(out, v)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("catalogue reader: tiers: %w", err)
	}
	return out, nil
}

// SetTier stores a tier's defaults, stamped with who changed them and when, in the platform's scope (the table is writable by it
// only); an unknown tier is [ErrTierNotFound]. Implements [command.TierWriter].
func (r *CatalogueReader) SetTier(ctx context.Context, code platformlead.Tier, defaultSaleLimit int, basePricePaisa int64, by unverifiedcontact.MembershipID, at time.Time) error {
	var who pgtype.UUID
	if by != "" {
		id, err := uuid.Parse(by.String())
		if err != nil {
			return fmt.Errorf("catalogue reader: staff id: %w", err)
		}
		who = pgconv.PgUUID(id)
	}
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		n, err := r.q.WithTx(tx).UpdateLeadTier(ctx, db.UpdateLeadTierParams{
			DefaultSaleLimit: int32(min(defaultSaleLimit, math.MaxInt32)), //nolint:gosec // G115: clamped
			BasePricePaisa:   basePricePaisa, UpdatedAt: pgconv.PgRequiredTimestamp(at), UpdatedBy: who, Code: code.String(),
		})
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if n == 0 {
			return fmt.Errorf("%w: %q", ErrTierNotFound, code)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("catalogue reader: set %q: %w", code, err)
	}
	return nil
}

// onlyState is the one listing state the filter names, or nil when it names none or both (no filter): an equality keeps the walk of
// (listing_state, last_verified_at, id) in order, which an = ANY over several values would not.
func onlyState(states []string) *string {
	if len(slices.Compact(slices.Sorted(slices.Values(states)))) != 1 {
		return nil
	}
	return &states[0]
}

// DiscountRule answers the volume discount rule. Implements [query.DiscountRuleReader].
func (r *CatalogueReader) DiscountRule(ctx context.Context) (query.DiscountRuleView, error) {
	var out query.DiscountRuleView
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadDiscountRule(ctx)
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		out = query.DiscountRuleView{PerShareBps: int(row.PerShareBps), CapBps: int(row.CapBps), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt)}
		if row.UpdatedBy.Valid {
			out.UpdatedBy = pgconv.UUIDFromPg(row.UpdatedBy).String()
		}
		return nil
	})
	if err != nil {
		return query.DiscountRuleView{}, fmt.Errorf("catalogue reader: discount rule: %w", err)
	}
	return out, nil
}

// SetDiscountRule stores the volume discount rule, stamped with who changed it and when. Implements [command.DiscountRuleWriter].
func (r *CatalogueReader) SetDiscountRule(ctx context.Context, rule platformlead.VolumeDiscount, by unverifiedcontact.MembershipID, at time.Time) error {
	var who pgtype.UUID
	if by != "" {
		id, err := uuid.Parse(by.String())
		if err != nil {
			return fmt.Errorf("catalogue reader: staff id: %w", err)
		}
		who = pgconv.PgUUID(id)
	}
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		n, err := r.q.WithTx(tx).UpdateLeadDiscountRule(ctx, db.UpdateLeadDiscountRuleParams{
			PerShareBps: int32(rule.PerShareBps), CapBps: int32(rule.CapBps), //nolint:gosec // G115: 0..5000 by construction
			UpdatedAt: pgconv.PgRequiredTimestamp(at), UpdatedBy: who,
		})
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if n != 1 {
			return errors.New("the seeded rule row is missing")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("catalogue reader: set discount rule: %w", err)
	}
	return nil
}
