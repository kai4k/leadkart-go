package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// retryFileName is the file a retry names: the held row's import named its own when it was held.
const retryFileName = "Import inbox"

// RetryReleasedCommand retries the rows a release names (design 2026-12-12 §4.2.3): rows of one kind
// and one import, each at the version the inbox read, landed as one chunk under ChunkID, a
// deterministic id so a redelivered event is the same chunk to the import log. The rows themselves are
// read again from the inbox, not taken from the event. CascadeKinds are the release's own snapshot of
// the kinds the retrying person could import.
type RetryReleasedCommand struct {
	TenantID     tenant.ID
	Actor        bulkimport.Actor
	ImportID     uuid.UUID
	ChunkID      uuid.UUID
	CascadeKinds []bulkimport.Kind
	Rows         []bulkimport.RowRef
}

// RetryReleasedResult is what a release did: the chunk it landed (empty when every row was left in the
// inbox) and the rows it left there, and why.
type RetryReleasedResult struct {
	Landed  bulkimport.LandingResult
	Skipped []bulkimport.SkippedRow
}

// heldRead binds the module's held-row reader to the company, as the kernel's read.
func heldRead(reader HeldRowReader, tid tenant.ID) bulkimport.HeldRowRead {
	return func(ctx context.Context, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
		return reader.HeldRow(ctx, tid, rowID)
	}
}

// retryHeld is the one retry of held rows of any catalogue kind: read them through the inbox (all or
// nothing, strict: [bulkimport.ReadHeldRows]) and land them under the import that held them, through
// land, in retry mode.
func retryHeld[R bulkimport.Keyed](ctx context.Context, reader HeldRowReader, tid tenant.ID, kind bulkimport.Kind, retry *bulkimport.RetryOf,
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error),
) (bulkimport.LandingResult, error) {
	held, err := bulkimport.ReadHeldRows[R](ctx, heldRead(reader, tid), kind, retry.Rows)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	return land(ctx, bulkimport.LandingRequest[R]{ImportID: held.ImportID, FileName: retryFileName, Rows: held.Rows},
		&bulkimport.RetryOf{Rows: held.Refs, CascadeKinds: retry.CascadeKinds}, uuid.Nil)
}

// retryReleased lands the rows a release names as one retry chunk of their import. Each row is read
// again: a row a person made stale since the release (closed, edited, or whose payload is no row) is
// left in the inbox and the rest land; a row that is not the release's, or a kind outside its cascade,
// fails closed ([bulkimport.ReadReleasedRows]). With nothing left to land it returns before any
// transaction.
func retryReleased[R bulkimport.Keyed](ctx context.Context, reader HeldRowReader, kind bulkimport.Kind, cmd RetryReleasedCommand,
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error),
) (RetryReleasedResult, error) {
	held, err := bulkimport.ReadReleasedRows[R](ctx, heldRead(reader, cmd.TenantID), kind, cmd.CascadeKinds, cmd.Rows)
	if err != nil {
		return RetryReleasedResult{}, err
	}
	if len(held.Rows) == 0 {
		return RetryReleasedResult{Skipped: held.Skipped}, nil
	}
	if held.ImportID != cmd.ImportID {
		return RetryReleasedResult{}, fmt.Errorf("retry released %s: %w", kind, errors.Join(bulkimport.ErrReleasedRowAbsent, errors.New("rows of another import")))
	}
	res, err := land(ctx, bulkimport.LandingRequest[R]{ImportID: held.ImportID, FileName: retryFileName, Rows: held.Rows},
		&bulkimport.RetryOf{Rows: held.Refs, CascadeKinds: cmd.CascadeKinds}, cmd.ChunkID)
	if err != nil {
		return RetryReleasedResult{}, err
	}
	return RetryReleasedResult{Landed: res, Skipped: held.Skipped}, nil
}
