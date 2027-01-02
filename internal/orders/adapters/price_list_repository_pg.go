package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

// PriceListRepository is the pgx/sqlc-backed [pricelist.Repository].
// Tenant-scoped twice (TxScopeTenant semantics): statements filter tenant_id and the transaction
// binds the tenant GUC so RLS holds.
type PriceListRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPriceListRepository wires the repository.
func NewPriceListRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PriceListRepository {
	return &PriceListRepository{tx: tx, q: db.New(pool)}
}

var (
	_ pricelist.Repository     = (*PriceListRepository)(nil)
	_ query.PriceListReadModel = (*PriceListRepository)(nil)
)

func (r *PriceListRepository) runInTx(ctx context.Context, tid tenancy.ID, fn func(context.Context, *db.Queries) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, r.q.WithTx(tx))
	}
	return r.tx.WithinTxPgxTenant(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx))
	})
}

func (r *PriceListRepository) read(ctx context.Context, tid tenancy.ID, fn func(context.Context, *db.Queries) error) error {
	return r.tx.JoinTxPgxTenant(ctx, tid, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx))
	})
}

// Add satisfies [pricelist.Repository].
func (r *PriceListRepository) Add(ctx context.Context, l *pricelist.List, items []pricelist.Item) error {
	tp, ip, err := tenantAndID(l.TenantID(), l.ID().String())
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("created by", l.CreatedBy().String())
	if err != nil {
		return err
	}
	t := l.Terms()
	return r.runInTx(ctx, l.TenantID(), func(ctx context.Context, q *db.Queries) error {
		if err := q.InsertPriceList(ctx, db.InsertPriceListParams{
			ID: ip, TenantID: tp, Name: t.Name, Tier: t.Tier, LeadID: pgUUIDFromStringOrNull(t.LeadID),
			ValidFrom: pgconv.PgDate(t.ValidFrom), ValidTo: pgconv.PgDate(t.ValidTo), Status: l.Status(),
			Version: l.Version(), CreatedBy: by, CreatedAt: pgconv.PgRequiredTimestamp(l.CreatedAt()),
		}); err != nil {
			return fmt.Errorf("orders repo: insert price list: %w", err)
		}
		return upsertPriceListItems(ctx, q, tp, ip, items)
	})
}

func upsertPriceListItems(ctx context.Context, q *db.Queries, tid, id pgtype.UUID, items []pricelist.Item) error {
	if len(items) == 0 {
		return nil
	}
	p := db.UpsertPriceListItemsParams{TenantID: tid, PriceListID: id}
	for _, it := range items {
		product, err := pgconv.ParseUUID("product id", it.ProductID)
		if err != nil {
			return err
		}
		p.ProductIds = append(p.ProductIds, product)
		p.Skus = append(p.Skus, it.SKU)
		p.ProductNames = append(p.ProductNames, it.ProductName)
		p.RatesPaise = append(p.RatesPaise, it.RatePaise)
	}
	if err := q.UpsertPriceListItems(ctx, p); err != nil {
		return fmt.Errorf("orders repo: write price list items: %w", err)
	}
	return nil
}

// GetByID satisfies [pricelist.Repository].
func (r *PriceListRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id pricelist.ID) (*pricelist.List, error) {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, pricelist.ErrNotFound
	}
	var out *pricelist.List
	err = r.read(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.GetPriceList(ctx, db.GetPriceListParams{TenantID: tp, ID: ip})
		if errors.Is(err, pgx.ErrNoRows) {
			return pricelist.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orders repo: get price list: %w", err)
		}
		out = priceListFromRow(tenantID, row)
		return nil
	})
	return out, err
}

// ListItems satisfies [pricelist.Repository].
func (r *PriceListRepository) ListItems(ctx context.Context, tenantID tenancy.ID, id pricelist.ID) ([]pricelist.Item, error) {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, pricelist.ErrNotFound
	}
	var out []pricelist.Item
	err = r.read(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.ListPriceListItems(ctx, db.ListPriceListItemsParams{TenantID: tp, PriceListID: ip})
		if err != nil {
			return fmt.Errorf("orders repo: list price list items: %w", err)
		}
		for _, row := range rows {
			out = append(out, pricelist.Item{
				ProductID: stringFromPgUUID(row.ProductID), SKU: row.Sku, ProductName: row.ProductName, RatePaise: row.RatePaise,
			})
		}
		return nil
	})
	return out, err
}

