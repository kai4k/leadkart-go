// deposit_slip_repository_pg.go — deposit slips (migration 20261130040004). A slip row and its cheque
// lines are one aggregate, written together; a cheque is on at most one OPEN slip (a partial unique
// index), so a second draft naming it fails with [depositslip.ErrChequeOnOpenSlip].

package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// DepositSlipRepository is the pgx/sqlc-backed [depositslip.Repository] and [query.DepositSlipReader].
// Tenant-scoped (TxScopeTenant semantics): statements filter tenant_id and the transaction binds the
// tenant GUC so RLS holds.
type DepositSlipRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewDepositSlipRepository wires the repository.
func NewDepositSlipRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DepositSlipRepository {
	return &DepositSlipRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var (
	_ depositslip.Repository  = (*DepositSlipRepository)(nil)
	_ query.DepositSlipReader = (*DepositSlipRepository)(nil)
	_ command.OpenSlipReader  = (*DepositSlipRepository)(nil)
)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one.
func (r *DepositSlipRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// OpenSlipOf satisfies [command.OpenSlipReader]: the draft slip a cheque is on (its DS number), if any.
// Joins the transaction on ctx.
func (r *DepositSlipRepository) OpenSlipOf(ctx context.Context, tenantID tenancy.ID, chequeID cheque.ID) (string, bool, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return "", false, err
	}
	cid, err := parseUUID("cheque id", chequeID.String())
	if err != nil {
		return "", false, err
	}
	var number string
	var found bool
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).OpenSlipOfCheque(ctx, db.OpenSlipOfChequeParams{TenantID: tid, ChequeID: cid})
		if qerr != nil {
			return fmt.Errorf("deposit slip repo: open slip of a cheque: %w", qerr)
		}
		for _, seq := range rows {
			number, found = documentnumber.Format(documentnumber.KindDepositSlip, seq), true
		}
		return nil
	})
	return number, found, err
}

func (r *DepositSlipRepository) loadLines(ctx context.Context, q *db.Queries, tid, sid uuid.UUID) ([]depositslip.Line, error) {
	rows, err := q.ListDepositSlipCheques(ctx, db.ListDepositSlipChequesParams{TenantID: pgconv.PgUUID(tid), SlipID: pgconv.PgUUID(sid)})
	if err != nil {
		return nil, fmt.Errorf("deposit slip repo: lines: %w", err)
	}
	out := make([]depositslip.Line, len(rows))
	for i, row := range rows {
		out[i] = depositslip.Line{ChequeID: pgconv.UUIDFromPg(row.ChequeID).String(), AmountPaise: row.AmountPaise}
	}
	return out, nil
}

func rowToSlip(row db.OrdersDepositSlip, lines []depositslip.Line) (*depositslip.Slip, error) {
	printed, err := unmarshalPrinted(row.Seller, row.BankAccount)
	if err != nil {
		return nil, err
	}
	return depositslip.UnmarshalFromDB(depositslip.Snapshot{
		Printed: printed,
		ID:      depositslip.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, BankAccountID: pgconv.UUIDFromPg(row.BankAccountID).String(), BankLabel: row.BankLabel,
		State: depositslip.State(row.State), DepositOn: dateOut(row.DepositOn), Lines: lines,
		CreatedBy: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

func (r *DepositSlipRepository) writeLines(ctx context.Context, q *db.Queries, s *depositslip.Slip, tid, sid uuid.UUID, by uuid.UUID) error {
	if err := q.DeleteDepositSlipCheques(ctx, db.DeleteDepositSlipChequesParams{TenantID: pgconv.PgUUID(tid), SlipID: pgconv.PgUUID(sid)}); err != nil {
		return fmt.Errorf("deposit slip repo: clear lines: %w", err)
	}
	draft := s.State() == depositslip.StateDraft
	for _, l := range s.Lines() {
		cid, err := uuid.Parse(l.ChequeID)
		if err != nil {
			return fmt.Errorf("deposit slip repo: parse cheque id: %w", err)
		}
		if err := q.InsertDepositSlipCheque(ctx, db.InsertDepositSlipChequeParams{
			TenantID: pgconv.PgUUID(tid), SlipID: pgconv.PgUUID(sid), ChequeID: pgconv.PgUUID(cid), AmountPaise: l.AmountPaise,
			Draft: draft, CreatedBy: pgconv.PgUUID(by),
		}); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_orders_deposit_slip_cheques_open" {
				return depositslip.ErrChequeOnOpenSlip
			}
			return fmt.Errorf("deposit slip repo: add line: %w", err)
		}
	}
	return nil
}

// Add stores a new slip with its cheques.
func (r *DepositSlipRepository) Add(ctx context.Context, s *depositslip.Slip) error {
	tid, err := uuid.Parse(s.TenantID().String())
	if err != nil {
		return fmt.Errorf("deposit slip repo: parse tenant id: %w", err)
	}
	sid, err := uuid.Parse(s.ID().String())
	if err != nil {
		return fmt.Errorf("deposit slip repo: parse id: %w", err)
	}
	bank, err := uuid.Parse(s.BankAccountID())
	if err != nil {
		return fmt.Errorf("deposit slip repo: parse bank account id: %w", err)
	}
	by, err := uuid.Parse(s.CreatedBy().String())
	if err != nil {
		return fmt.Errorf("deposit slip repo: parse creator: %w", err)
	}
	return r.runInTx(ctx, s.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.InsertDepositSlip(ctx, db.InsertDepositSlipParams{
			ID: pgconv.PgUUID(sid), TenantID: pgconv.PgUUID(tid), NumberSeq: s.NumberSeq(), BankAccountID: pgconv.PgUUID(bank),
			BankLabel: s.BankLabel(), State: string(s.State()), CreatedBy: pgconv.PgUUID(by),
			CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()),
		}); err != nil {
			return fmt.Errorf("deposit slip repo: insert: %w", err)
		}
		return r.writeLines(ctx, q, s, tid, sid, by)
	})
}

