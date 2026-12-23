package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// AccountCapacity is a company's room to buy, read from its account as every other early refusal reads it. Implements
// [command.CapacityReader].
type AccountCapacity struct {
	account query.GetLeadAccountHandler
	tx      *pg.Transactor
	q       *db.Queries
}

// NewAccountCapacity wires the reader.
func NewAccountCapacity(account query.GetLeadAccountHandler, pool *pgxpool.Pool, tx *pg.Transactor) AccountCapacity {
	return AccountCapacity{account: account, tx: tx, q: db.New(pool)}
}

var _ command.CapacityReader = AccountCapacity{}

// Capacity is what the allowance and today's cap still hold, and how many purchases are requested but not answered yet; nil is no limit.
func (c AccountCapacity) Capacity(ctx context.Context, tenant platformlead.TenantID) (command.Capacity, error) {
	v, err := c.account.Handle(ctx, query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenant.String())})
	if err != nil {
		return command.Capacity{}, fmt.Errorf("account capacity: %w", err)
	}
	room := command.Capacity{AllowanceLeft: v.AllowanceLeft()}
	if v.DailyCap != nil {
		left := max(*v.DailyCap-v.UsedToday, 0)
		room.DailyLeft = &left
	}
	pending, err := c.pending(ctx, tenant)
	if err != nil {
		return command.Capacity{}, err
	}
	room.Pending = pending
	return room, nil
}

// pending counts the company's purchases requested that its account has not answered.
func (c AccountCapacity) pending(ctx context.Context, tenant platformlead.TenantID) (int, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return 0, fmt.Errorf("account capacity: tenant id: %w", err)
	}
	var n int64
	err = c.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		n, qerr = c.q.WithTx(tx).CountPendingPurchases(ctx, pgconv.PgUUID(tid))
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("account capacity: pending purchases: %w", err)
	}
	return int(n), nil
}
