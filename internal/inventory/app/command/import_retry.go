package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The refusals of a retry (design 2026-12-12 §4.2.3), each its own HTTP answer.
var (
	// ErrInboxRowNotFound: no held row of this company and kind has that id.
	ErrInboxRowNotFound = errors.New("inventory: held row not found")
	// ErrInboxRowClosed: the row is resolved or dismissed already.
	ErrInboxRowClosed = errors.New("inventory: held row is closed")
	// ErrVersionConflict: the row changed since the caller read it.
	ErrVersionConflict = errors.New("inventory: held row changed since it was read")
	// ErrInboxPayloadInvalid: the held payload is not the kind's row (a [*PayloadError] names the member).
	ErrInboxPayloadInvalid = errors.New("inventory: the held payload is not the kind's row")
)

// The codes of a [*PayloadError] beside the shared ones.
const (
	// payloadUnknownField: the payload carries a member the kind's row does not have.
	payloadUnknownField = "unknown_field"
	// payloadNotEditable: the payload changes the row's source key.
	payloadNotEditable = "not_editable"
	// payloadField names the payload itself when no one member is at fault.
	payloadField = "payload"
)

// PayloadError is [ErrInboxPayloadInvalid] naming the member at fault and why (its wire code).
type PayloadError struct {
	Field string
	Code  string
}

func (e *PayloadError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrInboxPayloadInvalid, e.Field, e.Code)
}

// Unwrap makes errors.Is(err, ErrInboxPayloadInvalid) match.
func (e *PayloadError) Unwrap() error { return ErrInboxPayloadInvalid }

// retryFileName is the file a retry names: the held row's import named its own when it was held.
const retryFileName = "Import inbox"

// RetryHeldCommand retries one held row of kind at the version the caller read: the row lands again
// under the import that held it, in this module's own transaction. CascadeKinds are the kinds the
// caller may import (the cascade of rows waiting on what this lands keeps to them).
type RetryHeldCommand struct {
	TenantID     tenant.ID
	Actor        bulkimport.Actor
	RowID        uuid.UUID
	Version      int64
	CascadeKinds []bulkimport.Kind
	CommandID    uuid.UUID
}

// RetryHeldResult is a retry's answer: the import that held the row and how the row landed.
type RetryHeldResult struct {
	ImportID uuid.UUID
	RowID    uuid.UUID
	Row      bulkimport.Landed
}

// ReleasedRow is a held row the cascade releases: at the version the inbox read, with its payload.
type ReleasedRow struct {
	RowID   uuid.UUID
	Version int64
	Payload json.RawMessage
}

// RetryReleasedCommand retries rows the cascade released (design 2026-12-12 §4.2.3): rows of one kind
// and one import, landed as one chunk under ChunkID, a deterministic id so a redelivered event is the
// same chunk to the import log.
type RetryReleasedCommand struct {
	TenantID     tenant.ID
	Actor        bulkimport.Actor
	ImportID     uuid.UUID
	ChunkID      uuid.UUID
	CascadeKinds []bulkimport.Kind
	Rows         []ReleasedRow
}

// retryHeld is the one retry of a held row of any catalogue kind: read it, check it is the caller's to
// retry, decode its payload strictly into the kind's row and land that row in retry mode through land.
func retryHeld[R bulkimport.Keyed](ctx context.Context, reader HeldRowReader, kind bulkimport.Kind, cmd RetryHeldCommand,
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf) (bulkimport.LandingResult, error),
) (RetryHeldResult, error) {
	if reader == nil {
		return RetryHeldResult{}, errors.New("inventory: the retry of held rows is not wired")
	}
	held, err := reader.HeldRow(ctx, cmd.TenantID, cmd.RowID)
	if err != nil {
		return RetryHeldResult{}, err
	}
	switch {
	case held.Kind != kind:
		return RetryHeldResult{}, ErrInboxRowNotFound
	case !held.Open:
		return RetryHeldResult{}, ErrInboxRowClosed
	case held.Version != cmd.Version:
		return RetryHeldResult{}, ErrVersionConflict
	}
	rows, err := decodeRows[R]([]json.RawMessage{held.Payload})
	if err != nil {
		return RetryHeldResult{}, err
	}
	if rows[0].SourceKey() != held.SourceKey {
		return RetryHeldResult{}, &PayloadError{Field: bulkimport.FieldSourceKey, Code: payloadNotEditable}
	}
	res, err := land(ctx, bulkimport.LandingRequest[R]{ImportID: held.ImportID, FileName: retryFileName, Rows: rows},
		&bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: held.RowID, Version: held.Version}}, CascadeKinds: cmd.CascadeKinds})
	if err != nil {
		return RetryHeldResult{}, err
	}
	if len(res.Rows) != 1 {
		return RetryHeldResult{}, fmt.Errorf("retry %s: %d outcomes for one row", kind, len(res.Rows))
	}
	return RetryHeldResult{ImportID: held.ImportID, RowID: held.RowID, Row: res.Rows[0]}, nil
}

// retryReleased lands the rows the cascade released as one retry chunk of their import.
func retryReleased[R bulkimport.Keyed](ctx context.Context, cmd RetryReleasedCommand,
	land func(ctx context.Context, req bulkimport.LandingRequest[R], retry *bulkimport.RetryOf, chunkID uuid.UUID) (bulkimport.LandingResult, error),
) (bulkimport.LandingResult, error) {
	payloads := make([]json.RawMessage, len(cmd.Rows))
	refs := make([]bulkimport.RowRef, len(cmd.Rows))
	for i, r := range cmd.Rows {
		payloads[i], refs[i] = r.Payload, bulkimport.RowRef{RowID: r.RowID, Version: r.Version}
	}
	rows, err := decodeRows[R](payloads)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	return land(ctx, bulkimport.LandingRequest[R]{ImportID: cmd.ImportID, FileName: retryFileName, Rows: rows},
		&bulkimport.RetryOf{Rows: refs, CascadeKinds: cmd.CascadeKinds}, cmd.ChunkID)
}

// decodeRows decodes each payload strictly into the kind's row R: exactly one JSON object, no member R
// does not have, every member of R's type. The first that fails is a [*PayloadError].
func decodeRows[R any](payloads []json.RawMessage) ([]R, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded.
	out := make([]R, len(payloads))
	for i, p := range payloads {
		dec := json.NewDecoder(bytes.NewReader(p))
		dec.DisallowUnknownFields()
		err := dec.Decode(&out[i])
		if err == nil {
			if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
				return nil, &PayloadError{Field: payloadField, Code: bulkimport.CodeInvalid}
			}
			continue
		}
		if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && typeErr.Field != "" {
			return nil, &PayloadError{Field: typeErr.Field, Code: bulkimport.CodeInvalid}
		}
		if name, ok := unknownMember[R](p); ok {
			return nil, &PayloadError{Field: name, Code: payloadUnknownField}
		}
		return nil, &PayloadError{Field: payloadField, Code: bulkimport.CodeInvalid}
	}
	return out, nil
}

// unknownMember is the first member (in name order) of the JSON object p that R has no field for.
func unknownMember[R any](p json.RawMessage) (string, bool) { // arch-test:bare-any-generic — R is a kind's row DTO; only its field names are read.
	var members map[string]json.RawMessage
	if json.Unmarshal(p, &members) != nil {
		return "", false
	}
	known := map[string]bool{}
	for f := range reflect.TypeFor[R]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		known[strings.ToLower(name)] = true
	}
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !known[strings.ToLower(name)] {
			return name, true
		}
	}
	return "", false
}
