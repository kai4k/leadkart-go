// Package validate holds the small checks every Purchase aggregate constructor repeats: a UUID
// identity, a bounded one-line text, a non-negative amount. It carries no state; each caller passes
// its own sentinel, so a refusal still matches the aggregate's ErrInvalid.
package validate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrInvalid is the sentinel of a value one of these checks refuses when the caller names no sentinel of
// its own (a nil base). Each aggregate passes its own ErrInvalid, so a refusal matches the aggregate's.
var ErrInvalid = errors.New("validate: invalid")

func orDefault(base error) error {
	if base == nil {
		return ErrInvalid
	}
	return base
}

// UUID refuses a value that is not a UUID.
func UUID(base error, name, val string) error {
	base = orDefault(base)
	if _, err := uuid.Parse(strings.TrimSpace(val)); err != nil {
		return fmt.Errorf("%w: %s must be a uuid", base, name)
	}
	return nil
}

// Text trims s and checks it holds between 1 (or 0 when optional) and max characters. It returns
// the trimmed text.
func Text(base error, name, s string, maxChars int, optional bool) (string, error) {
	base = orDefault(base)
	t := strings.TrimSpace(s)
	if t == "" {
		if optional {
			return "", nil
		}
		return "", fmt.Errorf("%w: %s required", base, name)
	}
	if err := textlimit.Chars(name, t, maxChars); err != nil {
		return "", fmt.Errorf("%w: %w", base, err)
	}
	return t, nil
}

// NonNegative refuses a negative amount or quantity.
func NonNegative(base error, name string, v int64) error {
	base = orDefault(base)
	if v < 0 {
		return fmt.Errorf("%w: %s must be >= 0 (got %d)", base, name, v)
	}
	return nil
}

// Positive refuses a zero or negative amount or quantity.
func Positive(base error, name string, v int64) error {
	base = orDefault(base)
	if v <= 0 {
		return fmt.Errorf("%w: %s must be > 0 (got %d)", base, name, v)
	}
	return nil
}
