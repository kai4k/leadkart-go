package bulkimport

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
)

// The refusals of a retry of held rows (design 2026-12-12 §4.2.3), the same for every kind; the
// owning module's retry route answers each ([bulkimporthttp.RetryHandler]).
var (
	// ErrHeldRowNotFound is a row the Import inbox does not hold, or one of another kind, company or
	// import (a kind's retry never reveals another's rows): 404 [ErrCodeInboxRowNotFound]. The
	// held-row read answers it for a row it does not know.
	ErrHeldRowNotFound = errors.New("bulk import: no such held row of this kind")
	// ErrHeldRowClosed is a row resolved or dismissed already: 409 [ErrCodeInboxRowClosed].
	ErrHeldRowClosed = errors.New("bulk import: the held row is closed")
	// ErrHeldRowMoved is a row no longer at the version the caller read (an edit or dismissal won):
	// 409 [ErrCodeVersionConflict].
	ErrHeldRowMoved = errors.New("bulk import: the held row changed since it was read")
	// ErrHeldPayloadInvalid is a held payload that is no row of the kind, always a [*HeldPayloadError]
	// naming the member at fault: 422 [ErrCodeInboxPayloadInvalid].
	ErrHeldPayloadInvalid = errors.New("bulk import: the held row's payload is not a row of this kind")
	// ErrReleasedRowAbsent is a released row the read answers missing ([ErrHeldRowNotFound]), of
	// another kind or of another import. Inbox rows are never deleted and imports groups a release by
	// its kind and import, so this is a misbinding or an imports bug, never a person's doing: the release
	// fails closed (redelivered, then dead-lettered), never skipped ([ReadReleasedRows]). It does not
	// match [ErrHeldRowNotFound], so no subscriber can take it for a stale row.
	ErrReleasedRowAbsent = errors.New("bulk import: a released row is not the release's to land")
	// ErrReleaseOutsideCascade is a release of a kind outside its own cascade snapshot (the kinds the
	// retrying person could import): an imports bug widening authority. [ReadReleasedRows] refuses it
	// before reading a row; a redelivery cannot cure it, so the subscriber answers it NonRetryable.
	ErrReleaseOutsideCascade = errors.New("bulk import: a release of a kind outside its cascade")
)

// Problem codes of a kind's retry route (POST …/bulk/retry), beside the bulk codes.
const (
	ErrCodeInboxRowNotFound    = "inbox_row_not_found"   // 404 [ErrHeldRowNotFound]
	ErrCodeInboxRowClosed      = "inbox_row_closed"      // 409 [ErrHeldRowClosed]
	ErrCodeVersionConflict     = "version_conflict"      // 409 [ErrHeldRowMoved]
	ErrCodeInboxPayloadInvalid = "inbox_payload_invalid" // 422 [ErrHeldPayloadInvalid], errors naming the member
)

// The codes and field of a [*HeldPayloadError] beside the shared ones ([CodeInvalid]).
const (
	// CodeUnknownField is a payload member the kind's row does not have.
	CodeUnknownField = "unknown_field"
	// FieldPayload names the payload itself when no one member is at fault.
	FieldPayload = "payload"
)

// HeldPayloadError is [ErrHeldPayloadInvalid] naming the member at fault (never quoting U+0000) and
// its wire code.
type HeldPayloadError struct {
	Field string
	Code  string
}

func (e *HeldPayloadError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrHeldPayloadInvalid, e.Field, e.Code)
}

// Unwrap makes errors.Is(err, ErrHeldPayloadInvalid) match.
func (e *HeldPayloadError) Unwrap() error { return ErrHeldPayloadInvalid }

// HeldRowRead reads one held row of the company the caller closed over, through the imports module's
// held-row query (the module's HeldRowReader port). It answers [ErrHeldRowNotFound] only for a row the
// inbox does not hold: the imports query's not-found must reach the module as it (the bridge maps or
// wraps it). An unwired, placeholder or failing read answers any other error (an unbound reader its own
// ErrHeldRowReaderUnbound-style sentinel, never not-found): the route answers 500, and a release is
// redelivered rather than skipped. One row per call: a release of N rows reads N times (a batch read can
// be added beside it later without breaking callers). A func, so the kernel declares no port.
type HeldRowRead func(ctx context.Context, rowID uuid.UUID) (HeldRowView, error)

// HeldRows is the rows of a retry, read through the inbox and decoded: the import that held them
// (they land under it), each row and its reference (for [RetriedRows]) in the order asked, and, for a
// release, the rows left in the inbox.
type HeldRows[R any] struct { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	ImportID uuid.UUID
	Rows     []R
	Refs     []RowRef
	Skipped  []SkippedRow
}

