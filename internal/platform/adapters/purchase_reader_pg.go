package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadPurchase(ctx, pgconv.PgUUID(pid))
		if errors.Is(err, pgx.ErrNoRows) {
			return platformlead.ErrPurchaseNotFound
		}
		if err != nil {
			return fmt.Errorf("purchase reader: get: %w", err)
		}
		out = purchaseRecord(db.ListTenantPurchasesNewestRow(row)) // the same columns in the same order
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

var _ query.PurchaseLister = (*PurchaseReader)(nil)

// ListPurchases answers up to limit of the company's purchases in the sort after the cursor (only the member's own when
// only is set). It reads under the company's own scope with custom plans: its filters are optional arms.
func (r *PurchaseReader) ListPurchases(
	ctx context.Context, tenant platformlead.TenantID, only *unverifiedcontact.MembershipID, sort listquery.Sort,
	f query.PurchaseFilter, cursor pagination.Cursor, limit int,
) ([]query.PurchaseRecord, error) {
	tid, err := uuid.Parse(tenant.String())
	if err != nil {
		return nil, fmt.Errorf("purchase reader: tenant id: %w", err)
	}
	var member pgtype.UUID
	if only != nil {
		m, err := uuid.Parse(only.String())
		if err != nil {
			return nil, fmt.Errorf("purchase reader: membership id: %w", err)
		}
		member = pgconv.PgUUID(m)
	}
	desc := sort.Desc()
	t, _, id := bound(cursor, desc)
	var out []query.PurchaseRecord
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenant), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if desc {
			rows, err := q.ListTenantPurchasesNewest(ctx, db.ListTenantPurchasesNewestParams{
				Tenant: pgconv.PgUUID(tid), Membership: member, States: nilIfEmptySlice(f.States), PricingModes: nilIfEmptySlice(f.PricingModes),
				Tiers: nilIfEmptySlice(f.Tiers), FromAt: pgconv.PgTimestampPtr(f.From), ToAt: pgconv.PgTimestampPtr(f.To),
				QTokens: nilIfEmptySlice(f.Q), CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit),
			})
			for _, r := range rows {
				out = append(out, purchaseRecord(r))
			}
			return err
		}
		rows, err := q.ListTenantPurchasesOldest(ctx, db.ListTenantPurchasesOldestParams{
			Tenant: pgconv.PgUUID(tid), Membership: member, States: nilIfEmptySlice(f.States), PricingModes: nilIfEmptySlice(f.PricingModes),
			Tiers: nilIfEmptySlice(f.Tiers), FromAt: pgconv.PgTimestampPtr(f.From), ToAt: pgconv.PgTimestampPtr(f.To),
			QTokens: nilIfEmptySlice(f.Q), CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit),
		})
		for _, r := range rows {
			out = append(out, purchaseRecord(db.ListTenantPurchasesNewestRow(r)))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("purchase reader: list: %w", err)
	}
	return out, nil
}

// pageLimit is a statement's page size: the page and the one row that says there is more.
func pageLimit(limit int) int32 {
	return int32(min(limit, pagination.MaxPageSize+1)) //nolint:gosec // G115: a page size, at most MaxPageSize+1
}

// purchaseRecord maps a row (the two sorts' row types are one shape, converted to this one).
func purchaseRecord(row db.ListTenantPurchasesNewestRow) query.PurchaseRecord {
	rec := query.PurchaseRecord{
		Purchase: platformlead.PurchaseSnapshot{
			ID: platformlead.PurchaseID(pgconv.UUIDFromPg(row.ID).String()), LeadID: platformlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
			TenantID:       platformlead.TenantID(pgconv.UUIDFromPg(row.TenantID).String()),
			MembershipID:   unverifiedcontact.MembershipID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
			ListPricePaisa: row.ListPricePaisa, AmountPaisa: row.AmountPaisa, State: platformlead.PurchaseState(row.State),
			Version: row.Version, FailureCode: row.FailureCode, PurchasedAt: pgconv.TimeFromPg(row.PurchasedAt), RequestedAt: pgconv.TimeFromPg(row.RequestedAt),
			ConfirmedAt: pgconv.TimePtrFromPg(row.ConfirmedAt), FailedAt: pgconv.TimePtrFromPg(row.FailedAt),
		},
		CrmLinkedExisting: row.CrmLinkedExisting,
	}
	if row.PricingMode != nil {
		rec.Purchase.PricingMode = *row.PricingMode
	}
	if row.CrmLeadID.Valid {
		rec.CrmLeadID = pgconv.UUIDFromPg(row.CrmLeadID).String()
	}
	if row.LeadMaskedName != nil {
		rec.Lead = &query.LeadFacts{
			MaskedName: *row.LeadMaskedName, City: deref(row.LeadCity), District: deref(row.LeadDistrict),
			State: deref(row.LeadState), Tier: deref(row.LeadTier),
		}
	}
	return rec
}
