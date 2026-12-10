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

// LandRows is a retry of held rows of one kind and one import from the Import inbox: the rows'
// payloads (each the kind's row as JSON), landed under the import that held them, by Actor.
// FileName is that import's file, as its log line names it.
type LandRows struct {
	TenantID tenant.ID
	Actor    bulkimport.Actor
	Kind     bulkimport.Kind
	ImportID uuid.UUID
	FileName string
	Payloads []json.RawMessage
}

// RowLander lands retried rows of one kind through that kind's own import handler in its retry mode
// (bound in cmd/internal/bridges): inside the caller's transaction, holding nothing, one retry chunk
// event per call. It answers every row's outcome in payload order. A payload that is not the kind's
// row is [ErrPayloadInvalid] (a [*PayloadError] naming the member); a key or a record another
// transaction took meanwhile is bulkimport.ErrConflict, and the caller's transaction must roll back.
type RowLander interface {
	Land(ctx context.Context, in LandRows) ([]bulkimport.Landed, error)
}

// ErrPayloadInvalid is a retried payload that is not the kind's row: it does not decode strictly
// into the row, or it changes the row's source key.
var ErrPayloadInvalid = errors.New("imports: the payload is not the kind's row")

// The codes of a [*PayloadError] beside the shared ones (required, too_long, invalid_characters,
// invalid).
const (
	// CodeNotEditable: the edit changes the row's source key (ADR 0081: a valid key is never edited).
	CodeNotEditable = "not_editable"
	// CodeUnknownField: the payload carries a member the kind's row does not have.
	CodeUnknownField = "unknown_field"
)

// FieldPayload names the payload itself in a [*PayloadError] when no one member is at fault.
const FieldPayload = "payload"

// PayloadError is [ErrPayloadInvalid] naming the member at fault and why (its wire code).
type PayloadError struct {
	Field string
	Code  string
}

func (e *PayloadError) Error() string {
	return fmt.Sprintf("%s: %s: %s", ErrPayloadInvalid, e.Field, e.Code)
}

// Unwrap makes errors.Is(err, ErrPayloadInvalid) match.
func (e *PayloadError) Unwrap() error { return ErrPayloadInvalid }

// DecodePayloads decodes each payload strictly into the kind's row R: exactly one JSON object, no
// member R does not have, every member of R's type. The first that fails is a [*PayloadError].
//
// arch-test:exported-for-wiring — cmd/internal/bridges binds each kind's lander over it.
func DecodePayloads[R any](payloads []json.RawMessage) ([]R, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only decoded.
	members := map[string]bool{}
	rowMembers(reflect.TypeFor[R](), members)
	out := make([]R, len(payloads))
	for i, p := range payloads {
		if err := decodeStrict(p, members, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rowMembers collects the JSON member names of a row struct (its embedded structs included).
func rowMembers(t reflect.Type, into map[string]bool) {
	if t.Kind() != reflect.Struct {
		return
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
}

func decodeStrict(payload json.RawMessage, members map[string]bool, v any) error {
	if f := unknownMember(payload, members); f != "" {
		return &PayloadError{Field: f, Code: CodeUnknownField}
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
			return &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
		}
		return nil
	}
	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && typeErr.Field != "" {
		return &PayloadError{Field: typeErr.Field, Code: bulkimport.CodeInvalid}
	}
	return &PayloadError{Field: FieldPayload, Code: bulkimport.CodeInvalid}
}

// unknownMember is the first (in name order) member of the payload object the row does not have, its
// U+0000 removed (an answer never quotes one); "" when there is none or the payload is no object.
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
	if f := strings.ReplaceAll(slices.Min(unknown), "\x00", ""); f != "" {
		return f
	}
	return FieldPayload
}
