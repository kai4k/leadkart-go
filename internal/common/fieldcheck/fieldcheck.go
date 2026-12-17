// Package fieldcheck holds the small checks every money and document aggregate constructor repeats: a UUID
// identity, a bounded one-line text, a positive amount, and the calendar date a `date` column stores. It carries
// no state; each caller passes its own sentinel, so a refusal still matches the aggregate's ErrInvalid.
package fieldcheck

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrInvalid is the sentinel of a value one of these checks refuses when the caller names no sentinel of its own
// (a nil base). Each aggregate passes its own ErrInvalid, so a refusal matches the aggregate's.
var ErrInvalid = errors.New("fieldcheck: invalid")

// Or returns base, or [ErrInvalid] when base is nil: the sentinel a check answers with.
func Or(base error) error {
	if base == nil {
		return ErrInvalid
	}
	return base
}

// Error is a refusal of one field: Field is its wire name and Code a stable code a port answers as errors[Field] =
// [Code] (required, too_long, too_small, invalid_id, invalid, ...). It matches the caller's sentinel (and a textlimit
// refusal it carries) through errors.Is, and its message is the sentinel's followed by the detail.
type Error struct {
	Field, Code string
	base        error
	cause       error
	detail      string
}

// Error is the sentinel's message, then the detail.
func (e *Error) Error() string { return e.base.Error() + ": " + e.detail }

// Unwrap is the sentinel and, for a text past its limit, the textlimit refusal.
func (e *Error) Unwrap() []error {
	if e.cause != nil {
		return []error{e.base, e.cause}
	}
	return []error{e.base}
}

// Invalid is a refusal of field with code, matching base ([ErrInvalid] when nil); the detail is format with args.
func Invalid(base error, field, code, format string, args ...any) error {
	return &Error{Field: field, Code: code, base: Or(base), detail: fmt.Sprintf(format, args...)}
}

// Of is the field refusal err carries, if any.
func Of(err error) (*Error, bool) { return errors.AsType[*Error](err) }

// UUID refuses a value that is not a UUID.
func UUID(base error, name, val string) error {
	if _, err := uuid.Parse(strings.TrimSpace(val)); err != nil {
		return Invalid(base, name, "invalid_id", "%s must be a uuid", name)
	}
	return nil
}

// Text trims s and checks it holds between 1 (or 0 when optional) and max characters. It returns the trimmed text.
func Text(base error, name, s string, maxChars int, optional bool) (string, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		if optional {
			return "", nil
		}
		return "", Invalid(base, name, "required", "%s required", name)
	}
	if err := textlimit.Chars(name, t, maxChars); err != nil {
		code := "too_long"
		if errors.Is(err, textlimit.ErrInvalidCharacters) {
			code = "invalid_characters"
		}
		return "", &Error{Field: name, Code: code, base: Or(base), cause: err, detail: err.Error()}
	}
	return t, nil
}

// Positive refuses a zero or negative amount or quantity.
func Positive(base error, name string, v int64) error {
	if v <= 0 {
		return Invalid(base, name, "too_small", "%s must be > 0 (got %d)", name, v)
	}
	return nil
}

// CalendarDate is t's wall-clock date at midnight UTC (the storage of a `date`).
func CalendarDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
