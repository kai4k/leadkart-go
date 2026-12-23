package adapters

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// InboxRepository is the Import inbox over imports.inbox_rows (ADR 0081). Every method joins the
// tenant transaction on ctx (a chunk's), else opens a tenant transaction of its own; row-level
// security and an explicit tenant predicate both confine it to the company. Writes are one statement
// per call, whatever the number of rows (INSERT / UPDATE ... FROM unnest).
type InboxRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewInboxRepository wires the repository.
func NewInboxRepository(pool *pgxpool.Pool, tx *pg.Transactor) *InboxRepository {
	return &InboxRepository{tx: tx, q: db.New(pool)}
}

var _ inbox.Repository = (*InboxRepository)(nil)

// runInTx runs fn in the caller's tenant transaction, or a new one (a join, ADR 0047).
func (r *InboxRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, q *db.Queries) error) error {
	return r.runInTxOf(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx))
	})
}

// runInTxOf is runInTx handing fn the transaction itself, for a step that needs its own savepoint.
func (r *InboxRepository) runInTxOf(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// AddMany satisfies [inbox.Repository]: one INSERT ... SELECT FROM unnest ... ON CONFLICT DO NOTHING on
// the open-twin unique index, for every row, all of one company. The ids it returns are the rows
// written, counted. The rows are written in (kind, source key, fingerprint) order, the open-twin
// index's, so two inserts of the same rows lock its entries in one order: the second waits for the
// first instead of deadlocking (40P01).
func (r *InboxRepository) AddMany(ctx context.Context, rows ...*inbox.Row) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	tenantID := rows[0].TenantID()
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	snaps := make([]inbox.RowSnapshot, len(rows))
	for i, row := range rows {
		snaps[i] = row.Snapshot()
	}
	slices.SortFunc(snaps, func(a, b inbox.RowSnapshot) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.SourceKey, b.SourceKey),
			bytes.Compare(a.Fingerprint, b.Fingerprint))
	})
	p := db.InsertInboxRowsParams{TenantID: tid}
	for _, s := range snaps {
		if s.TenantID != tenantID {
			return 0, errors.New("inbox: add: rows of two companies in one call")
		}
		id, err := pgconv.ParseUUID("row id", s.ID.String())
		if err != nil {
			return 0, err
		}
		imp, err := pgconv.ParseUUID("import id", s.ImportID)
		if err != nil {
			return 0, err
		}
		reasons, err := reasonsJSON(s.Reasons)
		if err != nil {
			return 0, fmt.Errorf("inbox: add: %w", err)
		}
		member, operator, err := actorColumns(s.CreatedBy)
		if err != nil {
			return 0, err
		}
		var record pgtype.UUID
		if s.RecordID != "" {
			if record, err = pgconv.ParseUUID("record id", s.RecordID); err != nil {
				return 0, err
			}
		}
		wk, wkey := waiting(s.WaitingFor)
		p.Ids = append(p.Ids, id)
		p.ImportIds = append(p.ImportIds, imp)
		p.Kinds = append(p.Kinds, string(s.Kind))
		p.SourceKeys = append(p.SourceKeys, s.SourceKey)
		p.Fingerprints = append(p.Fingerprints, s.Fingerprint)
		p.Payloads = append(p.Payloads, string(s.Payload))
		p.Reasons = append(p.Reasons, string(reasons))
		p.WaitingForKinds = append(p.WaitingForKinds, wk)
		p.WaitingForKeys = append(p.WaitingForKeys, wkey)
		p.Statuses = append(p.Statuses, string(s.Status))
		p.RecordIds = append(p.RecordIds, record)
		p.ResolvedStates = append(p.ResolvedStates, string(s.ResolvedState))
		p.MembershipIds = append(p.MembershipIds, member)
		p.OperatorPersonIds = append(p.OperatorPersonIds, operator)
		p.CreatedAts = append(p.CreatedAts, pgconv.PgRequiredTimestamp(s.CreatedAt))
	}
	var written []pgtype.UUID
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		var qerr error
		written, qerr = q.InsertInboxRows(ctx, p)
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("inbox: add: %w", err)
	}
	return len(written), nil
}

