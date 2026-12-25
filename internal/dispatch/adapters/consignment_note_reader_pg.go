package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

//go:generate go run ./notesqlgen/gen

// ConsignmentNoteReader is the pgx/sqlc-backed [query.NoteReader]: the keyset list of C-3. Tenant-scoped
// twice, like every read: the statement filters tenant_id and the transaction binds the tenant GUC.
type ConsignmentNoteReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewConsignmentNoteReader wires the reader.
func NewConsignmentNoteReader(pool *pgxpool.Pool, tx *pg.Transactor) *ConsignmentNoteReader {
	return &ConsignmentNoteReader{tx: tx, q: db.New(pool)}
}

var _ query.NoteReader = (*ConsignmentNoteReader)(nil)

// noteBounds is a list read's keyset bound and filters as the statements bind them. The arrays are never
// nil: NULL would make "cardinality(...) = 0" answer neither way.
type noteBounds struct {
	tenant, curID                    pgtype.UUID
	curAt                            pgtype.Timestamptz
	statuses, carriers, failures     []string
	createdFrom, createdBefore       pgtype.Timestamptz
	dispatchedFrom, dispatchedBefore pgtype.Timestamptz
	docket, eway                     string
	leadIDs                          []pgtype.UUID
}

func boundsOf(tenantID tenancy.ID, f query.NoteListFilter, sort listquery.Sort, c pagination.Cursor) (noteBounds, error) {
	var b noteBounds
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return b, fmt.Errorf("parse tenant id: %w", err)
	}
	at, id := firstOf(sort)
	if c.ID != "" {
		if id, err = uuid.Parse(c.ID); err != nil {
			return b, fmt.Errorf("parse cursor id: %w", err)
		}
		if c.Null {
			at = farEnd(sort)
		} else {
			at = pgconv.PgRequiredTimestamp(c.SortValue)
		}
	}
	if b.leadIDs, err = leadIDsParam(f.Leads); err != nil {
		return b, err
	}
	orZero := func(t *time.Time) pgtype.Timestamptz {
		if t == nil {
			return pgtype.Timestamptz{}
		}
		return pgconv.PgRequiredTimestamp(*t)
	}
	b.tenant, b.curID, b.curAt = pgconv.PgUUID(tid), pgconv.PgUUID(id), at
	b.statuses = append([]string{}, f.Statuses...)
	b.carriers = append([]string{}, f.Carriers...)
	b.failures = append([]string{}, f.FailureReasons...)
	b.createdFrom, b.createdBefore = orZero(f.CreatedFrom), orZero(f.CreatedBefore)
	b.dispatchedFrom, b.dispatchedBefore = orZero(f.DispatchedFrom), orZero(f.DispatchedBefore)
	b.docket, b.eway = f.Docket, f.Eway
	return b, nil
}

