package pgconv_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
)

var fixedNow = time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)

// The keyset sentinels are valid infinities: an ascending first page compares every (date, id) row
// greater than -infinity, and a strict less-than +infinity keeps every real date.
func TestPgDateSentinels(t *testing.T) {
	t.Parallel()
	if got := pgconv.PgDateBeforeAll(); !got.Valid || got.InfinityModifier.String() != "-infinity" {
		t.Fatalf("PgDateBeforeAll() = %+v, want a valid -infinity", got)
	}
	if got := pgconv.PgDateAfterAll(); !got.Valid || got.InfinityModifier.String() != "infinity" {
		t.Fatalf("PgDateAfterAll() = %+v, want a valid infinity", got)
	}
}

// ParseUUID is the adapters' one "string id to a Valid pgtype.UUID" step; a malformed id is an
// error naming what it was, never a silent NULL.
func TestParseUUID(t *testing.T) {
	t.Parallel()
	want := uuid.MustParse("01923400-0000-7000-8000-aaaaaaaa0001")
	got, err := pgconv.ParseUUID("tenant id", want.String())
	if err != nil || !got.Valid || got.Bytes != want {
		t.Fatalf("ParseUUID(valid) = %+v, %v", got, err)
	}
	if _, err := pgconv.ParseUUID("lead id", "not-a-uuid"); err == nil || !strings.Contains(err.Error(), "lead id") {
		t.Fatalf("ParseUUID(bad) error = %v, want one naming the lead id", err)
	}
}

// ParseUUIDs parses a whole list or nothing: one malformed id is the error, named.
func TestParseUUIDs(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	got, err := pgconv.ParseUUIDs("member id", []string{a.String(), b.String()})
	if err != nil || len(got) != 2 || got[0].Bytes != a || got[1].Bytes != b {
		t.Fatalf("ParseUUIDs(valid) = %+v, %v", got, err)
	}
	if got, err := pgconv.ParseUUIDs("member id", nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("ParseUUIDs(nil) = %+v, %v; want an empty, non-nil array argument", got, err)
	}
	if _, err := pgconv.ParseUUIDs("member id", []string{a.String(), "x"}); err == nil || !strings.Contains(err.Error(), "member id") {
		t.Fatalf("ParseUUIDs(bad) error = %v", err)
	}
}

// A zero filter is NULL, never "", or `WHERE col = ”` would empty every unfiltered CRM and
// inventory listing. PtrIf differs: a known zero (a free-goods purchase price) is a value.
func TestNullableArguments(t *testing.T) {
	t.Parallel()
	if got := pgconv.ZeroToNil(""); got != nil {
		t.Fatalf("ZeroToNil(\"\"): want nil, got %q", *got)
	}
	if got := pgconv.ZeroToNil(0); got != nil {
		t.Fatalf("ZeroToNil(0): want nil, got %d", *got)
	}
	if got := pgconv.ZeroToNil("contacted"); got == nil || *got != "contacted" {
		t.Fatalf("ZeroToNil(\"contacted\"): got %v", got)
	}
	if got := pgconv.PtrIf(int64(0), true); got == nil || *got != 0 {
		t.Fatalf("PtrIf(0, true): want &0, got %v", got)
	}
	if got := pgconv.PtrIf(int64(5), false); got != nil {
		t.Fatalf("PtrIf(5, false): want nil, got %d", *got)
	}
}

// uuid.Nil is a real value to PgUUID and NULL to PgUUIDOrNull; the round trip goes through
// UUIDFromPg so the test never names pgtype (arch canon).
func TestPgUUID(t *testing.T) {
	t.Parallel()
	if p := pgconv.PgUUID(uuid.Nil); !p.Valid {
		t.Fatal("PgUUID(Nil): want Valid=true")
	}
	if p := pgconv.PgUUIDOrNull(uuid.Nil); p.Valid {
		t.Fatal("PgUUIDOrNull(Nil): want Valid=false")
	}
	id := uuid.New()
	if got := pgconv.UUIDFromPg(pgconv.PgUUIDOrNull(id)); got != id {
		t.Fatalf("PgUUIDOrNull→UUIDFromPg round-trip: want %s, got %s", id, got)
	}
}

// TestTimestampRoundTrip exercises both directions without constructing a
// pgtype value in the test: PgTimestamp(zero) is NULL, which TimeFromPg
// reads back as the zero time; a real time round-trips UTC-normalised.
func TestTimestampRoundTrip(t *testing.T) {
	t.Parallel()
	if got := pgconv.TimeFromPg(pgconv.PgTimestamp(time.Time{})); !got.IsZero() {
		t.Fatalf("PgTimestamp(zero)→TimeFromPg: want zero, got %v", got)
	}
	if got := pgconv.TimeFromPg(pgconv.PgTimestamp(fixedNow)); !got.Equal(fixedNow) {
		t.Fatalf("PgTimestamp(now)→TimeFromPg: want %v, got %v", fixedNow, got)
	}
	// Required timestamps are always Valid even at the zero value.
	if got := pgconv.TimeFromPg(pgconv.PgRequiredTimestamp(time.Time{})); !got.IsZero() {
		t.Fatalf("PgRequiredTimestamp(zero)→TimeFromPg: want zero, got %v", got)
	}
}
