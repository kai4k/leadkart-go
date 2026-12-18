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

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ContactUploadReader reads the bulk uploads of the supply console and the contacts an approval verifies. Platform-scope reads.
type ContactUploadReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewContactUploadReader wires the reader.
func NewContactUploadReader(pool *pgxpool.Pool, tx *pg.Transactor) *ContactUploadReader {
	return &ContactUploadReader{tx: tx, q: db.New(pool)}
}

var (
	_ query.UploadReader          = (*ContactUploadReader)(nil)
	_ command.UploadContactLister = (*ContactUploadReader)(nil)
)

// GetUpload answers one upload with its contacts by state, or [contactupload.ErrNotFound].
func (r *ContactUploadReader) GetUpload(ctx context.Context, id contactupload.ID) (query.UploadRecord, error) {
	uid, err := uuid.Parse(id.String())
	if err != nil {
		return query.UploadRecord{}, contactupload.ErrNotFound
	}
	var rec query.UploadRecord
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		row, err := q.GetContactUploadByID(ctx, pgconv.PgUUID(uid))
		if errors.Is(err, pgx.ErrNoRows) {
			return contactupload.ErrNotFound
		}
		if err != nil {
			return err
		}
		recs, err := r.withCounts(ctx, q, []db.PlatformContactUpload{row})
		if err != nil {
			return err
		}
		rec = recs[0]
		return nil
	})
	if err != nil && !errors.Is(err, contactupload.ErrNotFound) {
		return query.UploadRecord{}, fmt.Errorf("contact upload reader: get: %w", err)
	}
	return rec, err
}

// ListUploads answers up to limit uploads by upload time after the cursor: one walk of idx_cu_uploaded, then the page's contacts by state.
func (r *ContactUploadReader) ListUploads(ctx context.Context, sort listquery.Sort, cursor pagination.Cursor, limit int) ([]query.UploadRecord, error) {
	desc := sort.Desc()
	t, _, id := bound(cursor, desc)
	var out []query.UploadRecord
	err := r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var rows []db.PlatformContactUpload
		if desc {
			got, err := q.ListContactUploadsNewest(ctx, db.ListContactUploadsNewestParams{CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit)})
			if err != nil {
				return err
			}
			rows = got
		} else {
			got, err := q.ListContactUploadsOldest(ctx, db.ListContactUploadsOldestParams{CursorTime: pgconv.PgRequiredTimestamp(t), CursorID: pgconv.PgUUID(id), PageSize: pageLimit(limit)})
			if err != nil {
				return err
			}
			rows = got
		}
		recs, err := r.withOpenness(ctx, q, rows)
		out = recs
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("contact upload reader: list: %w", err)
	}
	return out, nil
}

// withCounts adds each upload's contacts by state (one read for the page's uploads).
func (r *ContactUploadReader) withCounts(ctx context.Context, q *db.Queries, rows []db.PlatformContactUpload) ([]query.UploadRecord, error) {
	out, ids, pgids, index := recordsOf(rows)
	if len(ids) == 0 {
		return out, nil
	}
	counts, err := q.CountUploadContactStates(ctx, pgids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Counted = true
	}
	for _, c := range counts {
		i, ok := index[pgconv.UUIDFromPg(c.UploadID)]
		if !ok {
			continue
		}
		out[i].StateCounts[c.State] = int(c.N)
		out[i].Pending += int(c.NOpen)
		out[i].ApprovedCount += int(c.NByApproval)
	}
	return out, nil
}

// withOpenness answers the page without counting any upload's contacts: an approved upload is told approving from approved by one
// probe for a contact its approval would still verify.
func (r *ContactUploadReader) withOpenness(ctx context.Context, q *db.Queries, rows []db.PlatformContactUpload) ([]query.UploadRecord, error) {
	out, _, _, index := recordsOf(rows)
	var approved []pgtype.UUID
	for _, row := range rows {
		if row.ApprovedAt.Valid {
			approved = append(approved, row.ID)
		}
	}
	if len(approved) == 0 {
		return out, nil
	}
	still, err := q.ListUploadsStillOpen(ctx, approved)
	if err != nil {
		return nil, err
	}
	for _, id := range still {
		if i, ok := index[pgconv.UUIDFromPg(id)]; ok {
			out[i].Pending = 1
		}
	}
	return out, nil
}

func recordsOf(rows []db.PlatformContactUpload) ([]query.UploadRecord, []uuid.UUID, []pgtype.UUID, map[uuid.UUID]int) {
	out := make([]query.UploadRecord, len(rows))
	index := make(map[uuid.UUID]int, len(rows))
	ids := make([]uuid.UUID, len(rows))
	pgids := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		out[i] = query.UploadRecord{Upload: uploadFromRow(row).Snapshot(), StateCounts: map[string]int{}}
		ids[i], pgids[i] = pgconv.UUIDFromPg(row.ID), row.ID
		index[ids[i]] = i
	}
	return out, ids, pgids, index
}

// OpenContactIDs answers the ids, in id order after the cursor, of the upload's contacts an approval would verify (in the queue and
// not marked do-not-contact), up to limit. It reads inside the writer's transaction when ctx carries one.
func (r *ContactUploadReader) OpenContactIDs(ctx context.Context, upload contactupload.ID, createdThrough time.Time, after unverifiedcontact.ID, limit int) ([]unverifiedcontact.ID, error) {
	uid, err := uuid.Parse(upload.String())
	if err != nil {
		return nil, fmt.Errorf("contact upload reader: upload id: %w", err)
	}
	cursor := uuid.Nil
	if after != "" {
		if cursor, err = uuid.Parse(after.String()); err != nil {
			return nil, fmt.Errorf("contact upload reader: cursor: %w", err)
		}
	}
	var out []unverifiedcontact.ID
	err = r.tx.JoinTxPgxPlatform(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListOpenUploadContactIDs(ctx, db.ListOpenUploadContactIDsParams{UploadID: pgconv.PgUUID(uid), AfterID: pgconv.PgUUID(cursor), CreatedThrough: pgconv.PgRequiredTimestamp(createdThrough), PageSize: pageLimit(limit)})
		for _, id := range rows {
			out = append(out, unverifiedcontact.ID(pgconv.UUIDFromPg(id).String()))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("contact upload reader: open contacts: %w", err)
	}
	return out, nil
}
