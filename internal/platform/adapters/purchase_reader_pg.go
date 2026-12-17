package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// PurchaseReader is the pgx/sqlc read model of one purchase ([query.PurchaseReader]). It reads under the company's own
// scope (TxScopeTenant via WithinTxPgxTenant): row level security shows a company its own purchase rows and no other's.
type PurchaseReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPurchaseReader wires the reader.
func NewPurchaseReader(pool *pgxpool.Pool, tx *pg.Transactor) *PurchaseReader {
	return &PurchaseReader{tx: tx, q: db.New(pool)}
}

var _ query.PurchaseReader = (*PurchaseReader)(nil)

// GetPurchase returns the purchase the company holds, with the lead's facts while the company may still see the lead, or
// [platformlead.ErrPurchaseNotFound].
func (r *PurchaseReader) GetPurchase(ctx context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (query.PurchaseRecord, error) {
	pid, err := uuid.Parse(id.String())
	if err != nil {
		return query.PurchaseRecord{}, platformlead.ErrPurchaseNotFound
	}
	var out query.PurchaseRecord
	err = r.tx.WithinTxPgxTenant(ctx, tenant.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadPurchase(ctx, pgconv.PgUUID(pid))
		if errors.Is(err, pgx.ErrNoRows) {
			return platformlead.ErrPurchaseNotFound
		}
		if err != nil {
			return fmt.Errorf("purchase reader: get: %w", err)
		}
		s := platformlead.PurchaseSnapshot{
			ID: platformlead.PurchaseID(pgconv.UUIDFromPg(row.ID).String()), LeadID: platformlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
			TenantID:       platformlead.TenantID(pgconv.UUIDFromPg(row.TenantID).String()),
			MembershipID:   unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
			ListPricePaisa: row.ListPricePaisa, AmountPaisa: row.AmountPaisa, State: platformlead.PurchaseState(row.State),
			FailureCode: row.FailureCode, PurchasedAt: pgconv.TimeFromPg(row.PurchasedAt), RequestedAt: pgconv.TimeFromPg(row.RequestedAt),
			ConfirmedAt: pgconv.TimePtrFromPg(row.ConfirmedAt), FailedAt: pgconv.TimePtrFromPg(row.FailedAt),
		}
		if row.PricingMode != nil {
			s.PricingMode = *row.PricingMode
		}
		out = query.PurchaseRecord{Purchase: s, CrmLinkedExisting: row.CrmLinkedExisting}
		if row.CrmLeadID.Valid {
			out.CrmLeadID = pgconv.UUIDFromPg(row.CrmLeadID).String()
		}
		if row.LeadContactName != nil {
			out.Lead = &query.LeadFacts{
				ContactName: *row.LeadContactName, City: deref(row.LeadCity), District: deref(row.LeadDistrict),
				State: deref(row.LeadState), Tier: deref(row.LeadTier),
			}
		}
		return nil
	})
	return out, err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
