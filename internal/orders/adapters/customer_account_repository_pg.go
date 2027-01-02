// customer_account_repository_pg.go — customer accounts and the credit exposure read
// (migration 20261130040003). An account is stored only once a person sets something; until then
// every read answers the all-defaults [customeraccount.NewAccount].

package adapters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// CustomerAccountRepository is the pgx/sqlc-backed [customeraccount.Repository] and
// [customeraccount.ExposureReader]. Every method joins the transaction on ctx.
type CustomerAccountRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewCustomerAccountRepository wires the repository.
func NewCustomerAccountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *CustomerAccountRepository {
	return &CustomerAccountRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var (
	_ customeraccount.Repository     = (*CustomerAccountRepository)(nil)
	_ customeraccount.ExposureReader = (*CustomerAccountRepository)(nil)
	_ query.CustomerAccountLister    = (*CustomerAccountRepository)(nil)
	_ command.MoneyLocker            = (*CustomerAccountRepository)(nil)
)

// runInTx joins the transaction on ctx (a second pooled connection taken while the caller holds one
// deadlocks the pool), else runs fn in a fresh tenant-scoped one (TxScopeTenant semantics).
func (r *CustomerAccountRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

func parseAccountKey(tenantID tenancy.ID, leadID string) (uuid.UUID, uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("customer account: parse tenant id: %w", err)
	}
	lid, err := uuid.Parse(leadID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("customer account: parse lead id: %w", err)
	}
	return tid, lid, nil
}

// load reads the stored account, [customeraccount.ErrNotFound] when none is stored.
func (r *CustomerAccountRepository) load(ctx context.Context, q *db.Queries, tenantID tenancy.ID, tid, lid uuid.UUID) (*customeraccount.Account, error) {
	row, err := q.GetCustomerAccount(ctx, db.GetCustomerAccountParams{TenantID: pgconv.PgUUID(tid), CustomerLeadID: pgconv.PgUUID(lid)})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, customeraccount.ErrNotFound
		}
		return nil, fmt.Errorf("customer account: get: %w", err)
	}
	var limit *int64
	if row.LimitPaise != nil {
		v := *row.LimitPaise
		limit = &v
	}
	return customeraccount.UnmarshalFromDB(customeraccount.Snapshot{
		TenantID: tenantID, LeadID: lid.String(), TermsDays: termsFromPg(row.TermsDays), LimitPaise: limit,
		Hold: customeraccount.Hold(row.Hold), HoldReason: row.HoldReason, PriceTier: row.PriceTier, Version: row.Version,
		UpdatedBy: memberid.ID(optionalID(row.UpdatedByMembershipID)), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

// loadOrDefault is the stored account, or the all-defaults one when none is stored.
func (r *CustomerAccountRepository) loadOrDefault(ctx context.Context, q *db.Queries, tenantID tenancy.ID, tid, lid uuid.UUID) (*customeraccount.Account, error) {
	a, err := r.load(ctx, q, tenantID, tid, lid)
	if errors.Is(err, customeraccount.ErrNotFound) {
		return customeraccount.NewAccount(tenantID, lid.String())
	}
	return a, err
}

// GetByID returns the stored account or the all-defaults one.
func (r *CustomerAccountRepository) GetByID(ctx context.Context, tenantID tenancy.ID, leadID string) (*customeraccount.Account, error) {
	tid, lid, err := parseAccountKey(tenantID, leadID)
	if err != nil {
		return nil, err
	}
	var out *customeraccount.Account
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		a, lerr := r.loadOrDefault(ctx, r.q.WithTx(tx), tenantID, tid, lid)
		out = a
		return lerr
	})
	return out, err
}