// ListNotes satisfies [query.NoteReader]. A lead-bound list reads each lead's notes; a company-wide docket
// search reads the docket index; every other company-wide list is a walk of the sort's index under
// the list scan budget ([pagination.ScanBudget]), then the page's rows by id.
func (r *ConsignmentNoteReader) ListNotes(ctx context.Context, tenantID tenancy.ID, f query.NoteListFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.NoteScan, error) {
	b, err := boundsOf(tenantID, f, sort, cursor)
	if err != nil {
		return query.NoteScan{}, fmt.Errorf("dispatch list: %w", err)
	}
	rowLimit := int32(limit) //nolint:gosec // a clamped page size + 1 (at most 201)
	var scan query.NoteScan
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var rows []db.DispatchConsignmentNote
		var qerr error
		switch {
		case sort.Key == sortByDispatched || sort.Key == sortByExpected:
			var keys []query.NoteKey
			switch {
			case f.Leads.Restricted:
				keys, qerr = nullableKeys(ctx, q, b, sort, true, rowLimit)
			case b.docket != "":
				if qerr = docketFits(ctx, q, b); qerr != nil {
					break
				}
				keys, qerr = nullableKeys(ctx, q, b, sort, false, rowLimit)
			default:
				keys, scan.Resume, qerr = walkByDate(ctx, q, b, sort, cursor.Null, limit)
			}
			if qerr != nil {
				break
			}
			rows, qerr = notesByKeys(ctx, q, b.tenant, keys)
		case f.Leads.Restricted:
			var docket *string
			if b.docket != "" {
				docket = &b.docket
			}
			rows, qerr = q.ListConsignmentNotesPageOfLeads(ctx, db.ListConsignmentNotesPageOfLeadsParams{
				TenantID: b.tenant, LeadIds: b.leadIDs, Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
				CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
				DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore, Docket: docket,
				CursorCreatedAt: b.curAt, CursorID: b.curID, RowLimit: rowLimit,
			})
		case b.docket != "":
			if qerr = docketFits(ctx, q, b); qerr != nil {
				break
			}
			rows, qerr = q.ListConsignmentNotesPageOfDocket(ctx, db.ListConsignmentNotesPageOfDocketParams{
				TenantID: b.tenant, Docket: b.docket, Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
				CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
				DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore,
				CursorCreatedAt: b.curAt, CursorID: b.curID, RowLimit: rowLimit, MatchCap: query.MaxDocketMatches,
			})
		default:
			var keys []query.NoteKey
			var stop *query.NoteKey
			if keys, stop, qerr = walkNotes(ctx, q, b, limit); qerr != nil {
				break
			}
			if stop != nil {
				next := stop.Cursor(sort)
				scan.Resume = &next
			}
			rows, qerr = notesByKeys(ctx, q, b.tenant, keys)
		}
		if qerr != nil {
			return fmt.Errorf("query notes: %w", qerr)
		}
		for _, row := range rows {
			scan.Rows = append(scan.Rows, query.NewConsignmentNoteView(rowToConsignmentNote(row)))
		}
		return nil
	})
	if err != nil {
		return query.NoteScan{}, fmt.Errorf("dispatch list: %w", err)
	}
	return scan, nil
}

