package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// CampaignRepository is the pgx/sqlc-backed [campaign.Repository] and [query.CampaignReader].
type CampaignRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCampaignRepository wires the repository.
func NewCampaignRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CampaignRepository {
	return &CampaignRepository{tx: tx, q: db.New(pool)}
}

var (
	_ campaign.Repository  = (*CampaignRepository)(nil)
	_ query.CampaignReader = (*CampaignRepository)(nil)
)

// Add satisfies [campaign.Repository].
func (r *CampaignRepository) Add(ctx context.Context, c *campaign.Campaign) error {
	ids, err := pgconv.ParseUUIDs("id", []string{string(c.ID()), c.TenantID().String(), c.CreatedByMembershipID()})
	if err != nil {
		return fmt.Errorf("crm campaign repo: %w", err)
	}
	return runInTx(ctx, r.tx, c.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertCampaign(ctx, db.InsertCampaignParams{
			ID: ids[0], TenantID: ids[1], Name: c.Name(), CreatedByMembershipID: ids[2],
			CreatedAt: pgconv.PgRequiredTimestamp(c.CreatedAt()),
		}); err != nil {
			return fmt.Errorf("crm campaign repo: insert: %w", err)
		}
		return nil
	})
}

// UpdateByID satisfies [campaign.Repository].
func (r *CampaignRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id campaign.ID, fn func(*campaign.Campaign) (bool, error)) error {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), string(id)})
	if err != nil {
		return fmt.Errorf("crm campaign repo: %w", err)
	}
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.LockCampaign(ctx, db.LockCampaignParams{TenantID: ids[0], ID: ids[1]})
		if errors.Is(err, pgx.ErrNoRows) {
			return campaign.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm campaign repo: lock: %w", err)
		}
		c := rowToCampaign(row)
		changed, err := fn(c)
		if err != nil || !changed {
			return err
		}
		if err := q.UpdateCampaign(ctx, db.UpdateCampaignParams{
			TenantID: ids[0], ID: ids[1], ClosedAt: pgconv.PgTimestamp(c.ClosedAt()),
		}); err != nil {
			return fmt.Errorf("crm campaign repo: update: %w", err)
		}
		return nil
	})
}

// GetByID satisfies [campaign.Repository].
func (r *CampaignRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id campaign.ID) (*campaign.Campaign, error) {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), string(id)})
	if err != nil {
		return nil, fmt.Errorf("crm campaign repo: %w", err)
	}
	var out *campaign.Campaign
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetCampaign(ctx, db.GetCampaignParams{TenantID: ids[0], ID: ids[1]})
		if errors.Is(err, pgx.ErrNoRows) {
			return campaign.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm campaign repo: get: %w", err)
		}
		out = rowToCampaign(row)
		return nil
	})
	return out, err
}

// ListPage satisfies [campaign.Repository].
func (r *CampaignRepository) ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*campaign.Campaign], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*campaign.Campaign]{}, fmt.Errorf("crm campaign repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenantID, pageSize, pagination.ListCrmCampaigns,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmCampaign, error) {
			return r.q.WithTx(tx).ListCampaignsPage(ctx, db.ListCampaignsPageParams{
				TenantID: tid, CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		rowToCampaign,
		func(c *campaign.Campaign) pagination.Cursor {
			return pagination.Cursor{SortValue: c.CreatedAt(), ID: string(c.ID())}
		})
}

// AddMany satisfies [campaign.Repository].
func (r *CampaignRepository) AddMany(ctx context.Context, tenantID tenancy.ID, id campaign.ID, leadIDs []crmlead.ID, byMembershipID string, now time.Time) (int, error) {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), string(id), byMembershipID})
	if err != nil {
		return 0, fmt.Errorf("crm campaign repo: %w", err)
	}
	raw := make([]string, len(leadIDs))
	for i, l := range leadIDs {
		raw[i] = l.String()
	}
	leads, err := pgconv.ParseUUIDs("lead id", raw)
	if err != nil {
		return 0, fmt.Errorf("crm campaign repo: %w", err)
	}
	var n int64
	err = runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
		n, err = r.q.WithTx(tx).InsertCampaignLeads(ctx, db.InsertCampaignLeadsParams{
			TenantID: ids[0], CampaignID: ids[1], AddedByMembershipID: ids[2], AddedAt: pgconv.PgRequiredTimestamp(now), LeadIds: leads,
		})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("crm campaign repo: add leads: %w", err)
	}
	return int(n), nil
}

// Results satisfies [query.CampaignReader].
func (r *CampaignRepository) Results(ctx context.Context, tenantID tenancy.ID, id campaign.ID) (query.CampaignResults, error) {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), string(id)})
	if err != nil {
		return query.CampaignResults{}, fmt.Errorf("crm campaign repo: %w", err)
	}
	var out query.CampaignResults
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).CountCampaignResults(ctx, db.CountCampaignResultsParams{TenantID: ids[0], CampaignID: ids[1]})
		if err != nil {
			return fmt.Errorf("crm campaign repo: results: %w", err)
		}
		out = query.CampaignResults{Targets: int(row.Targets), Called: int(row.Called), Converted: int(row.Converted), Lost: int(row.Lost)}
		return nil
	})
	return out, err
}

// LeadsPage satisfies [query.CampaignReader].
func (r *CampaignRepository) LeadsPage(ctx context.Context, tenantID tenancy.ID, id campaign.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[query.CampaignLead], error) {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), string(id)})
	if err != nil {
		return pagination.Page[query.CampaignLead]{}, fmt.Errorf("crm campaign repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenantID, pageSize, pagination.ListCrmCampaignLeads,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.ListCampaignLeadsPageRow, error) {
			return r.q.WithTx(tx).ListCampaignLeadsPage(ctx, db.ListCampaignLeadsPageParams{
				TenantID: ids[0], CampaignID: ids[1],
				CursorAddedAt: pgconv.PgTimestamp(cursor.SortValue), CursorLeadID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		func(row db.ListCampaignLeadsPageRow) query.CampaignLead {
			var phone string
			if row.PhoneE164 != nil {
				phone = *row.PhoneE164
			}
			return query.CampaignLead{
				LeadID: pgconv.UUIDFromPg(row.ID).String(), MemberLeadID: pgconv.UUIDFromPg(row.MemberLeadID).String(),
				Name: row.ContactName, Phone: phone, City: row.City, Stage: row.Stage,
				AddedAt: pgconv.TimeFromPg(row.AddedAt), Called: row.Called,
			}
		},
		func(l query.CampaignLead) pagination.Cursor {
			return pagination.Cursor{SortValue: l.AddedAt, ID: l.MemberLeadID}
		})
}

func rowToCampaign(row db.CrmCampaign) *campaign.Campaign {
	return campaign.UnmarshalFromDB(campaign.ID(pgconv.UUIDFromPg(row.ID).String()), tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		row.Name, pgconv.UUIDFromPg(row.CreatedByMembershipID).String(), pgconv.TimeFromPg(row.CreatedAt), pgconv.TimeFromPg(row.ClosedAt))
}
