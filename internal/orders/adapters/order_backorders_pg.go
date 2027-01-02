package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// BackordersOf implements [query.BackorderReader]. Joins the transaction in ctx when there is one.
func (r *OrderRepository) BackordersOf(ctx context.Context, tenantID tenancy.ID, id order.ID) ([]query.OrderRefView, error) {
	parent, err := parseUUID("order id", id.String())
	if err != nil {
		return nil, err
	}
	var out []query.OrderRefView
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListBackorders(ctx, parent)
		if qerr != nil {
			return fmt.Errorf("orders repo: list backorders: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.OrderRefView{ID: row.ID.String(), NumberDisplay: documentnumber.Format(documentnumber.KindSalesOrder, row.NumberSeq)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
