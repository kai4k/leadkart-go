package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
)

// dailyReportMemberDateIndex allows one report per member and date.
const dailyReportMemberDateIndex = "daily_reports_member_date"

// ReportRepository stores [dailyreport.Report].
type ReportRepository struct{ store }

// NewReportRepository wires the repository.
func NewReportRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ReportRepository {
	return &ReportRepository{newStore(pool, tx)}
}

var (
	_ dailyreport.Repository = (*ReportRepository)(nil)
	_ query.ReportReadModel  = (*ReportRepository)(nil)
)

// Add satisfies [dailyreport.Repository].
func (r *ReportRepository) Add(ctx context.Context, report *dailyreport.Report) error {
	s := report.Snapshot()
	ids, err := parseUUIDs(string(s.ID), s.Member)
	if err != nil {
		return err
	}
	reviews, err := json.Marshal(s.Reviews)
	if err != nil {
		return fmt.Errorf("people repo: encode reviews: %w", err)
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		err := q.InsertDailyReport(ctx, db.InsertDailyReportParams{
			ID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[1]),
			BusinessDate: pgconv.PgDate(s.BusinessDate), Notes: s.Notes, Plan: s.Plan, State: string(s.State), Reviews: reviews,
			CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == dailyReportMemberDateIndex {
			return dailyreport.ErrExists
		}
		if err != nil {
			return fmt.Errorf("people repo: add daily report: %w", err)
		}
		return publish(ctx, tx, tid, report.PullEvents())
	})
}

// GetByID satisfies [dailyreport.Repository].
func (r *ReportRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id dailyreport.ID) (*dailyreport.Report, error) {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return nil, dailyreport.ErrNotFound
	}
	var out *dailyreport.Report
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetDailyReport(ctx, db.GetDailyReportParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return dailyreport.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get daily report: %w", err)
		}
		out, err = toReport(row)
		return err
	})
	return out, err
}

// UpdateByID satisfies [dailyreport.Repository].
func (r *ReportRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id dailyreport.ID, fn func(*dailyreport.Report) (bool, error)) error {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return dailyreport.ErrNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetDailyReportForUpdate(ctx, db.GetDailyReportForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return dailyreport.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock daily report: %w", err)
		}
		report, err := toReport(row)
		if err != nil {
			return err
		}
		persist, err := fn(report)
		if err != nil || !persist {
			return err
		}
		s := report.Snapshot()
		reviews, err := json.Marshal(s.Reviews)
		if err != nil {
			return fmt.Errorf("people repo: encode reviews: %w", err)
		}
		var counts []byte
		if s.Counts != nil {
			if counts, err = json.Marshal(s.Counts); err != nil {
				return fmt.Errorf("people repo: encode counts: %w", err)
			}
		}
		if err := q.UpdateDailyReport(ctx, db.UpdateDailyReportParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid), Notes: s.Notes, Plan: s.Plan, State: string(s.State),
			SubmittedAt: pgconv.PgTimestamp(s.SubmittedAt), Snapshot: counts, Reviews: reviews,
			UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt),
		}); err != nil {
			return fmt.Errorf("people repo: update daily report: %w", err)
		}
		return publish(ctx, tx, tid, report.PullEvents())
	})
}

// List satisfies [query.ReportReadModel].
func (r *ReportRepository) List(ctx context.Context, in query.ListReportsQuery) (pagination.Page[dailyreport.Snapshot], error) {
	var none pagination.Page[dailyreport.Snapshot]
	tid, err := uuid.Parse(in.TenantID.String())
	if err != nil {
		return none, fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	var state *string
	if in.State != dailyreport.AnyState {
		state = new(string(in.State))
	}
	var from, to pgtype.Date
	if !in.From.IsZero() {
		from = pgconv.PgDate(in.From)
	}
	if !in.To.IsZero() {
		to = pgconv.PgDate(in.To)
	}
	members := memberFilter(in.Members)
	after := optionalUUID(in.Cursor.ID)
	var rowErr error
	page, err := pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleDailyReports,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeopleDailyReport, error) {
			q := r.q.WithTx(tx)
			var afterDate pgtype.Date
			if !in.Cursor.SortValue.IsZero() {
				afterDate = pgconv.PgDate(in.Cursor.SortValue)
			}
			switch in.Sort {
			case query.SortSubmittedDesc:
				return q.ListDailyReportsBySubmitted(ctx, db.ListDailyReportsBySubmittedParams{
					TenantID: pgconv.PgUUID(tid), Members: members, State: state, FromDate: from, ToDate: to,
					AfterAt: pgconv.PgTimestamp(in.Cursor.SortValue), AfterID: after, PageSize: limit,
				})
			case query.SortDateAsc:
				return q.ListDailyReportsByDateAsc(ctx, db.ListDailyReportsByDateAscParams{
					TenantID: pgconv.PgUUID(tid), Members: members, State: state, FromDate: from, ToDate: to,
					AfterDate: afterDate, AfterID: after, PageSize: limit,
				})
			}
			return q.ListDailyReportsByDateDesc(ctx, db.ListDailyReportsByDateDescParams{
				TenantID: pgconv.PgUUID(tid), Members: members, State: state, FromDate: from, ToDate: to,
				AfterDate: afterDate, AfterID: after, PageSize: limit,
			})
		},
		func(row db.PeopleDailyReport) dailyreport.Snapshot {
			report, err := toReport(row)
			if err != nil {
				rowErr = err
				return dailyreport.Snapshot{}
			}
			return report.Snapshot()
		},
		func(s dailyreport.Snapshot) pagination.Cursor {
			if in.Sort == query.SortSubmittedDesc {
				return pagination.Cursor{Key: in.Sort, SortValue: s.SubmittedAt, ID: string(s.ID)}
			}
			return pagination.Cursor{Key: in.Sort, SortValue: s.BusinessDate, ID: string(s.ID)}
		})
	return page, errors.Join(err, rowErr)
}

