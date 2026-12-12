package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The refusals of a retry of a held row (design 2026-12-12 §4.2.3). The port maps them: 404
// inbox_row_not_found, 409 inbox_row_closed, 409 version_conflict, 422 inbox_payload_invalid.
var (
	// ErrHeldRowNotFound is a row the inbox does not hold, or one of another kind.
	ErrHeldRowNotFound = errors.New("orders import retry: no such held row")
	// ErrHeldRowClosed is a row that left the inbox (resolved or dismissed).
	ErrHeldRowClosed = errors.New("orders import retry: the held row is closed")
	// ErrHeldRowMoved is a row edited since the caller read it (another version).
	ErrHeldRowMoved = errors.New("orders import retry: the held row is at another version")
	// ErrHeldPayloadInvalid is a payload that is not the kind's row: it does not decode strictly. It is
	// a [*PayloadError] naming the member.
	ErrHeldPayloadInvalid = errors.New("orders import retry: the payload is not the kind's row")
)

// PayloadError is [ErrHeldPayloadInvalid] naming the member at fault and why (its wire code).
type PayloadError struct {
	Field string
	Code  string
}

// Error describes the refusal.
func (e *PayloadError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrHeldPayloadInvalid, e.Field, e.Code)
}

// Unwrap makes errors.Is(err, ErrHeldPayloadInvalid) match.
func (e *PayloadError) Unwrap() error { return ErrHeldPayloadInvalid }

// heldRows is the rows of a retry, read through the inbox: the import that held them (a retried row
// lands under it), the rows decoded strictly, and each one's reference for the chunk event.
type heldRows[R any] struct { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	importID uuid.UUID
	rows     []R
	refs     []bulkimport.RowRef
}

// readHeldRows reads each of retry's rows of kind through reader and decodes its payload into R,
// strictly. A row that is missing, of another kind, closed, at another version than the caller read or
// not the kind's row is refused (the sentinels above); the rows must belong to one import. With released
// (the cascade's rows, not one person's) such a row is left in the inbox for its person instead: the
// others land.
func readHeldRows[R any](ctx context.Context, reader HeldRowReader, tid tenant.ID, kind bulkimport.Kind, retry *bulkimport.RetryOf, released bool) (heldRows[R], error) { // arch-test:bare-any-generic — see heldRows.
	var out heldRows[R]
	for _, ref := range retry.Rows {
		v, err := reader.HeldRow(ctx, tid, ref.RowID)
		if released && (errors.Is(err, ErrHeldRowNotFound) || err == nil && (v.Kind != kind || !v.Open || v.Version != ref.Version)) {
			continue
		}
		switch {
		case errors.Is(err, ErrHeldRowNotFound):
			return heldRows[R]{}, err
		case err != nil:
			return heldRows[R]{}, fmt.Errorf("orders import retry: read the held row: %w", err)
		case v.Kind != kind:
			return heldRows[R]{}, ErrHeldRowNotFound
		case !v.Open:
			return heldRows[R]{}, ErrHeldRowClosed
		case v.Version != ref.Version:
			return heldRows[R]{}, ErrHeldRowMoved
		case out.rows != nil && v.ImportID != out.importID:
			return heldRows[R]{}, errors.New("orders import retry: rows of two imports in one retry")
		}
		var row R
		if err := decodeStrict(v.Payload, &row); err != nil {
			if released {
				continue
			}
			return heldRows[R]{}, err
		}
		out.importID = v.ImportID
		out.rows = append(out.rows, row)
		out.refs = append(out.refs, ref)
	}
	return out, nil
}

// FieldPayload names the payload itself when no one member is at fault.
const FieldPayload = "payload"

// decodeStrict decodes one JSON object into v, refusing an unknown member, a value of the wrong type
// and anything after the object.
func decodeStrict(payload json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
			return &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
		}
		return nil
	}
	if typed, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && typed.Field != "" {
		return &PayloadError{Field: typed.Field, Code: bulkimport.CodeInvalid}
	}
	return &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
}

// retriedRows is each retried row's outcome as the chunk event states it, at the version read.
func retriedRows(refs []bulkimport.RowRef, rows []bulkimport.Landed) []bulkimport.RetriedRow {
	out := make([]bulkimport.RetriedRow, len(refs))
	for i, ref := range refs {
		out[i] = bulkimport.RetriedRow{RowID: ref.RowID, Version: ref.Version, State: rows[i].State,
			Reasons: rows[i].Reasons, WaitingFor: bulkimport.WaitingFor(rows[i].Reasons)}
	}
	return out
}
