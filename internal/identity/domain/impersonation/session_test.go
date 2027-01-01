package impersonation_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"strings"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func TestNewSession_RejectsShortReason(t *testing.T) {
	t.Parallel()
	_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "short", 0, fixedNow)
	if err == nil {
		t.Fatal("expected error on short reason")
	}
}

func TestNewSession_RejectsExcessiveDuration(t *testing.T) {
	t.Parallel()
	_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1",
		"diagnostic: investigating tenant outage 2026-05-07",
		5*time.Hour, fixedNow)
	if err == nil {
		t.Fatal("expected error on duration > 4h")
	}
}

func TestNewSession_AppliesDefaultDuration(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	s, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1",
		"diagnostic: legitimate audit reason here",
		0, now)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	want := now.Add(impersonation.DefaultDuration)
	if !s.ExpiresAt().Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", s.ExpiresAt(), want)
	}
}

// nonUTCNow constructs a wall-clock in IST (UTC+5:30) so we can prove
// the ctor + Unmarshal both normalise to UTC.
func nonUTCNow() time.Time {
	loc, _ := time.LoadLocation("Asia/Kolkata") // arch-test:ignore-err - test fixture
	return time.Date(2026, 5, 24, 17, 30, 0, 0, loc)
}

func TestNewSession_NormalisesUTC_AndExpiresAfterDuration(t *testing.T) {
	t.Parallel()
	reason := "diagnostic: investigating customer outage now"
	dur := 45 * time.Minute
	s, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-7", "tenant-9", reason, dur, nonUTCNow())
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if s.ID() == "" {
		t.Error("ID empty — expected UUIDv7")
	}
	if s.CreatedAt().Location() != time.UTC {
		t.Errorf("CreatedAt location = %v, want UTC", s.CreatedAt().Location())
	}
	if s.ExpiresAt().Location() != time.UTC {
		t.Errorf("ExpiresAt location = %v, want UTC", s.ExpiresAt().Location())
	}
	if !s.ExpiresAt().Equal(s.CreatedAt().Add(dur)) {
		t.Errorf("ExpiresAt = %v, want CreatedAt+%v", s.ExpiresAt(), dur)
	}
}

func TestNewSession_RejectsEmptyOperatorID(t *testing.T) {
	t.Parallel()
	_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "", "tenant-1",
		"diagnostic: legitimate audit reason here", 0, fixedNow)
	if err == nil {
		t.Fatal("expected error on empty operatorID")
	}
}

func TestNewSession_RejectsEmptyTargetTenantID(t *testing.T) {
	t.Parallel()
	_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "",
		"diagnostic: legitimate audit reason here", 0, fixedNow)
	if err == nil {
		t.Fatal("expected error on empty targetTenantID")
	}
}

func TestNewSession_DurationAtMaxBoundary_Accepted(t *testing.T) {
	t.Parallel()
	// MaxDuration is the inclusive upper bound (`duration > MaxDuration`
	// fails). Equal to MaxDuration MUST succeed.
	s, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1",
		"diagnostic: legitimate audit reason here",
		impersonation.MaxDuration, fixedNow)
	if err != nil {
		t.Fatalf("MaxDuration exact: %v", err)
	}
	want := fixedNow.Add(impersonation.MaxDuration)
	if !s.ExpiresAt().Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", s.ExpiresAt(), want)
	}
}

func TestUnmarshalSession_RoundTripsEveryField_AndNormalisesUTC(t *testing.T) {
	t.Parallel()
	createdAt := nonUTCNow()
	expiresAt := createdAt.Add(time.Hour)
	s := impersonation.UnmarshalSessionFromDB(
		"sess-id-1",
		"op-2",
		"tenant-3",
		"a fully valid stored reason here",
		createdAt,
		expiresAt,
		true,
	)
	if s.ID() != "sess-id-1" {
		t.Errorf("ID = %q", s.ID())
	}
	if s.OperatorID() != "op-2" {
		t.Errorf("OperatorID = %q", s.OperatorID())
	}
	if s.TargetTenantID() != "tenant-3" {
		t.Errorf("TargetTenantID = %q", s.TargetTenantID())
	}
	if s.Reason() != "a fully valid stored reason here" {
		t.Errorf("Reason = %q", s.Reason())
	}
	if s.CreatedAt().Location() != time.UTC {
		t.Errorf("CreatedAt location = %v, want UTC", s.CreatedAt().Location())
	}
	if s.ExpiresAt().Location() != time.UTC {
		t.Errorf("ExpiresAt location = %v, want UTC", s.ExpiresAt().Location())
	}
	if !s.CreatedAt().Equal(createdAt.UTC()) {
		t.Errorf("CreatedAt = %v, want %v", s.CreatedAt(), createdAt.UTC())
	}
	if !s.ExpiresAt().Equal(expiresAt.UTC()) {
		t.Errorf("ExpiresAt = %v, want %v", s.ExpiresAt(), expiresAt.UTC())
	}
	if !s.OperatorIsSuperUser() {
		t.Error("OperatorIsSuperUser = false, want the stored true")
	}
}

func TestSession_IsExpired_TruthTable(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	dur := time.Hour
	s, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1",
		"diagnostic: legitimate audit reason here", dur, created)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	expires := s.ExpiresAt()

	tests := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"now before expiresAt", expires.Add(-time.Nanosecond), false},
		{"now equal to expiresAt", expires, true},
		{"now after expiresAt", expires.Add(time.Nanosecond), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := s.IsExpired(tc.now); got != tc.want {
				t.Errorf("IsExpired(%v) = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
}

func TestNewSession_RefusesAReasonWithDirectionOverrideOrControlCharacters(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		"ticket 4711 " + string(rune(0x202e)) + "reordered",
		"ticket 4711\nsecond line",
		"ticket 4711 " + string(rune(0x200b)) + "zero width",
	} {
		_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", reason, 0, fixedNow)
		var he *humantext.Error
		if !errors.As(err, &he) || he.Field != "reason" {
			t.Errorf("reason %q: err = %v, want humantext.Error for reason", reason, err)
		}
	}
	if _, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "ticket 4711 diagnose onboarding", 0, fixedNow); err != nil {
		t.Errorf("a clean reason: %v", err)
	}
}

// The audit reason is measured and stored AFTER trimming: ten spaces are no reason.
func TestNewSession_ReasonIsTrimmedBeforeTheLengthCheckAndStoredTrimmed(t *testing.T) {
	t.Parallel()
	for _, blank := range []string{strings.Repeat(" ", 10), strings.Repeat(" ", 40), "\t\t\t\t\t\t\t\t\t\t", "   short    ", "  abcdefghi  "} {
		if _, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", blank, 0, fixedNow); err == nil {
			t.Errorf("reason %q (%d bytes, fewer than 10 once trimmed) opened a session", blank, len(blank))
		}
	}
	s, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "   investigating ticket 4711   ", 0, fixedNow)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if s.Reason() != "investigating ticket 4711" {
		t.Errorf("stored reason = %q, want it trimmed", s.Reason())
	}
	if _, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "  abcdefghij  ", 0, fixedNow); err != nil {
		t.Errorf("exactly 10 characters once trimmed was refused: %v", err)
	}
}

func TestNewSession_CountsTheReasonInCharacters(t *testing.T) {
	t.Parallel()
	_, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), "op-1", "tenant-1", "जाँचा", time.Hour, fixedNow)
	if err == nil {
		t.Fatal("five characters passed the ten-character audit minimum")
	}
}
