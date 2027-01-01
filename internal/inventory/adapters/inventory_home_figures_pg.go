// inventory_home_figures_pg.go — the Inventory side of the Home summary (web contract A-1): what this
// module states about its own stock, as the Home's InventoryFacts port. Every read is bounded
// by the live stock (partial indexes) or the catalogue, in one tenant transaction (RLS
// binds as well as the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// expiryHorizonDays caps how far ahead an expiring batch is looked for (the index bound);
// a product whose alert threshold is longer is alerted from this far out.
const expiryHorizonDays = 366

// HomeFacts is the pgx/sqlc-backed answer to the Home's InventoryFacts port.
type HomeFacts struct {
	tx       *pg.Transactor
	q        *db.Queries
	policies *PolicyReplicaRepository
}

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool), policies: NewPolicyReplicaRepository(pool, tx)}
}

func pgID(u pgtype.UUID) string { return uuid.UUID(u.Bytes).String() }

// StockAlerts satisfies the Home's InventoryFacts port.
func (h *HomeFacts) StockAlerts(ctx context.Context, tenantID tenancy.ID, today time.Time, perKind int) (homefacts.StockAlerts, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return homefacts.StockAlerts{}, fmt.Errorf("inventory home: parse tenant id: %w", err)
	}
	pol, err := h.policies.ReadPolicy(ctx, tenancy.ID(string(tenantID)))
	if err != nil {
		return homefacts.StockAlerts{}, fmt.Errorf("inventory home: policy: %w", err)
	}
	// policy-reads: expiry.stop_months_before
	minSellable := expiry.MinSellableExpiry(today, pol.Policy.Expiry.StopMonthsBefore)
	out := homefacts.StockAlerts{Totals: map[string]int64{}}
	//nolint:gosec // perKind is a small constant chosen by the Home
	limit := int32(perKind)
	err = h.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		pgTenant := pgconv.PgUUID(tid)
		expiring, qerr := q.HomeStockExpiry(ctx, db.HomeStockExpiryParams{
			Today: pgconv.PgDate(today), TenantID: pgTenant, Horizon: pgconv.PgDate(today.AddDate(0, 0, expiryHorizonDays)), PerKind: limit,
		})
		if qerr != nil {
			return fmt.Errorf("inventory home: expiry alerts: %w", qerr)
		}
		for _, row := range expiring {
			out.Totals[row.Kind] = row.Total
			out.Items = append(out.Items, homefacts.StockAlert{
				Kind: row.Kind, ProductID: pgID(row.ProductID), ProductName: row.ProductName, BatchID: pgID(row.BatchID),
				BatchNumber: row.BatchNumber, Expiry: pgconv.TimeFromPgDate(row.ExpiryDate), Quantity: row.Quantity,
			})
		}
		held, qerr := q.HomeStockHeld(ctx, db.HomeStockHeldParams{TenantID: pgTenant, PerKind: limit})
		if qerr != nil {
			return fmt.Errorf("inventory home: held stock: %w", qerr)
		}
		for _, row := range held {
			out.Totals[homefacts.AlertBatchHeld] = row.Total
			out.Items = append(out.Items, homefacts.StockAlert{
				Kind: homefacts.AlertBatchHeld, ProductID: pgID(row.ProductID), ProductName: row.ProductName, BatchID: pgID(row.BatchID),
				BatchNumber: row.BatchNumber, Expiry: pgconv.TimeFromPgDate(row.ExpiryDate), Quantity: row.Quantity,
			})
		}
		low, qerr := q.HomeStockLow(ctx, db.HomeStockLowParams{TenantID: pgTenant, MinSellable: pgconv.PgDate(minSellable), PerKind: limit})
		if qerr != nil {
			return fmt.Errorf("inventory home: low stock: %w", qerr)
		}
		for _, row := range low {
			out.Totals[homefacts.AlertLowStock] = row.Total
			out.Items = append(out.Items, homefacts.StockAlert{
				Kind: homefacts.AlertLowStock, ProductID: pgID(row.ProductID), ProductName: row.ProductName,
				Quantity: row.StockOnHand, ReorderLevel: row.ReorderLevel,
			})
		}
		return nil
	})
	return out, err
}

// ProductsBelowReorder lists the active products under their reorder level, counting sellable units only
// (on hand less quarantined, expiry not before the company's sellable bound at today): the same query as
// the Home's low-stock alert, so Purchase's reorder suggestions and the alert can never disagree. The
// lowest stock comes first, at most limit. onOrder (units by product id) counts towards the level.
func (h *HomeFacts) ProductsBelowReorder(ctx context.Context, tenantID tenancy.ID, today time.Time, onOrder map[string]int64, limit int) ([]query.LowStockProduct, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("inventory low stock: parse tenant id: %w", err)
	}
	pol, err := h.policies.ReadPolicy(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("inventory low stock: policy: %w", err)
	}
	// policy-reads: expiry.stop_months_before
	minSellable := expiry.MinSellableExpiry(today, pol.Policy.Expiry.StopMonthsBefore)
	ids, qtys := make([]pgtype.UUID, 0, len(onOrder)), make([]int64, 0, len(onOrder))
	for s, qty := range onOrder {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("inventory low stock: parse product id: %w", perr)
		}
		ids, qtys = append(ids, pgconv.PgUUID(id)), append(qtys, qty)
	}
	out := []query.LowStockProduct{}
	err = h.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomeStockLow(ctx, db.HomeStockLowParams{TenantID: pgconv.PgUUID(tid), MinSellable: pgconv.PgDate(minSellable),
			OnOrderIds: ids, OnOrderQty: qtys,
			PerKind: int32(limit)}) //nolint:gosec // bounded by the caller (purchase query.ReorderLimit)
		for _, row := range rows {
			out = append(out, query.LowStockProduct{ProductID: pgID(row.ProductID), ProductName: row.ProductName, OnHand: row.StockOnHand, ReorderLevel: row.ReorderLevel})
		}
		return qerr
	})
	return out, err
}

// ProductNames satisfies the Home's InventoryFacts port.
func (h *HomeFacts) ProductNames(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]string, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("inventory home: parse tenant id: %w", err)
	}
	pgIDs := make([]pgtype.UUID, 0, len(productIDs))
	for _, s := range productIDs {
		u, perr := uuid.Parse(s)
		if perr != nil {
			continue // not a product id of ours (a line item with a foreign or legacy id): no name
		}
		pgIDs = append(pgIDs, pgconv.PgUUID(u))
	}
	out := make(map[string]string, len(pgIDs))
	err = h.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := h.q.WithTx(tx).HomeProductNames(ctx, db.HomeProductNamesParams{TenantID: pgconv.PgUUID(tid), Ids: pgIDs})
		if qerr != nil {
			return fmt.Errorf("inventory home: product names: %w", qerr)
		}
		for _, row := range rows {
			out[pgID(row.ID)] = row.Name
		}
		return nil
	})
	return out, err
}
