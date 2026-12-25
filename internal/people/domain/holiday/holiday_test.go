package holiday_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
)

func TestHoliday_Lifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 26, 0, 0, 0, 0, time.UTC)
	if _, err := holiday.New("h", "t", day, "  ", holiday.Public, now); !errors.Is(err, holiday.ErrName) {
		t.Fatalf("blank name: %v", err)
	}
	if _, err := holiday.New("h", "t", day, "Republic Day", "bank", now); !errors.Is(err, holiday.ErrKind) {
		t.Fatalf("kind: %v", err)
	}
	if _, err := holiday.New("h", "", day, "Republic Day", holiday.Public, now); !errors.Is(err, holiday.ErrTenantRequired) {
		t.Fatalf("no tenant: %v", err)
	}
	if _, err := holiday.New("h", "t", time.Time{}, "Republic Day", holiday.Public, now); !errors.Is(err, holiday.ErrDateRequired) {
		t.Fatalf("no date: %v", err)
	}
	h, err := holiday.New("h", "t", day, " Republic Day ", holiday.Public, now)
	if err != nil || h.Snapshot().Name != "Republic Day" {
		t.Fatalf("new: %v", err)
	}
	if _, err := h.Deactivate("", now); !errors.Is(err, holiday.ErrReason) {
		t.Fatalf("no reason: %v", err)
	}
	if _, err := h.Deactivate(strings.Repeat("r", 501), now); !errors.Is(err, holiday.ErrReason) {
		t.Fatalf("long reason: %v", err)
	}
	if moved, err := h.Rename(" Republic Day ", now); moved || err != nil {
		t.Fatalf("same name: %v %v", moved, err)
	}
	if _, err := h.Rename(strings.Repeat("n", 121), now); !errors.Is(err, holiday.ErrName) {
		t.Fatalf("long name: %v", err)
	}
	off, err := h.Deactivate("moved", now)
	again, _ := h.Deactivate("moved", now)
	if err != nil || !off || again || !h.Reactivate(now) || h.Reactivate(now) {
		t.Fatalf("deactivate/reactivate: %v %v %v", off, again, err)
	}
	if got := len(h.PullEvents()); got != 3 {
		t.Fatalf("events = %d, want added, deactivated, reactivated", got)
	}
}
