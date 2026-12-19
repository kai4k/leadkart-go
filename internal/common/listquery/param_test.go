package listquery_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// A fraction of a second is at most milliseconds (what Date.toISOString writes), so it cannot carry a
// phone number.
func TestInstant_CapsTheFraction(t *testing.T) {
	t.Parallel()
	p := listquery.Instant()
	for _, v := range []string{
		"2026-12-19T10:30:00Z", "2026-12-19T10:30:00.123Z", "2026-12-19T10:30:00.1+05:30",
	} {
		if !p.Accepts(v) {
			t.Errorf("%q refused", v)
		}
	}
	for _, v := range []string{
		"2026-12-19T10:30:00.9876543210Z", "2026-12-19T10:30:00.1234Z", "2026-12-19T10:30:00,123Z",
		"2026-12-19T1:30:00Z",
	} {
		if p.Accepts(v) {
			t.Errorf("%q accepted", v)
		}
	}
}
