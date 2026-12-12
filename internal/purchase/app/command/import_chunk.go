package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// chunkIn is one chunk of a per-row kind into TenantID by Actor: the rows to land (Request), or, with
// Retry, the held rows to read and land under their own import (Request then carries none).
type chunkIn[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[R]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// Released marks a retry the inbox released (a parent landed): a row that went stale meanwhile is skipped,
	// told to OnStale, and the rest lands; without it one stale row refuses the whole retry (the route's rule).
	Released bool
	OnStale  func(row bulkimport.RowRef, cause error)
}

// chunkSteps is what a per-row kind brings to [runChunk]: its transaction and held-row reader, a dry run
// (reads only: every row's outcome) and the write of a chunk (in the transaction on ctx; retry is nil for
// a first landing).
type chunkSteps[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	kind bulkimport.Kind
	uow  pg.TenantUnitOfWork
	held HeldRowReader
	dry  func(ctx context.Context, req bulkimport.LandingRequest[R]) ([]bulkimport.Landed, error)
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error)
}

// runChunk is the shape every per-row kind lands a chunk in (ADR 0081): a retry (the rows read through
// the inbox, landed in the handler's own transaction), a dry run (reads only) or a commit (one tenant
// transaction). A commit without a command id is [bulkimport.ErrCommandIDRequired]; what two commits
// racing for one record or key raise is [bulkimport.ErrConflict] ([asConflict]).
func runChunk[R any](ctx context.Context, s chunkSteps[R], in chunkIn[R]) (bulkimport.LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if in.Retry != nil {
		return retryChunk(ctx, s, in)
	}
	if err := bulkimport.CheckStart(bulkimport.Start{Actor: in.Actor,
		ImportID: in.Request.ImportID, DryRun: in.Request.DryRun, CommandID: in.CommandID}); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import %s: %w", s.kind, err)
	}
	var out []bulkimport.Landed
	var err error
	if in.Request.DryRun {
		out, err = s.dry(ctx, in.Request)
		bulkimport.ForDryRun(out)
	} else {
		err = s.uow.WithinTenantTx(ctx, in.TenantID.String(), func(ctx context.Context) error {
			var lerr error
			out, lerr = s.land(ctx, in.Request, nil)
			return lerr
		})
	}
	if err = asConflict(s.kind, err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: in.Request.ImportID, Rows: out}, nil
}

// retryChunk lands the held rows in.Retry names, under the import that held them (design §4.2.3): each row
// is read through the inbox's query and refused when it is missing, closed, of another version or no row of
// the kind; the payloads are the rows, landed as one retry chunk in the handler's own transaction.
func retryChunk[R any](ctx context.Context, s chunkSteps[R], in chunkIn[R]) (bulkimport.LandingResult, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only carried.
	if err := completeness.CheckAuthor(authorOf(in.Actor), in.Actor.OperatorPersonID); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("import %s: %w", s.kind, err)
	}
	req, kept, err := readHeldRows[R](ctx, s.held, in, s.kind)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	if len(kept) == 0 { // every released row went stale: nothing to land, no chunk to record
		return bulkimport.LandingResult{}, nil
	}
	retry := *in.Retry
	retry.Rows = kept
	var out []bulkimport.Landed
	err = s.uow.WithinTenantTx(ctx, in.TenantID.String(), func(ctx context.Context) error {
		var lerr error
		out, lerr = s.land(ctx, req, &retry)
		return lerr
	})
	if err = asConflict(s.kind, err); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: req.ImportID, Rows: out}, nil
}

// asConflict maps what two commits racing for one record or key raise to the bulk contract's conflict.
func asConflict(kind bulkimport.Kind, err error) error {
	if errors.Is(err, supplier.ErrGSTINTaken) || errors.Is(err, supplier.ErrSourceKeyTaken) ||
		errors.Is(err, openingpayable.ErrSourceKeyTaken) || errors.Is(err, openingpayable.ErrDuplicate) {
		return fmt.Errorf("import %s: %w", kind, bulkimport.ErrConflict)
	}
	return err
}

// retriedRows is how each retried row landed, as the chunk event states it: the inbox applies the outcome
// of a row still to fix only at the version the retry read (a later edit or dismissal wins).
func retriedRows(refs []bulkimport.RowRef, out []bulkimport.Landed) []bulkimport.RetriedRow {
	rows := make([]bulkimport.RetriedRow, len(refs))
	for i, ref := range refs {
		rows[i] = bulkimport.RetriedRow{RowID: ref.RowID, Version: ref.Version, State: out[i].State,
			Reasons: out[i].Reasons, WaitingFor: bulkimport.WaitingFor(out[i].Reasons)}
	}
	return rows
}