// ListOpenTwins satisfies [inbox.Repository].
func (r *InboxRepository) ListOpenTwins(ctx context.Context, tenantID tenancy.ID, rows []*inbox.Row) ([]*inbox.Row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	p := db.ListOpenInboxTwinsParams{TenantID: tid}
	for _, row := range rows {
		p.Kinds = append(p.Kinds, row.Kind())
		p.SourceKeys = append(p.SourceKeys, row.SourceKey())
		p.Fingerprints = append(p.Fingerprints, row.Fingerprint())
	}
	return r.list(ctx, tenantID, "inbox: list twins", func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error) {
		return q.ListOpenInboxTwins(ctx, p)
	})
}

// GetByID satisfies [inbox.Repository].
func (r *InboxRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id inbox.ID) (*inbox.Row, error) {
	tid, rid, err := rowKeys(tenantID, id)
	if err != nil {
		return nil, err
	}
	var out *inbox.Row
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		row, qerr := q.GetInboxRow(ctx, db.GetInboxRowParams{TenantID: tid, ID: rid})
		if qerr != nil {
			return qerr
		}
		out, qerr = rowFromDB(row)
		return qerr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, inbox.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("inbox: get: %w", err)
	}
	return out, nil
}

// UpdateByID satisfies [inbox.Repository]: the row is locked FOR UPDATE for fn, and its change is
// written under a savepoint: when the open-twin index refuses it, the savepoint rolls back (the
// caller's transaction stays usable) and the answer names the open twin (an [*inbox.OpenTwinError]).
func (r *InboxRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id inbox.ID, fn func(*inbox.Row) (bool, error)) error {
	tid, rid, err := rowKeys(tenantID, id)
	if err != nil {
		return err
	}
	err = r.runInTxOf(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetInboxRowForUpdate(ctx, db.GetInboxRowForUpdateParams{TenantID: tid, ID: rid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return inbox.ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		return r.applyNamingTwin(ctx, tx, tid, row, fn)
	})
	switch {
	case errors.Is(err, inbox.ErrNotFound):
		return inbox.ErrNotFound
	case errors.Is(err, inbox.ErrOpenTwin):
		return fmt.Errorf("inbox: update: %w", err)
	case isOpenTwin(err):
		return fmt.Errorf("inbox: update: %w: %w", inbox.ErrOpenTwin, err)
	case err != nil:
		return fmt.Errorf("inbox: update: %w", err)
	}
	return nil
}

// applyNamingTwin is apply for one locked row under a savepoint; an open-twin refusal answers the twin.
func (r *InboxRepository) applyNamingTwin(ctx context.Context, tx pgx.Tx, tid pgtype.UUID, row db.ImportsInboxRow, fn func(*inbox.Row) (bool, error)) error {
	var changed *inbox.Row
	keep := func(rw *inbox.Row) (bool, error) {
		store, err := fn(rw)
		if store {
			changed = rw
		}
		return store, err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("savepoint: %w", err)
	}
	defer sp.Rollback(ctx) //nolint:errcheck // a no-op once the savepoint is released or rolled back
	err = r.apply(ctx, r.q.WithTx(sp), tid, []db.ImportsInboxRow{row}, keep)
	if err == nil {
		if err := sp.Commit(ctx); err != nil {
			return fmt.Errorf("release savepoint: %w", err)
		}
		return nil
	}
	if !isOpenTwin(err) || changed == nil {
		return err
	}
	if rerr := sp.Rollback(ctx); rerr != nil {
		return errors.Join(err, rerr)
	}
	s := changed.Snapshot()
	twin, terr := r.q.WithTx(tx).GetOpenInboxTwin(ctx, db.GetOpenInboxTwinParams{TenantID: tid, Kind: s.Kind, SourceKey: s.SourceKey, Fingerprint: s.Fingerprint})
	if terr != nil {
		return errors.Join(err, terr) // the twin moved on meanwhile: still the open-twin refusal
	}
	return &inbox.OpenTwinError{TwinID: inbox.ID(pgconv.UUIDFromPg(twin).String())}
}

// UpdateByIDs satisfies [inbox.Repository]: the rows are locked in id order, and the ones fn changes
// are written in one statement.
func (r *InboxRepository) UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []inbox.ID, fn func(*inbox.Row) (bool, error)) error {
	if len(ids) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	raw := make([]string, len(ids))
	for i, id := range ids {
		raw[i] = id.String()
	}
	rids, err := pgconv.ParseUUIDs("row id", raw)
	if err != nil {
		return err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, qerr := q.LockInboxRowsByIDs(ctx, db.LockInboxRowsByIDsParams{TenantID: tid, Ids: rids})
		if qerr != nil {
			return qerr
		}
		return r.apply(ctx, q, tid, rows, fn)
	})
	if err != nil {
		return fmt.Errorf("inbox: update rows: %w", err)
	}
	return nil
}