// SkippedRow is a released row left in the inbox, and why: one of the held-row refusals.
type SkippedRow struct {
	Ref    RowRef
	Reason error
}

// ReadHeldRows reads the rows a person retries (the kind's retry route) into the chunk they land as,
// all or nothing: every row open, at the version asked, of kind and of one import, its payload a row R
// ([DecodeHeldRow]). The first that is not is the retry's refusal ([ErrHeldRowNotFound],
// [ErrHeldRowClosed], [ErrHeldRowMoved], [ErrHeldPayloadInvalid]); a read that fails otherwise is
// returned as it is.
func ReadHeldRows[R any](ctx context.Context, read HeldRowRead, kind Kind, refs []RowRef) (HeldRows[R], error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	if len(refs) == 0 {
		return HeldRows[R]{}, fmt.Errorf("bulk import %s: retry of no rows: %w", kind, ErrHeldRowNotFound)
	}
	return readHeld[R](ctx, read, kind, refs, false)
}

// ReadReleasedRows reads the rows a release names (imports.held_rows_released.v1, the cascade of a
// retry; owner decision D3) as [ReadHeldRows] does, except that a row a person made stale since the
// release (closed: dismissed or landed meanwhile, [ErrHeldRowClosed]; edited, [ErrHeldRowMoved]; or
// whose payload is no row R, [ErrHeldPayloadInvalid]) is skipped into Skipped (left for its person) and
// the rest land. A row the read answers missing, of another kind or of another import fails the
// release closed ([ErrReleasedRowAbsent]), as does a read that fails otherwise. With every row skipped,
// Rows is empty: the caller lands nothing and writes no chunk.
//
// A release re-checks no permission: its rows land as the event's snapshot, the actor who retried and
// the cascade kinds ([ParseKinds]) that person could import when the retry ran (a subscriber has no
// session to re-check against). The person's own retry route gated both at that moment. cascade is
// that snapshot, the release's own: a kind outside it is [ErrReleaseOutsideCascade] before any row is
// read (defence in depth against an imports bug widening authority).
func ReadReleasedRows[R any](ctx context.Context, read HeldRowRead, kind Kind, cascade []Kind, refs []RowRef) (HeldRows[R], error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	if !slices.Contains(cascade, kind) {
		return HeldRows[R]{}, fmt.Errorf("bulk import %s: release under cascade %v: %w", kind, cascade, ErrReleaseOutsideCascade)
	}
	return readHeld[R](ctx, read, kind, refs, true)
}

func readHeld[R any](ctx context.Context, read HeldRowRead, kind Kind, refs []RowRef, released bool) (HeldRows[R], error) { // arch-test:bare-any-generic — see HeldRows.
	var out HeldRows[R]
	if len(refs) > MaxRows {
		return HeldRows[R]{}, fmt.Errorf("bulk import %s: retry of %d rows, more than %d", kind, len(refs), MaxRows)
	}
	for _, ref := range refs {
		v, err := read(ctx, ref.RowID)
		if err != nil && !errors.Is(err, ErrHeldRowNotFound) {
			return HeldRows[R]{}, fmt.Errorf("bulk import %s: read held row %s: %w", kind, ref.RowID, err)
		}
		var row R
		refusal := err
		if refusal == nil {
			refusal = heldRefusal(v, kind, ref, out.ImportID)
		}
		if refusal == nil {
			row, refusal = DecodeHeldRow[R](v.Payload)
		}
		if refusal != nil {
			switch {
			case !released:
				return HeldRows[R]{}, fmt.Errorf("bulk import %s: retry of row %s: %w", kind, ref.RowID, refusal)
			case errors.Is(refusal, ErrHeldRowNotFound): // its text only: the not-found leaves the chain
				return HeldRows[R]{}, fmt.Errorf("bulk import %s: release of row %s: %w: %s", kind, ref.RowID, ErrReleasedRowAbsent, refusal.Error())
			}
			out.Skipped = append(out.Skipped, SkippedRow{Ref: ref, Reason: refusal})
			continue
		}
		out.ImportID = v.ImportID
		out.Rows = append(out.Rows, row)
		out.Refs = append(out.Refs, ref)
	}
	return out, nil
}

