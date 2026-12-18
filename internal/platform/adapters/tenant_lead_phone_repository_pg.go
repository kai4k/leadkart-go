package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// TenantLeadPhones is the projection of the numbers a company's CRM holds (platform.tenant_lead_phones): it implements
// [command.LeadPhoneRecorder] (the writes, platform scope) and [command.CrmPhoneChecker] (the purchase's question).
// A projection of the CRM's events, not an aggregate: there is no lifecycle to guard, only the newest event per lead.
type TenantLeadPhones struct {
	tx    *pg.Transactor
	q     *db.Queries
	phone PhoneKeyer
}

// NewTenantLeadPhones wires the projection; keyer must be the one the marketplace leads' repository uses (the zero keyer keys
// nothing, so nothing matches).
func NewTenantLeadPhones(pool *pgxpool.Pool, tx *pg.Transactor, keyer PhoneKeyer) *TenantLeadPhones {
	return &TenantLeadPhones{tx: tx, q: db.New(pool), phone: keyer}
}

var (
	_ command.LeadPhoneRecorder = (*TenantLeadPhones)(nil)
	_ command.CrmPhoneChecker     = (*TenantLeadPhones)(nil)
)

// Upsert records the leads' keyed numbers in one statement.
func (r *TenantLeadPhones) Upsert(ctx context.Context, tenantID platformlead.TenantID, rows []command.LeadPhone, at time.Time) error {
	tenant, err := uuid.Parse(tenantID.String())
	if err != nil {
		return fmt.Errorf("tenant lead phones: tenant id: %w", err)
	}
	leadIDs := make([]pgtype.UUID, len(rows))
	keys := make([][]byte, len(rows))
	for i, row := range rows {
		id, err := uuid.Parse(row.LeadID)
		if err != nil {
			return fmt.Errorf("tenant lead phones: lead id: %w", err)
		}
		leadIDs[i] = pgconv.PgUUID(id)
		keys[i] = r.phone.Key(row.PhoneE164)
	}
	return r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).UpsertTenantLeadPhones(ctx, db.UpsertTenantLeadPhonesParams{
			TenantID: pgconv.PgUUID(tenant), LeadIds: leadIDs, PhoneKeys: keys, OccurredAt: pgconv.PgRequiredTimestamp(at),
		})
	})
}

// Holds reports whether a lead of the company's CRM holds the marketplace lead's number.
func (r *TenantLeadPhones) Holds(ctx context.Context, tenant platformlead.TenantID, lead platformlead.ID) (bool, error) {
	t, err := uuid.Parse(tenant.String())
	if err != nil {
		return false, fmt.Errorf("tenant lead phones: tenant id: %w", err)
	}
	l, err := uuid.Parse(lead.String())
	if err != nil {
		return false, fmt.Errorf("tenant lead phones: lead id: %w", err)
	}
	var held bool
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		h, err := r.q.WithTx(tx).TenantHoldsLeadPhone(ctx, db.TenantHoldsLeadPhoneParams{TenantID: pgconv.PgUUID(t), LeadID: pgconv.PgUUID(l)})
		held = h
		return err
	})
	if err != nil {
		return false, fmt.Errorf("tenant lead phones: holds: %w", err)
	}
	return held, nil
}
