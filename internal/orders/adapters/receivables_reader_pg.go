// receivables_reader_pg.go — the read side of the receivables projection (the list, one
// receivable, its reminder log) and the ledger a person writes to by hand (a due-date
// extension, a reminder). The projection itself is written by receivables_pg.go in the
// transaction of the invoice, payment or credit note that changes it.

package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// ReceivableStore is the pgx/sqlc-backed [query.ReceivableReader] and [command.ReceivableLedger].
// Tenant-scoped twice (TxScopeTenant semantics): every statement filters tenant_id and the
// transaction binds the tenant GUC so RLS holds. Reads and writes join the transaction on ctx.
type ReceivableStore struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceivableStore wires the store.
func NewReceivableStore(pool *pgxpool.Pool, tx *pg.Transactor) *ReceivableStore {
	return &ReceivableStore{tx: tx, q: db.New(pool)}
}

var (
	_ query.ReceivableReader      = (*ReceivableStore)(nil)
	_ command.ReceivableLedger    = (*ReceivableStore)(nil)
	_ command.ReceivableRefresher = (*ReceivableStore)(nil)
)

func parseTenantUUID(tenantID tenant.ID) (pgtype.UUID, error) {
	id, err := uuid.Parse(tenantID.String())
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("orders receivables: parse tenant id: %w", err)
	}
	return pgconv.PgUUID(id), nil
}

func parseUUID(what, s string) (pgtype.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("orders receivables: parse %s %q: %w", what, s, err)
	}
	return pgconv.PgUUID(id), nil
}

func datePtr(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgconv.PgDate(*t)
}

// receivablesPageParams binds a receivables list read: every filter field, the keyset cursor and the
// page size. An empty cursor binds the low sentinel (-infinity, the nil uuid), which every receivable
// follows, so the keyset is a plain row comparison the walk of the open-due index starts from.
func receivablesPageParams(tenantID tenant.ID, f query.ReceivableFilter, cursor pagination.Cursor, limit int) (db.ListReceivablesPageParams, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return db.ListReceivablesPageParams{}, err
	}
	lead := pgtype.UUID{}
	if f.CustomerLeadID != "" {
		if lead, err = parseUUID("customer lead id", f.CustomerLeadID); err != nil {
			return db.ListReceivablesPageParams{}, err
		}
	}
	leadIDs, err := pgconv.ParseUUIDs("orders receivables: scoped lead id", f.LeadIDs)
	if err != nil {
		return db.ListReceivablesPageParams{}, err
	}
	params := db.ListReceivablesPageParams{
		TenantID: tid, RestrictLeads: f.RestrictToLeads, LeadIds: leadIDs, CustomerLeadID: lead,
		DueFrom: datePtr(f.DueFrom), DueTo: datePtr(f.DueTo), MissingBillNumber: f.MissingBillNumber,
		CursorDueOn: pgconv.PgDateBeforeAll(), CursorID: pgconv.PgUUID(uuid.Nil),
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}
	if cursor.ID != "" {
		params.CursorDueOn = pgconv.PgDate(cursor.SortValue)
		if params.CursorID, err = parseUUID("cursor id", cursor.ID); err != nil {
			return db.ListReceivablesPageParams{}, err
		}
	}
	return params, nil
}