// walkNotes runs the walk whose index serves the filter best (one status has its own index), and reads it:
// the page's keys, and the key to resume after when the walk stopped at its budget.
func walkNotes(ctx context.Context, q *db.Queries, b noteBounds, limit int) (keys []query.NoteKey, stop *query.NoteKey, err error) {
	// "created before" starts the walk there, so it is a bound of the index and not a filter over the newer notes.
	if b.createdBefore.Valid && !b.createdBefore.Time.After(b.curAt.Time) {
		b.curAt, b.curID = b.createdBefore, pgconv.PgUUID(uuid.Nil)
	}
	one := len(b.statuses) == 1
	a := db.WalkNotesCreatedDescParams{
		ScanBudget: int32(pagination.ScanBudget), CursorAt: b.curAt, CursorID: b.curID,
		Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
		DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore,
		WalkTenant: b.tenant, CreatedFrom: b.createdFrom,
		HasResidual: len(b.carriers) > 0 || len(b.failures) > 0 || b.eway != "" || len(b.statuses) > 1 ||
			b.dispatchedFrom.Valid || b.dispatchedBefore.Valid,
		PageSize: int32(limit), //nolint:gosec // a clamped page size + 1
	}
	var rows []db.WalkNotesCreatedDescRow
	if one {
		ofStatus, err := q.WalkNotesOfStatusCreatedDesc(ctx, db.WalkNotesOfStatusCreatedDescParams(a))
		if err != nil {
			return nil, nil, err
		}
		for _, x := range ofStatus {
			rows = append(rows, db.WalkNotesCreatedDescRow(x))
		}
	} else if rows, err = q.WalkNotesCreatedDesc(ctx, a); err != nil {
		return nil, nil, err
	}
	walked := make([]pagination.WalkRow[query.NoteKey], len(rows))
	for i, x := range rows {
		at := pgconv.TimeFromPg(x.CreatedAt)
		walked[i] = pagination.WalkRow[query.NoteKey]{
			Key:     query.NoteKey{ID: uuid.UUID(x.ID.Bytes).String(), At: &at},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	}
	keys, stop = pagination.ResolveWalk(walked, limit, pagination.ScanBudget)
	return keys, stop, nil
}

// notesByKeys reads the notes of the keys a walk answered, in the keys' order. The walk shares this
// snapshot, so every key has its row.
func notesByKeys(ctx context.Context, q *db.Queries, tid pgtype.UUID, keys []query.NoteKey) ([]db.DispatchConsignmentNote, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ids := make([]pgtype.UUID, len(keys))
	for i, k := range keys {
		id, err := uuid.Parse(k.ID)
		if err != nil {
			return nil, fmt.Errorf("a walk answered the id %q: %w", k.ID, err)
		}
		ids[i] = pgconv.PgUUID(id)
	}
	rows, err := q.ListConsignmentNotesByIDs(ctx, db.ListConsignmentNotesByIDsParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[pgtype.UUID]db.DispatchConsignmentNote, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	out := make([]db.DispatchConsignmentNote, 0, len(keys))
	for _, id := range ids {
		if row, ok := byID[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// leadIDsParam is the lead-id array a lead-scoped note statement binds (customer_lead_id = ANY($n)):
// never nil, since NULL would make "= ANY" match nothing by accident. For every lead-scoped note read
// of the C-3 list (the Home's own statements bind their ids the same way).
func leadIDsParam(f query.LeadFilter) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(f.IDs))
	for _, s := range f.IDs {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("parse scoped lead id %q: %w", s, err)
		}
		out = append(out, pgconv.PgUUID(id))
	}
	return out, nil
}

// docketFits refuses a docket search that matches more notes than the list reads.
func docketFits(ctx context.Context, q *db.Queries, b noteBounds) error {
	matches, err := q.CountConsignmentNotesOfDocket(ctx, db.CountConsignmentNotesOfDocketParams{TenantID: b.tenant, Docket: b.docket, Cap: query.MaxDocketMatches + 1})
	if err != nil {
		return fmt.Errorf("count the docket's matches: %w", err)
	}
	if matches > query.MaxDocketMatches {
		return query.ErrDocketSearchTooBroad
	}
	return nil
}

var _ query.RegisterReader = (*ConsignmentNoteReader)(nil)

// RegisterNotes satisfies [query.RegisterReader].
func (r *ConsignmentNoteReader) RegisterNotes(ctx context.Context, tenantID tenancy.ID, f query.RegisterFilter) ([]query.RegisterNote, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("dispatch register: parse tenant id: %w", err)
	}
	leadIDs, err := leadIDsParam(f.Leads)
	if err != nil {
		return nil, fmt.Errorf("dispatch register: %w", err)
	}
	var out []query.RegisterNote
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListDispatchRegister(ctx, db.ListDispatchRegisterParams{
			TenantID: pgconv.PgUUID(tid), CreatedFrom: pgconv.PgRequiredTimestamp(f.From), CreatedBefore: pgconv.PgRequiredTimestamp(f.Before),
			Restricted: f.Leads.Restricted, LeadIds: leadIDs, Carrier: f.Carrier, Status: f.Status, LateOnly: f.LateOnly,
			Now: pgconv.PgRequiredTimestamp(f.Now), RowLimit: int32(f.Limit), //nolint:gosec // the report's row cap + 1
		})
		if err != nil {
			return err
		}
		for _, n := range rows {
			out = append(out, query.RegisterNote{
				ID: uuid.UUID(n.ID.Bytes).String(), OrderID: uuid.UUID(n.OrderID.Bytes).String(),
				CustomerLeadID: uuid.UUID(n.CustomerLeadID.Bytes).String(), Status: n.Status, Carrier: n.CarrierName,
				Docket: n.DocketNumber, Boxes: int(n.BoxCount), WeightGrams: n.WeightGrams, CreatedAt: n.CreatedAt.Time,
				PackedAt: pgconv.TimePtrFromPg(n.PackedAt), DispatchedAt: pgconv.TimePtrFromPg(n.DispatchedAt),
				DeliveredAt: pgconv.TimePtrFromPg(n.DeliveredAt), ExpectedAt: pgconv.TimePtrFromPg(n.ExpectedDeliveryAt),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("dispatch register: %w", err)
	}
	return out, nil
}
