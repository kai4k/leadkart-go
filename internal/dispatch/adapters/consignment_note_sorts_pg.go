package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

// The note list by dispatched (newest first) or expected delivery (soonest first), the notes without the date
// last under both. The company-wide read walks the sort's index in two segments, the notes with the date and
// those without; a lead-bound or docket read orders its bounded rows by COALESCE(date, the far end).

const (
	sortByDispatched = "dispatched"
	sortByExpected   = "expected_delivery"
)

// nullableKeys reads the keys of a lead-bound or docket list in a nullable sort's order.
func nullableKeys(ctx context.Context, q *db.Queries, b noteBounds, sort listquery.Sort, restricted bool, limit int32) ([]query.NoteKey, error) {
	var docket *string
	if b.docket != "" {
		docket = &b.docket
	}
	var rows []db.ListConsignmentNoteKeysByDispatchedOfLeadsRow
	switch {
	case restricted && sort.Key == sortByDispatched:
		got, err := q.ListConsignmentNoteKeysByDispatchedOfLeads(ctx, b.ofLeads(docket, limit))
		if err != nil {
			return nil, err
		}
		rows = got
	case restricted:
		got, err := q.ListConsignmentNoteKeysByExpectedOfLeads(ctx, db.ListConsignmentNoteKeysByExpectedOfLeadsParams(b.ofLeads(docket, limit)))
		if err != nil {
			return nil, err
		}
		for _, x := range got {
			rows = append(rows, db.ListConsignmentNoteKeysByDispatchedOfLeadsRow(x))
		}
	case sort.Key == sortByDispatched:
		got, err := q.ListConsignmentNoteKeysByDispatchedOfDocket(ctx, b.ofDocket(limit))
		if err != nil {
			return nil, err
		}
		for _, x := range got {
			rows = append(rows, db.ListConsignmentNoteKeysByDispatchedOfLeadsRow(x))
		}
	default:
		got, err := q.ListConsignmentNoteKeysByExpectedOfDocket(ctx, db.ListConsignmentNoteKeysByExpectedOfDocketParams(b.ofDocket(limit)))
		if err != nil {
			return nil, err
		}
		for _, x := range got {
			rows = append(rows, db.ListConsignmentNoteKeysByDispatchedOfLeadsRow(x))
		}
	}
	keys := make([]query.NoteKey, len(rows))
	for i, x := range rows {
		keys[i] = noteKey(x.ID, x.At)
	}
	return keys, nil
}

func (b noteBounds) ofLeads(docket *string, limit int32) db.ListConsignmentNoteKeysByDispatchedOfLeadsParams {
	return db.ListConsignmentNoteKeysByDispatchedOfLeadsParams{
		TenantID: b.tenant, LeadIds: b.leadIDs, Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
		CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
		DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore, Docket: docket,
		CursorAt: b.curAt, CursorID: b.curID, RowLimit: limit,
	}
}

func (b noteBounds) ofDocket(limit int32) db.ListConsignmentNoteKeysByDispatchedOfDocketParams {
	return db.ListConsignmentNoteKeysByDispatchedOfDocketParams{
		TenantID: b.tenant, Docket: b.docket, MatchCap: query.MaxDocketMatches,
		Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
		CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
		DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore,
		CursorAt: b.curAt, CursorID: b.curID, RowLimit: limit,
	}
}

// noteKey is a key read from a row: a NULL date is a note without one.
func noteKey(id pgtype.UUID, at pgtype.Timestamptz) query.NoteKey {
	k := query.NoteKey{ID: uuid.UUID(id.Bytes).String()}
	if at.Valid {
		v := pgconv.TimeFromPg(at)
		k.At = &v
	}
	return k
}

// farEnd is where a note without the date stands in the sort's order, and so where the order ends.
func farEnd(sort listquery.Sort) pgtype.Timestamptz {
	if sort.Desc() {
		return pgconv.PgTimestampBeforeAll()
	}
	return pgconv.PgTimestampAfterAll()
}

// firstOf is the keyset bound of a sort's first page: before every row in its order.
func firstOf(sort listquery.Sort) (pgtype.Timestamptz, uuid.UUID) {
	if sort.Key != "" && !sort.Desc() {
		return pgconv.PgTimestampBeforeAll(), uuid.Nil
	}
	return pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue()), uuid.Max
}

// dateWalk is one read of a nullable sort's two segments: the keys found and the scan budget left.
type dateWalk struct {
	q          *db.Queries
	b          noteBounds
	sort       listquery.Sort
	dispatched bool
	residual   bool
	budget     int
	limit      int
	keys       []query.NoteKey
}