// authorOf is the importing member as text, empty for an operator.
func authorOf(a bulkimport.Actor) string {
	if a.MembershipID == uuid.Nil {
		return ""
	}
	return a.MembershipID.String()
}

// readHeldRows reads the rows of a retry into the chunk they land as: every row open, at the version
// asked, of kind, of one import, its payload strictly a row R. A row the inbox does not know, or of
// another kind, is [ErrHeldRowNotFound] (a kind's retry never reveals another's rows). A retry of the
// route refuses on the first such row; a released retry (in.Released) skips it, tells in.OnStale, and
// lands the rest. It answers the chunk and the references of the rows kept, in order.
func readHeldRows[R any](ctx context.Context, held HeldRowReader, in chunkIn[R], kind bulkimport.Kind) (bulkimport.LandingRequest[R], []bulkimport.RowRef, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	req := bulkimport.LandingRequest[R]{}
	retry := in.Retry
	if len(retry.Rows) == 0 || len(retry.Rows) > bulkimport.MaxRows {
		return req, nil, fmt.Errorf("import %s: retry: %w", kind, ErrHeldRowNotFound)
	}
	kept := make([]bulkimport.RowRef, 0, len(retry.Rows))
	for _, ref := range retry.Rows {
		row, importID, err := readHeldRow[R](ctx, held, in.TenantID, kind, ref)
		if err == nil && req.ImportID != uuid.Nil && req.ImportID != importID {
			err = ErrHeldRowNotFound // the rows are of two imports
		}
		if err != nil {
			if in.Released && isStaleRow(err) {
				if in.OnStale != nil {
					in.OnStale(ref, err)
				}
				continue
			}
			return req, nil, fmt.Errorf("import %s: retry: %w", kind, err)
		}
		req.ImportID = importID
		req.Rows = append(req.Rows, row)
		kept = append(kept, ref)
	}
	return req, kept, nil
}

// readHeldRow reads one held row as a row R and the import that held it.
func readHeldRow[R any](ctx context.Context, held HeldRowReader, tenantID tenant.ID, kind bulkimport.Kind, ref bulkimport.RowRef) (R, uuid.UUID, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	var zero R
	v, err := held.HeldRow(ctx, tenantID, ref.RowID)
	switch {
	case err != nil:
		return zero, uuid.Nil, err
	case v.Kind != kind:
		return zero, uuid.Nil, ErrHeldRowNotFound
	case !v.Open:
		return zero, uuid.Nil, ErrHeldRowClosed
	case v.Version != ref.Version:
		return zero, uuid.Nil, ErrHeldRowMoved
	}
	row, err := decodeHeldRow[R](v.Payload)
	return row, v.ImportID, err
}

// isStaleRow is a held row that is no longer there to retry: gone, closed, edited since or no longer a row.
func isStaleRow(err error) bool {
	return errors.Is(err, ErrHeldRowNotFound) || errors.Is(err, ErrHeldRowClosed) ||
		errors.Is(err, ErrHeldRowMoved) || errors.Is(err, ErrHeldPayloadInvalid)
}

// decodeHeldRow reads a held payload strictly into a row: an unknown member, or text that is no row, is
// [ErrHeldPayloadInvalid].
func decodeHeldRow[R any](payload json.RawMessage) (R, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	var row R
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&row); err != nil {
		return row, fmt.Errorf("%w: %w", ErrHeldPayloadInvalid, err)
	}
	return row, nil
}

// chunkIDs parses the company and the records a chunk made, as its event names them; what names the
// records in the error.
func chunkIDs(tenantID tenant.ID, what string, ids []string) (uuid.UUID, []uuid.UUID, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("tenant id: %w", err)
	}
	out := make([]uuid.UUID, 0, len(ids))
	for _, s := range ids {
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("%s %q: %w", what, s, err)
		}
		out = append(out, id)
	}
	return tid, out, nil
}

// storableKeys is keys without the ones no record can hold (blank, over-long, holding U+0000): such a key
// is its row's own problem (bulkimport.Triage), and the database must never be asked for it.
func storableKeys(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if bulkimport.SourceKeyCode(k) == "" {
			out = append(out, k)
		}
	}
	return out
}