// UpdateByID satisfies [pricelist.Repository].
func (r *PriceListRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id pricelist.ID, items []pricelist.Item,
	mutator func(*pricelist.List) error,
) error {
	tp, ip, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return pricelist.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, err := q.LockPriceList(ctx, db.LockPriceListParams{TenantID: tp, ID: ip})
		if errors.Is(err, pgx.ErrNoRows) {
			return pricelist.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orders repo: lock price list: %w", err)
		}
		l := priceListFromRow(tenantID, row)
		if err := mutator(l); err != nil {
			return err
		}
		t := l.Terms()
		err = q.UpdatePriceList(ctx, db.UpdatePriceListParams{
			TenantID: tp, ID: ip, Name: t.Name, ValidFrom: pgconv.PgDate(t.ValidFrom), ValidTo: pgconv.PgDate(t.ValidTo),
			Status: l.Status(), Version: l.Version(),
			UpdatedBy: pgUUIDFromStringOrNull(l.UpdatedBy().String()), UpdatedAt: pgconv.PgTimestamp(l.UpdatedAt()),
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateExclusionViolation {
			return pricelist.ErrOverlap
		}
		if err != nil {
			return fmt.Errorf("orders repo: update price list: %w", err)
		}
		return upsertPriceListItems(ctx, q, tp, ip, items)
	})
}

// ListPriceLists pages the tenant's lists, newest first.
func (r *PriceListRepository) ListPriceLists(ctx context.Context, tenantID tenancy.ID, filter query.PriceListFilter, after pagination.Cursor, limit int) ([]*pricelist.List, error) {
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	params := db.ListPriceListsPageParams{
		TenantID: tp, Tier: filter.Tier, Restricted: filter.Restricted, LeadIds: []pgtype.UUID{},
		CursorCreatedAt: pgconv.PgTimestampAfterAll(), CursorID: pgconv.PgUUID(uuid.Max),
		RowLimit: int32(limit), //nolint:gosec // a page size
	}
	for _, lead := range filter.LeadIDs {
		if parsed, perr := uuid.Parse(lead); perr == nil {
			params.LeadIds = append(params.LeadIds, pgconv.PgUUID(parsed))
		}
	}
	if after.ID != "" {
		id, err := uuid.Parse(after.ID)
		if err != nil {
			return nil, fmt.Errorf("orders repo: parse cursor id: %w", err)
		}
		params.CursorCreatedAt, params.CursorID = pgconv.PgRequiredTimestamp(after.SortValue), pgconv.PgUUID(id)
	}
	var out []*pricelist.List
	err = r.read(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, err := q.ListPriceListsPage(ctx, params)
		if err != nil {
			return fmt.Errorf("orders repo: list price lists: %w", err)
		}
		for _, row := range rows {
			out = append(out, priceListFromRow(tenantID, row))
		}
		return nil
	})
	return out, err
}

// RatesInForce is the customer's tier and the list rates of the products on one business day.
func (r *PriceListRepository) RatesInForce(ctx context.Context, tenantID tenancy.ID, leadID string, productIDs []string, on time.Time) (pricelist.InForce, error) {
	out := pricelist.InForce{Rates: map[string]pricelist.Rate{}}
	tp, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return out, err
	}
	lead := pgUUIDFromStringOrNull(leadID)
	products := make([]pgtype.UUID, 0, len(productIDs))
	for _, p := range productIDs {
		if parsed, perr := uuid.Parse(p); perr == nil {
			products = append(products, pgconv.PgUUID(parsed))
		}
	}
	err = r.read(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		tier, err := q.CustomerPriceTier(ctx, db.CustomerPriceTierParams{TenantID: tp, CustomerLeadID: lead})
		if err != nil {
			return fmt.Errorf("orders repo: customer price tier: %w", err)
		}
		out.Tier = tier
		rows, err := q.ListRatesInForce(ctx, db.ListRatesInForceParams{
			TenantID: tp, OnDay: pgconv.PgDate(on), LeadID: lead, Tier: out.Tier, ProductIds: products,
		})
		if err != nil {
			return fmt.Errorf("orders repo: list rates in force: %w", err)
		}
		for _, row := range rows {
			product := stringFromPgUUID(row.ProductID)
			if _, set := out.Rates[product]; !set { // the party rows come first
				out.Rates[product] = pricelist.Rate{ListID: pricelist.ID(stringFromPgUUID(row.PriceListID)), RatePaise: row.RatePaise}
			}
		}
		return nil
	})
	return out, err
}

func priceListFromRow(tenantID tenancy.ID, row db.OrdersPriceList) *pricelist.List {
	return pricelist.UnmarshalFromDB(pricelist.Snapshot{
		ID: pricelist.ID(stringFromPgUUID(row.ID)), TenantID: tenantID,
		Terms: pricelist.Terms{
			Name: row.Name, Tier: row.Tier, LeadID: stringFromPgUUID(row.LeadID),
			ValidFrom: pgconv.TimeFromPgDate(row.ValidFrom), ValidTo: pgconv.TimeFromPgDate(row.ValidTo),
		},
		Active: row.Status == pricelist.StatusActive, Version: row.Version,
		CreatedBy: memberid.ID(stringFromPgUUID(row.CreatedByMembershipID)), CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		UpdatedBy: memberid.ID(stringFromPgUUID(row.UpdatedByMembershipID)), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	})
}
