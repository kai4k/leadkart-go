// Transactions here are tenant-bound (TxScopeTenant semantics) through WithinTxPgxTenant.

package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
)

// CustomerStandingRepository keeps whether a customer is closed and its replicated drug licences.
type CustomerStandingRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCustomerStandingRepository wires the repository.
func NewCustomerStandingRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CustomerStandingRepository {
	return &CustomerStandingRepository{tx: tx, q: db.New(pool)}
}

var _ command.CustomerStandingStore = (*CustomerStandingRepository)(nil)

// run joins the transaction on ctx, else opens a tenant one.
func (r *CustomerStandingRepository) run(ctx context.Context, tenantID tenancy.ID, leadID, what string, fn func(ctx context.Context, q *db.Queries, k standingKey) error) error {
	tid, lid, err := parseAccountKey(tenantID, leadID)
	if err != nil {
		return err
	}
	k := standingKey{tenant: pgconv.PgUUID(tid), lead: pgconv.PgUUID(lid)}
	do := func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, r.q.WithTx(tx), k) }
	if tx, ok := pg.TxFromContext(ctx); ok {
		err = do(ctx, tx)
	} else {
		err = r.tx.WithinTxPgxTenant(ctx, tenantID, do)
	}
	if err != nil {
		return fmt.Errorf("customer standing: %s: %w", what, err)
	}
	return nil
}

type standingKey struct{ tenant, lead pgtype.UUID }

// LockMoney satisfies [command.CustomerStandingReader]; it needs a transaction on ctx.
func (r *CustomerStandingRepository) LockMoney(ctx context.Context, tenantID tenancy.ID, leadID string) error {
	tid, lid, err := parseAccountKey(tenantID, leadID)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	return lockCustomerMoney(ctx, tx, tid, lid)
}

// IsClosed satisfies [command.CustomerStandingReader].
func (r *CustomerStandingRepository) IsClosed(ctx context.Context, tenantID tenancy.ID, leadID string) (closed bool, err error) {
	err = r.run(ctx, tenantID, leadID, "closed", func(ctx context.Context, q *db.Queries, k standingKey) (err error) {
		closed, err = q.CustomerIsClosed(ctx, db.CustomerIsClosedParams{TenantID: k.tenant, LeadID: k.lead})
		return err
	})
	return closed, err
}

// Licences satisfies [command.CustomerStandingReader]; no row is no licence.
func (r *CustomerStandingRepository) Licences(ctx context.Context, tenantID tenancy.ID, leadID string) (out []customerlicence.Licence, err error) {
	err = r.run(ctx, tenantID, leadID, "licences", func(ctx context.Context, q *db.Queries, k standingKey) error {
		raw, qerr := q.GetCustomerLicences(ctx, db.GetCustomerLicencesParams{TenantID: k.tenant, LeadID: k.lead})
		if qerr != nil {
			return qerr
		}
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

// HasCommerce satisfies [command.CustomerStandingStore].
func (r *CustomerStandingRepository) HasCommerce(ctx context.Context, tenantID tenancy.ID, leadID string) (has bool, err error) {
	err = r.run(ctx, tenantID, leadID, "commerce", func(ctx context.Context, q *db.Queries, k standingKey) (err error) {
		has, err = q.CustomerHasCommerce(ctx, db.CustomerHasCommerceParams{TenantID: k.tenant, LeadID: k.lead})
		return err
	})
	return has, err
}

// Close satisfies [command.CustomerStandingStore].
func (r *CustomerStandingRepository) Close(ctx context.Context, tenantID tenancy.ID, leadID string, at time.Time) error {
	return r.run(ctx, tenantID, leadID, "close", func(ctx context.Context, q *db.Queries, k standingKey) error {
		return q.CloseCustomer(ctx, db.CloseCustomerParams{
			TenantID: k.tenant, LeadID: k.lead, ClosedAt: pgconv.PgTimestamp(at),
		})
	})
}

// Reopen satisfies [command.CustomerStandingStore].
func (r *CustomerStandingRepository) Reopen(ctx context.Context, tenantID tenancy.ID, leadID string, convertedAt time.Time) error {
	return r.run(ctx, tenantID, leadID, "reopen", func(ctx context.Context, q *db.Queries, k standingKey) error {
		return q.ReopenCustomer(ctx, db.ReopenCustomerParams{
			TenantID: k.tenant, LeadID: k.lead, ConvertedAt: pgconv.PgTimestamp(convertedAt),
		})
	})
}

// StoreLicences satisfies [command.CustomerStandingStore].
func (r *CustomerStandingRepository) StoreLicences(ctx context.Context, tenantID tenancy.ID, leadID string, licences []customerlicence.Licence, at time.Time) error {
	raw, err := json.Marshal(licences)
	if err != nil {
		return fmt.Errorf("customer standing: encode licences: %w", err)
	}
	return r.run(ctx, tenantID, leadID, "store licences", func(ctx context.Context, q *db.Queries, k standingKey) error {
		return q.StoreCustomerLicencesIfNewer(ctx, db.StoreCustomerLicencesIfNewerParams{
			TenantID: k.tenant, LeadID: k.lead, Licences: raw, OccurredAt: pgconv.PgTimestamp(at),
		})
	})
}
