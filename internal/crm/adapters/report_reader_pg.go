package adapters

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

var _ query.ReportReader = (*ReportReader)(nil)

// ReportReader reads the CRM reports. Its transactions are tenant-bound (TxScopeTenant semantics)
// through WithinTxPgxTenant.
type ReportReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReportReader wires the reader.
func NewReportReader(pool *pgxpool.Pool, tx *pg.Transactor) *ReportReader {
	return &ReportReader{tx: tx, q: db.New(pool)}
}

// ReportLeads reads the filtered leads' report facts.
func (r *ReportReader) ReportLeads(ctx context.Context, f query.ReportLeadFilter) ([]query.ReportLead, error) {
	tid, err := pgconv.ParseUUID("tenant id", f.TenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm reports: %w", err)
	}
	var out []query.ReportLead
	err = r.tx.WithinTxPgxTenant(ctx, f.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListReportLeads(ctx, db.ListReportLeadsParams{
			TenantID: tid, Assignees: f.Assignees, Reps: f.Reps,
			Source: pgconv.ZeroToNil(f.Source), StateCode: pgconv.ZeroToNil(f.StateCode), Stage: pgconv.ZeroToNil(f.Stage), Temperature: pgconv.ZeroToNil(f.Temperature),
			OpenOnly:    f.OpenOnly,
			CreatedFrom: pgconv.PgTimestamp(f.CreatedFrom), CreatedBefore: pgconv.PgTimestamp(f.CreatedBefore),
			LostFrom: pgconv.PgTimestamp(f.LostFrom), LostBefore: pgconv.PgTimestamp(f.LostBefore),
		})
		if err != nil {
			return err
		}
		out = make([]query.ReportLead, len(rows))
		for i, v := range rows {
			source := "manual"
			switch {
			case v.SourcePurchaseID.Valid:
				source = "purchased"
			case v.ImportID.Valid:
				source = "imported"
			}
			out[i] = query.ReportLead{
				AssigneeID: uuidStringOrEmpty(v.AssigneeMembershipID), Source: source, Stage: v.Stage, Temperature: v.Temperature,
				LostReason: v.LostReasonCode, LostBy: uuidStringOrEmpty(v.LostByMembershipID),
				ConvertedFrom: v.ConvertedFromStage,
				Created:       pgconv.TimeFromPg(v.CreatedAt), LastContacted: pgconv.TimeFromPg(v.LastContactedAt),
				Contacted: pgconv.TimeFromPg(v.ContactedAt), Interested: pgconv.TimeFromPg(v.InterestedAt),
				Negotiation: pgconv.TimeFromPg(v.NegotiationAt), Converted: pgconv.TimeFromPg(v.ConvertedAt), Lost: pgconv.TimeFromPg(v.LostAt),
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("crm reports: list leads: %w", err)
	}
	return out, nil
}

// CallSlots counts the calls by weekday, hour and outcome.
func (r *ReportReader) CallSlots(ctx context.Context, f query.CallFilter) ([]query.CallSlot, error) {
	params := db.CountCallsByHourParams{
		OffsetMinutes: int32(f.OffsetMinutes), //nolint:gosec // a UTC offset, under a day
		LoggedFrom:    pgconv.PgTimestamp(f.From), LoggedBefore: pgconv.PgTimestamp(f.Before), Outcomes: f.Outcomes,
	}
	var err error
	if params.TenantID, err = pgconv.ParseUUID("tenant id", f.TenantID.String()); err != nil {
		return nil, fmt.Errorf("crm reports: %w", err)
	}
	if params.Loggers, err = uuidFilter("logger id", f.Loggers); err != nil {
		return nil, fmt.Errorf("crm reports: %w", err)
	}
	if params.Reps, err = uuidFilter("rep id", f.Reps); err != nil {
		return nil, fmt.Errorf("crm reports: %w", err)
	}
	var out []query.CallSlot
	err = r.tx.WithinTxPgxTenant(ctx, f.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).CountCallsByHour(ctx, params)
		if err != nil {
			return err
		}
		out = make([]query.CallSlot, len(rows))
		for i, v := range rows {
			out[i] = query.CallSlot{Weekday: int(v.Weekday), Hour: int(v.Hour), Outcome: v.Outcome, Calls: v.Calls}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("crm reports: calls by hour: %w", err)
	}
	return out, nil
}

// CompanyCalls reads one keyset page of the company's calls on (logged_at, id).
func (r *ReportReader) CompanyCalls(ctx context.Context, q query.ListCallsQuery) (pagination.Page[query.CompanyCall], error) {
	var none pagination.Page[query.CompanyCall]
	tid, err := pgconv.ParseUUID("tenant id", q.TenantID.String())
	if err != nil {
		return none, fmt.Errorf("crm reports: %w", err)
	}
	loggers, err := uuidFilter("logger id", q.Loggers)
	if err != nil {
		return none, fmt.Errorf("crm reports: %w", err)
	}
	members, err := pgconv.ParseUUIDs("lead assignee id", slices.DeleteFunc(slices.Clone(q.LeadScope), func(s string) bool { return s == crmlead.UnassignedPool }))
	if err != nil {
		return none, fmt.Errorf("crm reports: %w", err)
	}
	list := pagination.ListCrmCalls
	if q.OldestFirst {
		list = pagination.ListCrmCallsOldest
	}
	return pg.KeysetPage(ctx, r.tx, q.TenantID, q.PageSize, list,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.ListCompanyCallsNewestRow, error) {
			p := db.ListCompanyCallsNewestParams{
				Scoped: len(q.LeadScope) > 0, LeadMembers: members, LeadPool: slices.Contains(q.LeadScope, crmlead.UnassignedPool),
				TenantID: tid, LoggedFrom: pgconv.PgTimestamp(q.Since), LoggedBefore: pgconv.PgTimestamp(q.Before),
				Loggers: loggers, Outcome: pgconv.ZeroToNil(q.Outcome), LeadID: uuidParamOpt(q.LeadID),
				CursorLoggedAt: pgconv.PgTimestamp(q.Cursor.SortValue), CursorID: uuidParamOpt(q.Cursor.ID), PageSize: limit,
			}
			if !q.OldestFirst {
				return r.q.WithTx(tx).ListCompanyCallsNewest(ctx, p)
			}
			rows, err := r.q.WithTx(tx).ListCompanyCallsOldest(ctx, db.ListCompanyCallsOldestParams(p))
			out := make([]db.ListCompanyCallsNewestRow, len(rows))
			for i, v := range rows {
				out[i] = db.ListCompanyCallsNewestRow(v)
			}
			return out, err
		},
		func(v db.ListCompanyCallsNewestRow) query.CompanyCall {
			c := query.CompanyCall{
				ID: uuidStringOrEmpty(v.ID), Outcome: v.Outcome,
				LoggedBy: uuidStringOrEmpty(v.LoggedByMembershipID), LoggedAt: pgconv.TimeFromPg(v.LoggedAt),
			}
			if v.LeadVisible {
				c.LeadID, c.LeadName, c.Notes = uuidStringOrEmpty(v.LeadID), v.LeadName, v.Notes
			}
			return c
		},
		func(c query.CompanyCall) pagination.Cursor {
			return pagination.Cursor{SortValue: c.LoggedAt, ID: c.ID}
		})
}

// uuidFilter is ids as a query filter: none is NULL, which does not narrow (an empty array matches nothing).
func uuidFilter(what string, ids []string) ([]pgtype.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return pgconv.ParseUUIDs(what, ids)
}
