package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// ReorderReader is the [query.ReorderReader] of the module: Purchase's side of the reorder suggestions.
type ReorderReader struct{ *Reader }

var _ query.ReorderReader = ReorderReader{}

// MaterialsBelowReorder lists active packing material under its reorder level once onOrder is counted, the
// lowest first.
func (r ReorderReader) MaterialsBelowReorder(ctx context.Context, tenantID tenancy.ID, onOrder map[string]int64, limit int) ([]query.LowStockItem, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	ids, qtys := make([]pgtype.UUID, 0, len(onOrder)), make([]int64, 0, len(onOrder))
	for s, qty := range onOrder {
		id, perr := parseID("item id", s)
		if perr != nil {
			return nil, fmt.Errorf("purchase reader: %w", perr)
		}
		ids, qtys = append(ids, pgconv.PgUUID(id)), append(qtys, qty)
	}
	out := []query.LowStockItem{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.MaterialsBelowReorder(ctx, db.MaterialsBelowReorderParams{TenantID: tid, OnOrderIds: ids, OnOrderQty: qtys, RowLimit: int32(limit)}) //nolint:gosec // bounded by query.ReorderLimit
		for _, x := range rows {
			out = append(out, query.LowStockItem{ItemID: idStr(x.ID), Name: x.Name, OnHand: x.QuantityOnHand, ReorderLevel: x.ReorderLevel})
		}
		return qerr
	})
	return out, err
}

// OpenOrderQty is what is on order and not yet received, per item of one kind.
func (r ReorderReader) OpenOrderQty(ctx context.Context, tenantID tenancy.ID, kind string) (map[string]int64, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.OpenOrderQuantities(ctx, db.OpenOrderQuantitiesParams{TenantID: tid, Kind: kind})
		for _, x := range rows {
			out[x.ItemID] = x.OpenQty
		}
		return qerr
	})
	return out, err
}

// LastPurchases is the latest receipt line of each item: its supplier and rate.
func (r ReorderReader) LastPurchases(ctx context.Context, tenantID tenancy.ID, kind string, itemIDs []string) (map[string]query.LastPurchase, error) {
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	ids := make([]pgtype.UUID, 0, len(itemIDs))
	for _, s := range itemIDs {
		id, perr := parseID("item id", s)
		if perr != nil {
			return nil, fmt.Errorf("purchase reader: %w", perr)
		}
		ids = append(ids, pgconv.PgUUID(id))
	}
	out := map[string]query.LastPurchase{}
	err = r.read(ctx, tenantID, func(q *db.Queries) error {
		rows, qerr := q.LastPurchasesOfItems(ctx, db.LastPurchasesOfItemsParams{TenantID: tid, Kind: kind, ItemIds: ids})
		for _, x := range rows {
			out[idStr(x.ItemID)] = query.LastPurchase{SupplierID: idStr(x.SupplierID), SupplierName: x.SupplierName, RatePaise: x.RatePaise,
				ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn)}
		}
		return qerr
	})
	return out, err
}