// UpdateOpenByKeys satisfies [inbox.Repository]: the open rows are locked in id order, and the ones
// fn changes are written in one statement.
func (r *InboxRepository) UpdateOpenByKeys(ctx context.Context, tenantID tenancy.ID, kind string, keys []string, fn func(*inbox.Row) (bool, error)) error {
	if len(keys) == 0 {
		return nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, qerr := q.LockOpenInboxRowsByKeys(ctx, db.LockOpenInboxRowsByKeysParams{TenantID: tid, Kind: kind, SourceKeys: keys})
		if qerr != nil {
			return qerr
		}
		return r.apply(ctx, q, tid, rows, fn)
	})
	if err != nil {
		return fmt.Errorf("inbox: update open rows: %w", err)
	}
	return nil
}

// apply runs fn on each locked row and writes the changed ones, one statement.
func (r *InboxRepository) apply(ctx context.Context, q *db.Queries, tid pgtype.UUID, rows []db.ImportsInboxRow, fn func(*inbox.Row) (bool, error)) error {
	p := db.UpdateInboxRowsParams{TenantID: tid}
	for _, stored := range rows {
		row, err := rowFromDB(stored)
		if err != nil {
			return err
		}
		store, err := fn(row)
		if err != nil {
			return err
		}
		if store {
			if err := appendUpdate(&p, row.Snapshot()); err != nil {
				return err
			}
		}
	}
	if len(p.Ids) == 0 {
		return nil
	}
	n, err := q.UpdateInboxRows(ctx, p)
	if err == nil && n != int64(len(p.Ids)) {
		err = fmt.Errorf("updated %d of %d rows", n, len(p.Ids))
	}
	return err
}

func appendUpdate(p *db.UpdateInboxRowsParams, s inbox.RowSnapshot) error {
	id, err := pgconv.ParseUUID("row id", s.ID.String())
	if err != nil {
		return err
	}
	last, err := pgconv.ParseUUID("last import id", s.LastImportID)
	if err != nil {
		return err
	}
	var record pgtype.UUID
	if s.RecordID != "" {
		if record, err = pgconv.ParseUUID("record id", s.RecordID); err != nil {
			return err
		}
	}
	reasons, err := reasonsJSON(s.Reasons)
	if err != nil {
		return err
	}
	member, operator, err := actorColumns(s.DismissedBy)
	if err != nil {
		return err
	}
	editor, editorOperator, err := actorColumns(s.EditedBy)
	if err != nil {
		return err
	}
	wk, wkey := waiting(s.WaitingFor)
	p.Ids = append(p.Ids, id)
	p.LastImportIds = append(p.LastImportIds, last)
	p.SourceKeys = append(p.SourceKeys, s.SourceKey)
	p.Fingerprints = append(p.Fingerprints, s.Fingerprint)
	p.Payloads = append(p.Payloads, string(s.Payload))
	p.Reasons = append(p.Reasons, string(reasons))
	p.WaitingForKinds = append(p.WaitingForKinds, wk)
	p.WaitingForKeys = append(p.WaitingForKeys, wkey)
	p.Statuses = append(p.Statuses, string(s.Status))
	p.RecordIds = append(p.RecordIds, record)
	p.ResolvedStates = append(p.ResolvedStates, string(s.ResolvedState))
	p.DismissReasons = append(p.DismissReasons, s.DismissReason)
	p.DismissedByMembershipIds = append(p.DismissedByMembershipIds, member)
	p.DismissedByOperatorPersonIds = append(p.DismissedByOperatorPersonIds, operator)
	p.EditedByMembershipIds = append(p.EditedByMembershipIds, editor)
	p.EditedByOperatorPersonIds = append(p.EditedByOperatorPersonIds, editorOperator)
	p.EditedAts = append(p.EditedAts, pgconv.PgTimestamp(s.EditedAt))
	p.UpdatedAts = append(p.UpdatedAts, pgconv.PgRequiredTimestamp(s.UpdatedAt))
	return nil
}