// ListOpen satisfies [query.ReceivableReader]. The statement carries its filters as catch-all arms, so
// it plans custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]).
func (s *ReceivableStore) ListOpen(ctx context.Context, tenantID tenant.ID, f query.ReceivableFilter, cursor pagination.Cursor, limit int) ([]query.ReceivableView, error) {
	params, err := receivablesPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.ReceivableView{}
	err = s.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := s.q.WithTx(tx).ListReceivablesPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("orders receivables: list: %w", qerr)
		}
		for _, r := range rows {
			out = append(out, query.ReceivableView{
				DocumentKind: r.DocumentKind, DocumentID: optionalID(r.DocumentID), InvoiceID: optionalID(r.InvoiceID),
				OrderID: optionalID(r.OrderID), OpeningReceivableID: optionalID(r.OpeningReceivableID),
				CustomerLeadID: pgconv.UUIDFromPg(r.CustomerLeadID).String(), InvoiceNumber: r.InvoiceNumber,
				IssuedAt: pgconv.TimeFromPg(r.IssuedAt), DueOn: pgconv.TimeFromPgDate(r.DueOn),
				BilledPaise: r.BilledPaise, ReceivedPaise: r.ReceivedPaise, CreditedPaise: r.CreditedPaise,
				WrittenOffPaise: r.WrittenOffPaise, ChargesPaise: r.ChargesPaise, OutstandingPaise: r.OutstandingPaise, InChequesPaise: r.InChequesPaise,
				CreditAppliedPaise: r.AppliedInPaise, AppliedOutPaise: r.AppliedOutPaise, CustomerCreditToApplyPaise: r.CustomerCreditToApplyPaise,
				LastRemindedAt: pgconv.TimePtrFromPg(r.LastRemindedAt),
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Get satisfies [query.ReceivableReader].
func (s *ReceivableStore) Get(ctx context.Context, tenantID tenant.ID, invoiceID string) (query.ReceivableView, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return query.ReceivableView{}, err
	}
	iid, err := parseUUID("invoice id", invoiceID)
	if err != nil {
		return query.ReceivableView{}, receivable.ErrNotFound // a malformed id names nothing
	}
	var out query.ReceivableView
	err = s.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		r, qerr := s.q.WithTx(tx).GetReceivable(ctx, db.GetReceivableParams{TenantID: tid, InvoiceID: iid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return receivable.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders receivables: get: %w", qerr)
		}
		invoiceID := pgconv.UUIDFromPg(r.InvoiceID).String()
		out = query.ReceivableView{
			DocumentKind: query.DocumentInvoice, DocumentID: invoiceID, InvoiceID: invoiceID, OrderID: pgconv.UUIDFromPg(r.OrderID).String(),
			CustomerLeadID: pgconv.UUIDFromPg(r.CustomerLeadID).String(), InvoiceNumber: r.InvoiceNumber,
			IssuedAt: pgconv.TimeFromPg(r.IssuedAt), DueOn: pgconv.TimeFromPgDate(r.DueOn),
			BilledPaise: r.BilledPaise, ReceivedPaise: r.ReceivedPaise, CreditedPaise: r.CreditedPaise,
			WrittenOffPaise: r.WrittenOffPaise, ChargesPaise: r.ChargesPaise, OutstandingPaise: r.OutstandingPaise, InChequesPaise: r.InChequesPaise,
			CreditAppliedPaise: r.AppliedInPaise, AppliedOutPaise: r.AppliedOutPaise, CustomerCreditToApplyPaise: r.CustomerCreditToApplyPaise,
			LastRemindedAt: pgconv.TimePtrFromPg(r.LastRemindedAt),
		}
		return nil
	})
	return out, err
}

// Reminders satisfies [query.ReceivableReader].
func (s *ReceivableStore) Reminders(ctx context.Context, tenantID tenant.ID, invoiceID string) ([]query.ReminderView, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	iid, err := parseUUID("invoice id", invoiceID)
	if err != nil {
		return nil, err
	}
	out := []query.ReminderView{}
	err = s.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := s.q.WithTx(tx).ListPaymentReminders(ctx, db.ListPaymentRemindersParams{TenantID: tid, InvoiceID: iid})
		if qerr != nil {
			return fmt.Errorf("orders receivables: reminders: %w", qerr)
		}
		for _, r := range rows {
			out = append(out, query.ReminderView{
				ID: pgconv.UUIDFromPg(r.ID).String(), InvoiceID: invoiceID, Channel: r.Channel, Note: r.Note,
				RemindedBy: pgconv.UUIDFromPg(r.CreatedByMembershipID).String(), RemindedAt: pgconv.TimeFromPg(r.RemindedAt),
			})
		}
		return nil
	})
	return out, err
}

// DueDateOf satisfies [command.ReceivableLedger]: it locks the receivable row.
func (s *ReceivableStore) DueDateOf(ctx context.Context, tenantID tenant.ID, invoiceID string) (issuedAt, dueOn time.Time, err error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	iid, err := parseUUID("invoice id", invoiceID)
	if err != nil {
		return time.Time{}, time.Time{}, receivable.ErrNotFound
	}
	err = s.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		r, qerr := s.q.WithTx(tx).LockReceivable(ctx, db.LockReceivableParams{TenantID: tid, InvoiceID: iid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return receivable.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders receivables: lock: %w", qerr)
		}
		issuedAt, dueOn = pgconv.TimeFromPg(r.IssuedAt), pgconv.TimeFromPgDate(r.DueOn)
		return nil
	})
	return issuedAt, dueOn, err
}