// GetByID returns the slip with its cheques, or [depositslip.ErrNotFound].
func (r *DepositSlipRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id depositslip.ID) (*depositslip.Slip, error) {
	tid, sid, err := parseSlipKey(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *depositslip.Slip
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, gerr := q.GetDepositSlip(ctx, db.GetDepositSlipParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(sid)})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return depositslip.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("deposit slip repo: get: %w", gerr)
		}
		lines, lerr := r.loadLines(ctx, q, tid, sid)
		if lerr != nil {
			return lerr
		}
		out, lerr = rowToSlip(db.OrdersDepositSlip(row), lines)
		return lerr
	})
	return out, err
}

func slipDate(s *depositslip.Slip) pgtype.Date {
	if s.DepositOn() == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*s.DepositOn())
}

func parseSlipKey(tenantID tenancy.ID, id depositslip.ID) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("deposit slip repo: parse tenant id: %w", err)
	}
	sid, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("deposit slip repo: parse id: %w", err)
	}
	return tid, sid, nil
}

// UpdateByID runs fn against a row-locked slip and stores it with its cheques.
func (r *DepositSlipRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id depositslip.ID, fn func(*depositslip.Slip) (bool, error)) error {
	tid, sid, err := parseSlipKey(tenantID, id)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, gerr := q.GetDepositSlipForUpdate(ctx, db.GetDepositSlipForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(sid)})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return depositslip.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("deposit slip repo: lock: %w", gerr)
		}
		lines, lerr := r.loadLines(ctx, q, tid, sid)
		if lerr != nil {
			return lerr
		}
		s, herr := rowToSlip(db.OrdersDepositSlip(row), lines)
		if herr != nil {
			return herr
		}
		persist, ferr := fn(s)
		if ferr != nil || !persist {
			return ferr
		}
		by := pgconv.UUIDFromPg(row.CreatedByMembershipID)
		seller, account, merr := marshalPrinted(s.Printed())
		if merr != nil {
			return merr
		}
		if err := q.UpdateDepositSlip(ctx, db.UpdateDepositSlipParams{
			TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(sid), State: string(s.State()), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()),
			DepositOn: slipDate(s), Seller: seller, BankAccount: account,
		}); err != nil {
			return fmt.Errorf("deposit slip repo: update: %w", err)
		}
		return r.writeLines(ctx, q, s, tid, sid, by)
	})
}