// UpdateByID takes the customer's money lock, loads the account, runs fn and stores it with its history.
func (r *CustomerAccountRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, leadID string, expectedVersion int64, fn func(*customeraccount.Account) (bool, error)) error {
	tid, lid, err := parseAccountKey(tenantID, leadID)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := lockCustomerMoney(ctx, tx, tid, lid); err != nil {
			return err
		}
		a, err := r.loadOrDefault(ctx, q, tenantID, tid, lid)
		if err != nil {
			return err
		}
		if expectedVersion >= 0 && a.Version() != expectedVersion {
			return customeraccount.ErrVersionConflict
		}
		persist, err := fn(a)
		if err != nil || !persist {
			return err
		}
		changes := a.PullChanges()
		for _, ch := range changes {
			if err := r.store(ctx, q, tid, lid, ch); err != nil {
				return err
			}
		}
		if len(changes) == 0 {
			return nil // nothing was stored, so nothing was registered
		}
		return registerAccounts(ctx, tx, a.PullEvents(), a.UpdatedAt())
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.runInTx(ctx, tenantID, run)
}

func (r *CustomerAccountRepository) store(ctx context.Context, q *db.Queries, tid, lid uuid.UUID, ch customeraccount.Change) error {
	by, err := uuid.Parse(ch.By.String())
	if err != nil {
		return fmt.Errorf("customer account: parse actor: %w", err)
	}
	var terms *int32
	if ch.TermsDays != nil {
		v := int32(*ch.TermsDays) //nolint:gosec // 0..365, checked by the aggregate
		terms = &v
	}
	if err := q.UpsertCustomerAccount(ctx, db.UpsertCustomerAccountParams{
		TenantID: pgconv.PgUUID(tid), CustomerLeadID: pgconv.PgUUID(lid), TermsDays: terms, LimitPaise: ch.LimitPaise,
		Hold: string(ch.Hold), HoldReason: ch.HoldReason, Version: ch.Version, UpdatedBy: pgconv.PgUUID(by),
		UpdatedAt: pgconv.PgRequiredTimestamp(ch.At), PriceTier: ch.PriceTier,
	}); err != nil {
		return fmt.Errorf("customer account: upsert: %w", err)
	}
	if err := q.InsertCustomerAccountHistory(ctx, db.InsertCustomerAccountHistoryParams{
		ID: pgconv.PgUUID(uuid.New()), TenantID: pgconv.PgUUID(tid), CustomerLeadID: pgconv.PgUUID(lid), Version: ch.Version,
		TermsDays: terms, LimitPaise: ch.LimitPaise, Hold: string(ch.Hold), HoldReason: ch.HoldReason, Reason: ch.Reason,
		ChangedBy: pgconv.PgUUID(by), ChangedAt: pgconv.PgRequiredTimestamp(ch.At), PriceTier: ch.PriceTier,
	}); err != nil {
		return fmt.Errorf("customer account: history: %w", err)
	}
	return nil
}

// AddMany stores a workbook import chunk's accounts ([customeraccount.NewImported]) and their history
// rows: one multi-row INSERT ... SELECT FROM unnest per table (ADR 0080), joining the chunk's
// transaction when ctx carries one, else its own tenant-scoped one, then the one batched
// customer_accounts_registered event of the chunk's accounts, in the same transaction. A key (or a
// customer) that already has an account, met on the write, is [customeraccount.ErrSourceKeyTaken] or
// [customeraccount.ErrAccountExists] by the constraint that refused it: an import only creates accounts
// for customers that have none.
func (r *CustomerAccountRepository) AddMany(ctx context.Context, tenantID tenancy.ID, accounts []*customeraccount.Account) error {
	if len(accounts) == 0 {
		return nil
	}
	rows, history, at, registered, err := importedAccountParams(tenantID, accounts)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if err := q.InsertImportedCustomerAccounts(ctx, rows); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pg.SQLStateUniqueViolation {
				if pgErr.ConstraintName == sourceKeyIndex {
					return fmt.Errorf("customer accounts: insert imported: %w: %w", customeraccount.ErrSourceKeyTaken, err)
				}
				return fmt.Errorf("customer accounts: insert imported: %w: %w", customeraccount.ErrAccountExists, err)
			}
			return fmt.Errorf("customer accounts: insert imported: %w", err)
		}
		if err := q.InsertImportedCustomerAccountHistory(ctx, history); err != nil {
			return fmt.Errorf("customer accounts: insert imported history: %w", err)
		}
		return registerAccounts(ctx, tx, registered, at)
	})
}

// sourceKeyIndex is the unique index on (tenant, source_key); a unique violation of any other
// constraint of the table is the primary key, a customer that has an account.
const sourceKeyIndex = "uq_orders_customer_accounts_source_key"

