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

// UUID refuses a value that is not a UUID.
func UUID(base error, name, val string) error {
	if _, err := uuid.Parse(strings.TrimSpace(val)); err != nil {
		return fmt.Errorf("%w: %s must be a uuid", Or(base), name)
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
		return "", fmt.Errorf("%w: %s required", Or(base), name)
	}
	if err := textlimit.Chars(name, t, maxChars); err != nil {
		return "", fmt.Errorf("%w: %w", Or(base), err)
	}
	return t, nil
}

// Positive refuses a zero or negative amount or quantity.
func Positive(base error, name string, v int64) error {
	if v <= 0 {
		return fmt.Errorf("%w: %s must be > 0 (got %d)", Or(base), name, v)
	}
	return nil
}

// CalendarDate is t's wall-clock date at midnight UTC (the storage of a `date`).
func CalendarDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