// ExtendDueDate satisfies [command.ReceivableLedger].
func (s *ReceivableStore) ExtendDueDate(ctx context.Context, c command.DueDateChange) error {
	ids, err := s.ids(c.TenantID, c.InvoiceID, c.ID, string(c.By))
	if err != nil {
		return err
	}
	return s.tx.JoinTxPgxTenant(ctx, c.TenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.SetReceivableDueOn(ctx, db.SetReceivableDueOnParams{DueOn: pgconv.PgDate(c.To), TenantID: ids.tenant, InvoiceID: ids.invoice}); err != nil {
			return fmt.Errorf("orders receivables: set due date: %w", err)
		}
		if err := q.InsertDueDateChange(ctx, db.InsertDueDateChangeParams{
			ID: ids.row, TenantID: ids.tenant, InvoiceID: ids.invoice, FromDueOn: pgconv.PgDate(c.From), ToDueOn: pgconv.PgDate(c.To),
			Reason: c.Reason, ChangedBy: ids.by, ChangedAt: pgconv.PgRequiredTimestamp(c.At),
		}); err != nil {
			return fmt.Errorf("orders receivables: record due date change: %w", err)
		}
		return nil
	})
}

// AddReminder satisfies [command.ReceivableLedger].
func (s *ReceivableStore) AddReminder(ctx context.Context, r command.ReminderEntry) error {
	ids, err := s.ids(r.TenantID, r.InvoiceID, r.ID, string(r.By))
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		n, err := q.TouchReceivableReminded(ctx, db.TouchReceivableRemindedParams{RemindedAt: pgconv.PgRequiredTimestamp(r.At), TenantID: ids.tenant, InvoiceID: ids.invoice})
		if err != nil {
			return fmt.Errorf("orders receivables: stamp reminder: %w", err)
		}
		if n == 0 {
			return receivable.ErrNotFound
		}
		if err := q.InsertPaymentReminder(ctx, db.InsertPaymentReminderParams{
			ID: ids.row, TenantID: ids.tenant, InvoiceID: ids.invoice, Channel: string(r.Channel), Note: r.Note,
			RemindedBy: ids.by, RemindedAt: pgconv.PgRequiredTimestamp(r.At),
		}); err != nil {
			return fmt.Errorf("orders receivables: log reminder: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return s.tx.WithinTxPgxTenant(ctx, r.TenantID.String(), run)
}

type receivableIDs struct{ tenant, invoice, row, by pgtype.UUID }

func (s *ReceivableStore) ids(tenantID tenant.ID, invoiceID, rowID, by string) (receivableIDs, error) {
	var out receivableIDs
	var err error
	if out.tenant, err = parseTenantUUID(tenantID); err != nil {
		return out, err
	}
	if out.invoice, err = parseUUID("invoice id", invoiceID); err != nil {
		return out, receivable.ErrNotFound
	}
	if out.row, err = parseUUID("row id", rowID); err != nil {
		return out, err
	}
	out.by, err = parseUUID("membership id", by)
	return out, err
}

// OpeningFigures satisfies [query.OpeningFiguresReader]: the opening's receivable row (a primary-key
// probe): its stored outstanding and the credit applied to it. No row (or a malformed id) is
// [openingreceivable.ErrNotFound].
func (s *ReceivableStore) OpeningFigures(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) (query.OpeningFigures, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return query.OpeningFigures{}, err
	}
	oid, err := uuid.Parse(id.String())
	if err != nil {
		return query.OpeningFigures{}, openingreceivable.ErrNotFound
	}
	var out query.OpeningFigures
	err = s.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		r, qerr := s.q.WithTx(tx).OpeningReceivableBalance(ctx, db.OpeningReceivableBalanceParams{TenantID: tid, OpeningReceivableID: pgconv.PgUUID(oid)})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return openingreceivable.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders receivables: opening figures: %w", qerr)
		}
		out = query.OpeningFigures{ReceivedPaise: r.ReceivedPaise, OutstandingPaise: r.OutstandingPaise, CreditAppliedPaise: r.AppliedInPaise,
			AppliedOutPaise: r.AppliedOutPaise}
		return nil
	})
	return out, err
}