// ListLeadIDsWithAccount satisfies [customeraccount.Repository].
func (r *CustomerAccountRepository) ListLeadIDsWithAccount(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(leadIDs))
	if len(leadIDs) == 0 {
		return out, nil
	}
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	leads, err := pgconv.ParseUUIDs("customer lead id", leadIDs)
	if err != nil {
		return nil, err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCustomerAccountLeadIDs(ctx, db.ListCustomerAccountLeadIDsParams{TenantID: tid, CustomerLeadIds: leads})
		if qerr != nil {
			return fmt.Errorf("customer accounts: list leads with an account: %w", qerr)
		}
		for _, id := range rows {
			out[pgconv.UUIDFromPg(id).String()] = true
		}
		return nil
	})
	return out, err
}

// registerAccounts writes the one batched event of the accounts' Registered facts in tx; none, none.
func registerAccounts(ctx context.Context, tx pgx.Tx, rs []customeraccount.Registered, at time.Time) error {
	if len(rs) == 0 {
		return nil
	}
	evt, err := integrationevents.CustomerAccountsRegistered(rs, at)
	if err != nil {
		return fmt.Errorf("customer accounts: registered event: %w", err)
	}
	return writeOutboxEvents(ctx, tx, evt.TenantID(), []integrationevents.Event{evt})
}

// noValue is how a missing term or limit travels in the import arrays (the statement stores NULL).
const noValue = -1

// importedAccountParams is the column arrays of [CustomerAccountRepository.AddMany], one element per
// account, from each account's one history change (the import's), and the accounts' Registered facts.
func importedAccountParams(tenantID tenancy.ID, accounts []*customeraccount.Account) (db.InsertImportedCustomerAccountsParams, db.InsertImportedCustomerAccountHistoryParams, time.Time, []customeraccount.Registered, error) {
	var none db.InsertImportedCustomerAccountsParams
	var noneHistory db.InsertImportedCustomerAccountHistoryParams
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return none, noneHistory, time.Time{}, nil, err
	}
	n := len(accounts)
	rows := db.InsertImportedCustomerAccountsParams{TenantID: tid, CustomerLeadIds: make([]pgtype.UUID, n), TermsDays: make([]int32, n),
		LimitPaise: make([]int64, n), CreatedBy: make([]pgtype.UUID, n), OperatorPersonIds: make([]pgtype.UUID, n), UpdatedAts: make([]pgtype.Timestamptz, n),
		ImportIds: make([]pgtype.UUID, n), SourceKeys: make([]string, n)}
	history := db.InsertImportedCustomerAccountHistoryParams{TenantID: tid, Reason: customeraccount.ImportedReason, Ids: make([]pgtype.UUID, n)}
	var (
		registered []customeraccount.Registered
		at         time.Time
	)
	for i, a := range accounts {
		changes := a.PullChanges()
		if a.TenantID() != tenantID || len(changes) != 1 || changes[0].Reason != customeraccount.ImportedReason || a.Origin().SourceKey == "" {
			return none, noneHistory, time.Time{}, nil,
				fmt.Errorf("customer accounts: insert imported: account of lead %s is not a new import of %s", a.LeadID(), tenantID)
		}
		ch := changes[0]
		if rows.CustomerLeadIds[i], err = pgconv.ParseUUID("customer lead id", a.LeadID()); err != nil {
			return none, noneHistory, time.Time{}, nil, err
		}
		if rows.CreatedBy[i], err = optionalUUID("created by", ch.By.String()); err != nil {
			return none, noneHistory, time.Time{}, nil, err
		}
		rows.TermsDays[i], rows.LimitPaise[i] = noValue, noValue
		if ch.TermsDays != nil {
			rows.TermsDays[i] = int32(*ch.TermsDays) //nolint:gosec // 0..365, checked by the aggregate
		}
		if ch.LimitPaise != nil {
			rows.LimitPaise[i] = *ch.LimitPaise
		}
		rows.OperatorPersonIds[i] = pgconv.PgUUIDOrNull(ch.Operator)
		rows.UpdatedAts[i] = pgconv.PgRequiredTimestamp(ch.At)
		rows.ImportIds[i], rows.SourceKeys[i] = pgconv.PgUUID(a.Origin().ImportID), a.Origin().SourceKey
		history.Ids[i] = pgconv.PgUUID(uuid.New())
		registered = append(registered, a.PullEvents()...)
		at = ch.At
	}
	history.CustomerLeadIds, history.TermsDays, history.LimitPaise = rows.CustomerLeadIds, rows.TermsDays, rows.LimitPaise
	history.CreatedBy, history.OperatorPersonIds, history.ChangedAts = rows.CreatedBy, rows.OperatorPersonIds, rows.UpdatedAts
	return rows, history, at, registered, nil
}