// ListBetween satisfies [query.ReportReadModel].
func (r *ReportRepository) ListBetween(ctx context.Context, tenantID tenancy.ID, members []string, from, to time.Time) ([]dailyreport.Snapshot, error) {
	var out []dailyreport.Snapshot
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListDailyReportsBetween(ctx, db.ListDailyReportsBetweenParams{
			TenantID: pgconv.PgUUID(tid), Members: memberFilter(members), FromDate: pgconv.PgDate(from), ToDate: pgconv.PgDate(to),
		})
		if err != nil {
			return fmt.Errorf("people repo: list daily reports: %w", err)
		}
		for _, row := range rows {
			report, err := toReport(row)
			if err != nil {
				return err
			}
			out = append(out, report.Snapshot())
		}
		return nil
	})
	return out, err
}

// CountPending satisfies [query.ReportReadModel].
func (r *ReportRepository) CountPending(ctx context.Context, tenantID tenancy.ID, leave, corrections, reports []string) (query.PendingDecisions, error) {
	var out query.PendingDecisions
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.CountPendingDecisions(ctx, db.CountPendingDecisionsParams{
			TenantID: pgconv.PgUUID(tid), LeaveMembers: memberFilter(leave),
			CorrectionMembers: memberFilter(corrections), ReportMembers: memberFilter(reports),
		})
		if err != nil {
			return fmt.Errorf("people repo: count pending decisions: %w", err)
		}
		out = query.PendingDecisions{Leave: row.LeaveToDecide, Corrections: row.CorrectionsToDecide, Reports: row.ReportsToReview}
		return nil
	})
	return out, err
}

// ListReportRequiredTenants names the companies that require daily reports.
func (r *ReportRepository) ListReportRequiredTenants(ctx context.Context) ([]tenancy.ID, error) {
	var out []tenancy.ID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		ids, err := r.q.WithTx(tx).ListReportRequiredTenants(ctx)
		if err != nil {
			return fmt.Errorf("people repo: list report tenants: %w", err)
		}
		for _, id := range ids {
			out = append(out, tenancy.ID(uuidString(id)))
		}
		return nil
	})
	return out, err
}

// AddDue satisfies [command.DueLedger]: the event is published only for the first record of a day.
func (r *ReportRepository) AddDue(ctx context.Context, e dailyreport.DueEvent) error {
	// The record and its event commit together under TxScopeTenant (runInTx).
	mid, err := uuid.Parse(e.Member)
	if err != nil {
		return fmt.Errorf("people repo: parse member id: %w", err)
	}
	return r.runInTx(ctx, e.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		n, err := q.InsertReportDueSent(ctx, db.InsertReportDueSentParams{
			TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(mid), BusinessDate: pgconv.PgDate(e.Date),
			SentAt: pgconv.PgRequiredTimestamp(e.At),
		})
		if err != nil {
			return fmt.Errorf("people repo: record report due: %w", err)
		}
		if n == 0 {
			return nil
		}
		return publish(ctx, tx, tid, []dailyreport.DueEvent{e})
	})
}

// memberFilter keeps nil as "everyone"; an empty list matches nobody.
func memberFilter(members []string) []pgtype.UUID {
	if members == nil {
		return nil
	}
	out := make([]pgtype.UUID, 0, len(members))
	for _, m := range members {
		if id, err := uuid.Parse(m); err == nil {
			out = append(out, pgconv.PgUUID(id))
		}
	}
	return out
}

func toReport(row db.PeopleDailyReport) (*dailyreport.Report, error) {
	s := dailyreport.Snapshot{
		ID: dailyreport.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)), Member: uuidString(row.MembershipID),
		BusinessDate: pgconv.TimeFromPgDate(row.BusinessDate), Notes: row.Notes, Plan: row.Plan, State: dailyreport.State(row.State),
		SubmittedAt: pgconv.TimeFromPg(row.SubmittedAt), CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}
	if len(row.Snapshot) > 0 {
		if err := json.Unmarshal(row.Snapshot, &s.Counts); err != nil {
			return nil, fmt.Errorf("people repo: decode counts: %w", err)
		}
	}
	if err := json.Unmarshal(row.Reviews, &s.Reviews); err != nil {
		return nil, fmt.Errorf("people repo: decode reviews: %w", err)
	}
	return dailyreport.UnmarshalFromDB(s), nil
}