// heldRefusal is why v may not land as the row ref names for a retry of kind whose rows so far are of
// importID (zero: none yet), or nil.
func heldRefusal(v HeldRowView, kind Kind, ref RowRef, importID uuid.UUID) error {
	switch {
	case v.Kind != kind:
		return ErrHeldRowNotFound
	case importID != uuid.Nil && v.ImportID != importID:
		return fmt.Errorf("the rows are of two imports: %w", ErrHeldRowNotFound)
	case !v.Open:
		return ErrHeldRowClosed
	case v.Version != ref.Version:
		return ErrHeldRowMoved
	}
	return nil
}

// DecodeHeldRow decodes a held payload strictly into the kind's row R: exactly one JSON object (null
// is none), no member R does not have, every member of R's type. Member names are matched exactly
// (case-sensitive, unlike encoding/json): a held payload is the row as marshalled, with its canonical
// names. Otherwise it is a [*HeldPayloadError]: the first unknown member by name ([CodeUnknownField]),
// the member of the wrong type ([CodeInvalid]), or the payload ([FieldPayload], [CodeInvalid]).
func DecodeHeldRow[R any](payload json.RawMessage) (R, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded into.
	var row R
	if !bytes.HasPrefix(bytes.TrimLeft(payload, " \t\r\n"), []byte("{")) {
		return row, &HeldPayloadError{Field: FieldPayload, Code: CodeInvalid}
	}
	members := rowMembers(reflect.TypeFor[R](), map[string]bool{})
	if f := unknownMember(payload, members); f != "" {
		return row, &HeldPayloadError{Field: f, Code: CodeUnknownField}
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	err := dec.Decode(&row)
	if err == nil {
		if _, extra := dec.Token(); errors.Is(extra, io.EOF) {
			return row, nil
		}
		return row, &HeldPayloadError{Field: FieldPayload, Code: CodeInvalid}
	}
	if typed, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return row, &HeldPayloadError{Field: memberOf(typed.Field, members), Code: CodeInvalid}
	}
	return row, &HeldPayloadError{Field: FieldPayload, Code: CodeInvalid}
}

// memberOf is the payload's member a decode error's field path names: its first segment that is a
// member of the row (encoding/json prefixes an embedded struct's type name); [FieldPayload] when none is.
func memberOf(path string, members map[string]bool) string {
	for seg := range strings.SplitSeq(path, ".") {
		if members[seg] {
			return seg
		}
	}
	return FieldPayload
}

// rowMembers collects the JSON member names of a row struct, its embedded structs' (by value or by
// pointer) included.
func rowMembers(t reflect.Type, into map[string]bool) map[string]bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return into
	}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-" || !f.IsExported() && !f.Anonymous:
		case f.Anonymous && name == "":
			rowMembers(f.Type, into)
		case name == "":
			into[f.Name] = true
		default:
			into[name] = true
		}
	}
	return into
}

// unknownMember is the first (by name) member of the payload object the row does not have, its U+0000
// removed (an answer never quotes one; [FieldPayload] when nothing is left); "" when there is none or
// the payload is no object.
func unknownMember(payload json.RawMessage, members map[string]bool) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(payload, &obj) != nil {
		return ""
	}
	var unknown []string
	for k := range obj {
		if !members[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	if f := withoutNUL(slices.Min(unknown)); f != "" {
		return f
	}
	return FieldPayload
}

// RetriedRows is how each retried row landed, as the chunk event states it ([ChunkFacts.Retried]):
// refs and out are in the same order. The inbox applies a row still to fix only at the version the
// retry read (a later edit or dismissal wins).
func RetriedRows(refs []RowRef, out []Landed) []RetriedRow {
	rows := make([]RetriedRow, len(refs))
	for i, ref := range refs {
		rows[i] = RetriedRow{RowID: ref.RowID, Version: ref.Version, State: out[i].State,
			Reasons: out[i].Reasons, WaitingFor: WaitingFor(out[i].Reasons)}
	}
	return rows
}

// ReleasedChunkID is the chunk a release of kind's rows of importID lands as: derived from the release
// id, so a redelivered imports.held_rows_released.v1 is the same chunk to the import log (design
// §4.2.3). Never change the derivation: a change makes a redelivery after a deploy a new chunk.
func ReleasedChunkID(releaseID uuid.UUID, kind Kind, importID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(releaseID, []byte(string(kind)+importID.String()))
}

// ParseKinds is the kinds names name that are [Kinds], in their order; the rest are dropped (a
// release's cascade kinds, as the event carries them: the snapshot of the kinds the retrying person
// could import, never re-checked; see [ReadReleasedRows]).
func ParseKinds(names []string) []Kind {
	var out []Kind
	for _, n := range names {
		if k, ok := ParseKind(n); ok {
			out = append(out, k)
		}
	}
	return out
}