// ListIDsBySourceKeys answers, among keys, the accounts that carry one as their source key: the
// customer lead (the account's id) and the import that landed it. One statement, joining the
// transaction on ctx when there is one.
func (r *CustomerAccountRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]bulkimport.Known, error) {
	out := make(map[string]bulkimport.Known, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCustomerAccountsBySourceKeys(ctx, db.ListCustomerAccountsBySourceKeysParams{TenantID: tid, SourceKeys: keys})
		if qerr != nil {
			return fmt.Errorf("customer accounts: list by source keys: %w", qerr)
		}
		for _, row := range rows {
			out[row.SourceKey] = bulkimport.Known{RecordID: pgconv.UUIDFromPg(row.CustomerLeadID).String(), ImportID: pgconv.UUIDFromPg(row.ImportID)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// lockCustomerMoney takes the customer's money lock in tx and records it for the transaction ([moneyLocksOf]), so the
// receivable refreshes of the same transaction know it is held without asking Postgres.
func lockCustomerMoney(ctx context.Context, tx pgx.Tx, tid, lid uuid.UUID) error {
	if err := db.New(tx).LockCustomerAccount(ctx, db.LockCustomerAccountParams{TenantID: tid.String(), CustomerLeadID: lid.String()}); err != nil {
		return fmt.Errorf("customer account: lock: %w", err)
	}
	moneyLocksOf(tx).record(tenancy.ID(tid.String()), lid.String())
	return nil
}

// LockMoney satisfies [command.MoneyLocker] and [customeraccount.ExposureReader]: the customer's money lock (P) for the
// rest of the transaction on ctx ([ErrNoTx] outside one); a confirm takes it to read the exposure and record its order
// without another writer of the customer's money slipping in between.
func (r *CustomerAccountRepository) LockMoney(ctx context.Context, tenantID tenancy.ID, leadID string) error {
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

// LockMoneyOfMany satisfies [command.MoneyLocker]: the money lock of each customer named, distinct, in ascending lead id
// (the canonical text of the id), so two writers over the same customers queue instead of deadlocking.
func (r *CustomerAccountRepository) LockMoneyOfMany(ctx context.Context, tenantID tenancy.ID, leadIDs []string) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	keys := make([]uuid.UUID, 0, len(leadIDs))
	var tid uuid.UUID
	for _, lead := range leadIDs {
		t, lid, err := parseAccountKey(tenantID, lead)
		if err != nil {
			return err
		}
		tid = t
		keys = append(keys, lid)
	}
	slices.SortFunc(keys, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, lid := range slices.Compact(keys) {
		if err := lockCustomerMoney(ctx, tx, tid, lid); err != nil {
			return err
		}
	}
	return nil
}

// customersFirstDue is the sort key before every real one: the first page of the customers list.
var customersFirstDue = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)

// ListAccounts satisfies [query.CustomerAccountLister]: the customers who owe something or have an
// account, oldest open due date first (or most outstanding, f.ByOutstanding), in one statement.
func (r *CustomerAccountRepository) ListAccounts(ctx context.Context, tenantID tenancy.ID, f query.CustomerAccountFilter, cursor pagination.Cursor, limit int) ([]query.CustomerAccountRow, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	leadIDs, err := pgconv.ParseUUIDs("customer accounts: scoped lead id", f.LeadIDs)
	if err != nil {
		return nil, err
	}
	params := db.ListCustomerAccountsPageParams{
		TenantID: tid, RestrictLeads: f.RestrictToLeads, LeadIds: leadIDs, OverdueBefore: pgconv.PgDate(f.OverdueBefore),
		CursorDueOn: pgconv.PgDate(customersFirstDue), CursorID: pgconv.PgUUID(uuid.Nil),
		ByOutstanding: f.ByOutstanding, CursorPaise: math.MaxInt64,
		RowLimit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
	}
	if f.Hold != "" {
		params.Hold = &f.Hold
	}
	if f.HasOverdue {
		params.HasOverdue = &f.HasOverdue
	}
	if f.OverLimit {
		params.OverLimit, params.DefaultLimitPaise = &f.OverLimit, &f.DefaultLimitPaise
	}
	if cursor.ID != "" {
		if f.ByOutstanding {
			params.CursorPaise = *cursor.Num // DecodeFor refuses an outstanding cursor without it
		} else {
			params.CursorDueOn = pgconv.PgDate(cursor.SortValue)
		}
		if params.CursorID, err = parseUUID("cursor id", cursor.ID); err != nil {
			return nil, err
		}
	}
	out := []query.CustomerAccountRow{}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCustomerAccountsPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("customer accounts: list: %w", qerr)
		}
		for _, x := range rows {
			row := query.CustomerAccountRow{
				CustomerLeadID: pgconv.UUIDFromPg(x.CustomerLeadID).String(), OutstandingPaise: x.OutstandingPaise, CreditToApplyPaise: x.CreditToApplyPaise,
				OverduePaise: x.OverduePaise,
				TermsDays:    termsFromPg(x.TermsDays), LimitPaise: x.LimitPaise, Hold: x.Hold, HoldReason: x.HoldReason, Version: x.Version,
				SortDueOn: pgconv.TimeFromPgDate(x.SortDueOn),
			}
			if x.OldestDueOn.Valid {
				d := pgconv.TimeFromPgDate(x.OldestDueOn)
				row.OldestDueOn = &d
			}
			out = append(out, row)
		}
		return nil
	})
	return out, err
}

// Exposure reads what the customer owes or will owe and the credit to apply, in one statement (CustomerExposure).
func (r *CustomerAccountRepository) Exposure(ctx context.Context, tenantID tenancy.ID, leadID string, overdueBefore time.Time) (customeraccount.Exposure, error) {
	tid, lid, err := parseAccountKey(tenantID, leadID)
	if err != nil {
		return customeraccount.Exposure{}, err
	}
	var out customeraccount.Exposure
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).CustomerExposure(ctx, db.CustomerExposureParams{TenantID: pgconv.PgUUID(tid), CustomerLeadID: pgconv.PgUUID(lid), OverdueBefore: pgconv.PgDate(overdueBefore)})
		if qerr != nil {
			return fmt.Errorf("customer account: exposure: %w", qerr)
		}
		out = customeraccount.Exposure{ReceivablePaise: row.ReceivablePaise, UnbilledPaise: row.UnbilledPaise, CreditToApplyPaise: row.CreditToApplyPaise,
			OverduePaise: row.OverduePaise}
		if row.OldestDueOn.Valid {
			d := pgconv.TimeFromPgDate(row.OldestDueOn)
			out.OldestDueOn = &d
		}
		return nil
	})
	return out, err
}

// ListTermsDays answers, among leadIDs, the accounts that set their own credit terms, with those terms:
// one statement, joining the transaction on ctx when there is one.
func (r *CustomerAccountRepository) ListTermsDays(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]int, error) {
	out := make(map[string]int, len(leadIDs))
	if len(leadIDs) == 0 {
		return out, nil
	}
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	leads, err := pgconv.ParseUUIDs("customer lead id", leadIDs)
	if err != nil {
		return nil, err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListCustomerAccountTerms(ctx, db.ListCustomerAccountTermsParams{TenantID: tid, CustomerLeadIds: leads})
		if qerr != nil {
			return fmt.Errorf("customer accounts: list terms: %w", qerr)
		}
		for _, row := range rows {
			out[pgconv.UUIDFromPg(row.CustomerLeadID).String()] = int(row.TermsDays)
		}
		return nil
	})
	return out, err
}
