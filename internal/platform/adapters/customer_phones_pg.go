package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// CustomerPhonesPg is the projection of each company's customers' phones (platform.tenant_customer_phones).
type CustomerPhonesPg struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCustomerPhones wires the projection.
func NewCustomerPhones(pool *pgxpool.Pool, tx *pg.Transactor) *CustomerPhonesPg {
	return &CustomerPhonesPg{tx: tx, q: db.New(pool)}
}

var (
	_ command.CustomerPhoneRecorder = (*CustomerPhonesPg)(nil)
	_ command.OwnCustomerChecker    = (*CustomerPhonesPg)(nil)
)

// Record implements [command.CustomerPhoneRecorder] on the platform plane (the company's own plane only reads).
func (r *CustomerPhonesPg) Record(ctx context.Context, tenant platformlead.TenantID, customers []command.CustomerPhone, at time.Time) error {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return fmt.Errorf("customer phones: tenant id: %w", err)
	}
	params := db.UpsertTenantCustomerPhonesParams{Tenant: pgconv.PgUUID(tid), OccurredAt: pgconv.PgRequiredTimestamp(at)}
	for _, c := range customers {
		lid, err := uuid.Parse(c.CrmLeadID)
		if err != nil {
			return fmt.Errorf("customer phones: crm lead id: %w", err)
		}
		params.CrmLeadIds = append(params.CrmLeadIds, pgconv.PgUUID(lid))
		params.Mobiles = append(params.Mobiles, c.PhoneE164)
	}
	return r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).UpsertTenantCustomerPhones(ctx, params); err != nil {
			return fmt.Errorf("customer phones: upsert: %w", err)
		}
		return nil
	})
}

// HidesLead implements [command.OwnCustomerChecker], under the company's own scope.
func (r *CustomerPhonesPg) HidesLead(ctx context.Context, tenant platformlead.TenantID, lead platformlead.ID) (bool, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return false, fmt.Errorf("customer phones: tenant id: %w", err)
	}
	lid, err := uuid.Parse(lead.String())
	if err != nil {
		return false, nil //nolint:nilerr // an id that is no UUID names no lead; the purchase answers that
	}
	var hidden bool
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		hidden, err = r.q.WithTx(tx).LeadHiddenAsOwnCustomer(ctx, db.LeadHiddenAsOwnCustomerParams{ID: pgconv.PgUUID(lid), Tenant: pgconv.PgUUID(tid)})
		return err
	})
	if err != nil {
		return false, fmt.Errorf("customer phones: hidden: %w", err)
	}
	return hidden, nil
}