// ListOpenByKeys satisfies [inbox.Repository].
func (r *InboxRepository) ListOpenByKeys(ctx context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*inbox.Row, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	return r.list(ctx, tenantID, "inbox: list open rows", func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error) {
		return q.ListOpenInboxRowsByKeys(ctx, db.ListOpenInboxRowsByKeysParams{TenantID: tid, Kind: kind, SourceKeys: keys})
	})
}

// ListOpenWaitingOn satisfies [inbox.Repository].
func (r *InboxRepository) ListOpenWaitingOn(ctx context.Context, tenantID tenancy.ID, kind string, keys []string) ([]*inbox.Row, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	return r.list(ctx, tenantID, "inbox: list waiting rows", func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error) {
		return q.ListOpenInboxRowsWaitingOn(ctx, db.ListOpenInboxRowsWaitingOnParams{TenantID: tid, WaitingForKind: kind, WaitingForKeys: keys})
	})
}

// ListWaitingOn satisfies [inbox.Repository].
func (r *InboxRepository) ListWaitingOn(ctx context.Context, tenantID tenancy.ID, parent inbox.Ref, kinds []string, limit int) ([]*inbox.Row, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("inbox: list children: limit %d out of range", limit)
	}
	kind, key := parent.Kind, parent.SourceKey
	return r.list(ctx, tenantID, "inbox: list children", func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error) {
		return q.ListInboxRowsWaitingOn(ctx, db.ListInboxRowsWaitingOnParams{TenantID: tid, WaitingForKind: &kind, WaitingForKey: &key,
			Kinds: nonNil(kinds), RowLimit: int32(limit)}) //nolint:gosec // G115: bounded by the check above.
	})
}

// CountWaitingOn satisfies [inbox.Repository].
func (r *InboxRepository) CountWaitingOn(ctx context.Context, tenantID tenancy.ID, parent inbox.Ref, kinds []string) (int, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	kind, key := parent.Kind, parent.SourceKey
	var n int64
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		var qerr error
		n, qerr = q.CountInboxRowsWaitingOn(ctx, db.CountInboxRowsWaitingOnParams{TenantID: tid, WaitingForKind: &kind, WaitingForKey: &key, Kinds: nonNil(kinds)})
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("inbox: count children: %w", err)
	}
	return int(n), nil
}

// nonNil is kinds, an empty array (never SQL NULL) when there are none.
func nonNil(kinds []string) []string {
	if kinds == nil {
		return []string{}
	}
	return kinds
}

// ListByFilter satisfies [inbox.Repository].
func (r *InboxRepository) ListByFilter(ctx context.Context, tenantID tenancy.ID, f inbox.Filter, after pagination.Cursor, limit int) ([]*inbox.Row, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	createdAt, cursorID := pagination.FirstPageSortValue(), uuid.Max
	if after.ID != "" {
		if cursorID, err = uuid.Parse(after.ID); err != nil {
			return nil, fmt.Errorf("inbox: cursor: %w", pagination.ErrInvalidCursor)
		}
		createdAt = after.SortValue
	}
	if limit < 1 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("inbox: list: limit %d out of range", limit)
	}
	var imp pgtype.UUID
	if f.ImportID != "" {
		if imp, err = pgconv.ParseUUID("import id", f.ImportID); err != nil {
			return nil, err
		}
	}
	kinds := nonNil(f.Kinds)
	return r.list(ctx, tenantID, "inbox: list", func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error) {
		if f.Status == inbox.StatusOpen { // the default view, on its own partial index (final review M3)
			return q.ListOpenInboxRowsPage(ctx, db.ListOpenInboxRowsPageParams{
				TenantID: tid, Kinds: kinds, ImportID: imp,
				CursorCreatedAt: pgconv.PgRequiredTimestamp(createdAt), CursorID: pgconv.PgUUID(cursorID),
				RowLimit: int32(limit), //nolint:gosec // G115: bounded by the check above.
			})
		}
		return q.ListInboxRowsPage(ctx, db.ListInboxRowsPageParams{
			TenantID: tid, Kinds: kinds, ImportID: imp, Status: string(f.Status),
			CursorCreatedAt: pgconv.PgRequiredTimestamp(createdAt), CursorID: pgconv.PgUUID(cursorID),
			RowLimit: int32(limit), //nolint:gosec // G115: bounded by the check above.
		})
	})
}