// walkByDate walks a nullable sort's two segments under one scan budget: the page's keys, and the cursor to
// resume after when the budget ran out first. A range of the dispatch day leaves out the notes not dispatched.
func walkByDate(ctx context.Context, q *db.Queries, b noteBounds, sort listquery.Sort, inNulls bool, limit int) ([]query.NoteKey, *pagination.Cursor, error) {
	w := dateWalk{q: q, b: b, sort: sort, dispatched: sort.Key == sortByDispatched, budget: pagination.ScanBudget, limit: limit, keys: []query.NoteKey{}}
	ranged := b.dispatchedFrom.Valid || b.dispatchedBefore.Valid
	w.residual = len(b.statuses) > 0 || len(b.carriers) > 0 || len(b.failures) > 0 || b.eway != "" ||
		b.createdFrom.Valid || b.createdBefore.Valid || (!w.dispatched && ranged)
	if w.dispatched {
		w.startBeforeDispatchRange()
	}
	_, start := firstOf(sort)
	if !inNulls {
		if resume, done, err := w.run(ctx, false); err != nil || done {
			return w.keys, resume, err
		}
		w.b.curID = pgconv.PgUUID(start) // the segment without the date starts at its first note
	}
	if w.dispatched && ranged {
		return w.keys, nil, nil
	}
	if w.budget <= 0 {
		return w.keys, &pagination.Cursor{Key: sort.String(), Null: true, ID: start.String()}, nil
	}
	resume, _, err := w.run(ctx, true)
	return w.keys, resume, err
}

// startBeforeDispatchRange starts the dispatched walk at "dispatched before", which is then a bound of the
// index and not a filter.
func (w *dateWalk) startBeforeDispatchRange() {
	before := w.b.dispatchedBefore
	if before.Valid && (w.b.curAt.InfinityModifier != pgtype.Finite || !before.Time.After(w.b.curAt.Time)) {
		w.b.curAt, w.b.curID = before, pgconv.PgUUID(uuid.Nil)
	}
}

// run walks one segment into the keys: done when the page filled or the walk stopped at its budget.
func (w *dateWalk) run(ctx context.Context, nulls bool) (resume *pagination.Cursor, done bool, err error) {
	want := w.limit - len(w.keys)
	rows, err := segment(ctx, w.q, w.b, w.dispatched, nulls, w.residual, int32(w.budget), int32(want)) //nolint:gosec // G115: at most the budget and a clamped page size
	if err != nil {
		return nil, false, err
	}
	walked := make([]pagination.WalkRow[query.NoteKey], len(rows))
	for i, x := range rows {
		at := x.ExpectedDeliveryAt
		if w.dispatched {
			at = x.DispatchedAt
		}
		walked[i] = pagination.WalkRow[query.NoteKey]{Key: noteKey(x.ID, at), Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N}
	}
	got, stop := pagination.ResolveWalk(walked, want, w.budget)
	w.keys = append(w.keys, got...)
	if len(rows) > 0 {
		w.budget -= int(rows[0].Scanned)
	}
	if len(w.keys) >= w.limit {
		return nil, true, nil
	}
	if stop != nil {
		next := stop.Cursor(w.sort)
		return &next, true, nil
	}
	return nil, false, nil
}

// segment runs the walk of one segment of a nullable sort.
func segment(ctx context.Context, q *db.Queries, b noteBounds, dispatched, nulls, residual bool, budget, page int32) ([]db.WalkNotesDispatchedDescRow, error) {
	a := db.WalkNotesDispatchedDescParams{
		ScanBudget: budget, CursorAt: b.curAt, CursorID: b.curID,
		Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
		DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore,
		CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
		WalkTenant: b.tenant, HasResidual: residual, PageSize: page,
	}
	n := db.WalkNotesNotDispatchedDescParams{
		ScanBudget: budget, CursorID: b.curID,
		Statuses: b.statuses, Carriers: b.carriers, FailureReasons: b.failures, Eway: b.eway,
		DispatchedFrom: b.dispatchedFrom, DispatchedBefore: b.dispatchedBefore,
		CreatedFrom: b.createdFrom, CreatedBefore: b.createdBefore,
		WalkTenant: b.tenant, HasResidual: residual, PageSize: page,
	}
	var out []db.WalkNotesDispatchedDescRow
	switch {
	case dispatched && !nulls:
		return q.WalkNotesDispatchedDesc(ctx, a)
	case dispatched:
		rows, err := q.WalkNotesNotDispatchedDesc(ctx, n)
		for _, x := range rows {
			out = append(out, db.WalkNotesDispatchedDescRow(x))
		}
		return out, err
	case !nulls:
		rows, err := q.WalkNotesExpectedDeliveryAsc(ctx, db.WalkNotesExpectedDeliveryAscParams(a))
		for _, x := range rows {
			out = append(out, db.WalkNotesDispatchedDescRow(x))
		}
		return out, err
	default:
		rows, err := q.WalkNotesNoExpectedDeliveryAsc(ctx, db.WalkNotesNoExpectedDeliveryAscParams(n))
		for _, x := range rows {
			out = append(out, db.WalkNotesDispatchedDescRow(x))
		}
		return out, err
	}
}
