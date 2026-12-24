package membership_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestRecordEmployment(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name     string
		joinedOn time.Time
		kind     membership.EmploymentType
		wantErr  bool
		events   int
	}{
		{"records", day(2024, 4, 1), membership.EmploymentFullTime, false, 1},
		{"unchanged", time.Time{}, "", false, 0},
		{"joining soon", day(2027, 1, 5), "", false, 1},
		{"too old", day(1949, 12, 31), "", true, 0},
		{"too far ahead", day(2028, 1, 1), "", true, 0},
		{"unknown type", time.Time{}, "temp", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID("m1")})
			err := m.RecordEmployment(tc.joinedOn, tc.kind, now)
			if tc.wantErr != errors.Is(err, membership.ErrInvalid) {
				t.Fatalf("err = %v", err)
			}
			if got := len(m.PullEvents()); got != tc.events {
				t.Fatalf("events = %d, want %d", got, tc.events)
			}
		})
	}
}