func (r *InboxRepository) list(ctx context.Context, tenantID tenancy.ID, what string, read func(ctx context.Context, q *db.Queries) ([]db.ImportsInboxRow, error)) ([]*inbox.Row, error) {
	var out []*inbox.Row
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries) error {
		rows, qerr := read(ctx, q)
		if qerr != nil {
			return qerr
		}
		out = make([]*inbox.Row, 0, len(rows))
		for _, row := range rows {
			v, cerr := rowFromDB(row)
			if cerr != nil {
				return cerr
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func rowKeys(tenantID tenancy.ID, id inbox.ID) (tid, rid pgtype.UUID, err error) {
	if tid, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
		return tid, rid, err
	}
	rid, err = pgconv.ParseUUID("row id", id.String())
	return tid, rid, err
}

// waiting is the parent as the two columns hold it; "" for none.
func waiting(ref *inbox.Ref) (kind, key string) {
	if ref == nil {
		return "", ""
	}
	return ref.Kind, ref.SourceKey
}

// reasonsJSON encodes reasons in the contract's shape (bulkimport.Reason: what the inbox's reads
// answer).
func reasonsJSON(rs []inbox.Reason) ([]byte, error) {
	out := make([]bulkimport.Reason, len(rs))
	for i, r := range rs {
		out[i] = bulkimport.Reason{Code: r.Code, Field: r.Field, RecordID: r.RecordID}
		if r.Ref != nil {
			out[i].Ref = &bulkimport.Ref{Kind: bulkimport.Kind(r.Ref.Kind), SourceKey: r.Ref.SourceKey}
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("reasons: %w", err)
	}
	return b, nil
}

// reasonsFromJSON decodes stored reasons.
func reasonsFromJSON(b []byte) ([]inbox.Reason, error) {
	var stored []bulkimport.Reason
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, fmt.Errorf("stored reasons: %w", err)
	}
	out := make([]inbox.Reason, len(stored))
	for i, r := range stored {
		out[i] = inbox.Reason{Code: r.Code, Field: r.Field, RecordID: r.RecordID}
		if r.Ref != nil {
			out[i].Ref = &inbox.Ref{Kind: string(r.Ref.Kind), SourceKey: r.Ref.SourceKey}
		}
	}
	return out, nil
}

func rowFromDB(row db.ImportsInboxRow) (*inbox.Row, error) {
	reasons, err := reasonsFromJSON(row.Reasons)
	if err != nil {
		return nil, fmt.Errorf("inbox: %w", err)
	}
	var ref *inbox.Ref
	if row.WaitingForKind != nil && row.WaitingForKey != nil {
		ref = &inbox.Ref{Kind: *row.WaitingForKind, SourceKey: *row.WaitingForKey}
	}
	return inbox.UnmarshalFromDB(inbox.RowSnapshot{
		ID: inbox.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)),
		ImportID: uuidString(row.ImportID), LastImportID: uuidString(row.LastImportID),
		Kind: row.Kind, SourceKey: row.SourceKey, Fingerprint: row.Fingerprint,
		Payload: row.Payload, Reasons: reasons, WaitingFor: ref, Status: inbox.Status(row.Status),
		RecordID: uuidString(row.RecordID), ResolvedState: inbox.Landed(deref(row.ResolvedState)),
		DismissReason: deref(row.DismissReason), DismissedBy: actorOf(row.DismissedByMembershipID, row.DismissedByOperatorPersonID),
		CreatedBy: actorOf(row.CreatedByMembershipID, row.OperatorPersonID),
		EditedBy:  actorOf(row.EditedByMembershipID, row.EditedByOperatorPersonID), EditedAt: pgconv.TimeFromPg(row.EditedAt),
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt), Version: int(row.Version),
	}), nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// openTwinIndex is the unique index that keeps one open row per company, kind, key and payload.
const openTwinIndex = "uq_imports_inbox_rows_open_twin"

// isOpenTwin reports whether err is the open-twin index refusing a write.
func isOpenTwin(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == openTwinIndex
}