// depositSlipParams binds the filter of the slips list, which its export count shares.
func depositSlipParams(tenantID tenancy.ID, filter query.DepositSlipFilter, limit int32) (db.ListDepositSlipsFilteredPageParams, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return db.ListDepositSlipsFilteredPageParams{}, fmt.Errorf("deposit slip repo: parse tenant id: %w", err)
	}
	params := db.ListDepositSlipsFilteredPageParams{TenantID: pgconv.PgUUID(tid), RowLimit: limit,
		States: filter.States, NumberSeq: filter.NumberSeq,
		CreatedFrom: pgconv.PgTimestampPtr(filter.CreatedFrom), CreatedTo: pgconv.PgTimestampPtr(filter.CreatedTo)}
	for _, raw := range filter.BankAccountIDs {
		id, perr := uuid.Parse(raw)
		if perr != nil {
			return db.ListDepositSlipsFilteredPageParams{}, fmt.Errorf("deposit slip repo: parse bank account id: %w", perr)
		}
		params.BankAccountIds = append(params.BankAccountIds, pgconv.PgUUID(id))
	}
	return params, nil
}

// ListPage returns the filtered slips newest first after the cursor, each with its cheque count and total.
func (r *DepositSlipRepository) ListPage(ctx context.Context, tenantID tenancy.ID, filter query.DepositSlipFilter, cursor pagination.Cursor, limit int) ([]query.DepositSlipView, error) {
	params, err := depositSlipParams(tenantID, filter, int32(limit)) //nolint:gosec // a page size
	if err != nil {
		return nil, err
	}
	if cursor.ID != "" {
		cid, perr := uuid.Parse(cursor.ID)
		if perr != nil {
			return nil, fmt.Errorf("deposit slip repo: parse cursor id: %w", perr)
		}
		params.HasCursor, params.CursorCreatedAt, params.CursorID = true, pgconv.PgRequiredTimestamp(cursor.SortValue), pgconv.PgUUID(cid)
	}
	var out []query.DepositSlipView
	// the filtered statement is planned custom; the plain page keeps the cached plan
	run := r.runInTx
	if !filter.Empty() {
		run = func(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
			return r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), fn)
		}
	}
	err = run(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.slipRows(ctx, tx, filter.Empty(), params)
		if qerr != nil {
			return fmt.Errorf("deposit slip repo: list: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.DepositSlipView{
				ID: pgconv.UUIDFromPg(row.ID).String(), NumberDisplay: documentnumber.Format(documentnumber.KindDepositSlip, row.NumberSeq),
				BankAccountID: pgconv.UUIDFromPg(row.BankAccountID).String(), BankLabel: row.BankLabel, State: row.State,
				DepositOn: dateOut(row.DepositOn), ChequeCount: int(row.ChequeCount), TotalPaise: row.TotalPaise,
				CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
			})
		}
		return nil
	})
	return out, err
}

// slipRows reads one page: the plain statement, or the filtered one when a filter is set.
func (r *DepositSlipRepository) slipRows(ctx context.Context, tx pgx.Tx, plain bool, params db.ListDepositSlipsFilteredPageParams) ([]db.ListDepositSlipsFilteredPageRow, error) {
	if !plain {
		return r.q.WithTx(tx).ListDepositSlipsFilteredPage(ctx, params)
	}
	rows, err := r.q.WithTx(tx).ListDepositSlipsPage(ctx, db.ListDepositSlipsPageParams{
		TenantID: params.TenantID, HasCursor: params.HasCursor, CursorCreatedAt: params.CursorCreatedAt, CursorID: params.CursorID, RowLimit: params.RowLimit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]db.ListDepositSlipsFilteredPageRow, len(rows))
	for i, row := range rows {
		out[i] = db.ListDepositSlipsFilteredPageRow(row)
	}
	return out, nil
}

// Cheques returns the cheques of one slip with what a printed slip shows of each.
func (r *DepositSlipRepository) Cheques(ctx context.Context, tenantID tenancy.ID, slipID depositslip.ID) ([]query.DepositSlipChequeView, error) {
	tid, sid, err := parseSlipKey(tenantID, slipID)
	if err != nil {
		return nil, err
	}
	var out []query.DepositSlipChequeView
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListDepositSlipCheques(ctx, db.ListDepositSlipChequesParams{TenantID: pgconv.PgUUID(tid), SlipID: pgconv.PgUUID(sid)})
		if qerr != nil {
			return fmt.Errorf("deposit slip repo: cheques: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.DepositSlipChequeView{
				ChequeID: pgconv.UUIDFromPg(row.ChequeID).String(), Number: row.ChequeNumber, DraweeBank: row.DraweeBank, DrawerName: row.DrawerName,
				ChequeDate: pgconv.TimeFromPgDate(row.ChequeDate), State: row.State, AmountPaise: row.AmountPaise,
			})
		}
		return nil
	})
	return out, err
}
