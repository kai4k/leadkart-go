package receivable_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func TestCheckDueDateChange(t *testing.T) {
	t.Parallel()
	issued, from := day("2026-12-01"), day("2026-12-31")
	tests := []struct {
		name   string
		to     string
		reason string
		ok     bool
	}{
		{"extension with a reason", "2027-01-15", "  customer asked  ", true},
		{"shorter terms are allowed", "2026-12-20", "agreed", true},
		{"missing reason", "2027-01-15", "  ", false},
		{"before the invoice date", "2026-11-30", "x", false},
		{"unchanged", "2026-12-31", "x", false},
		{"reason too long", "2027-01-15", strings.Repeat("a", 501), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := receivable.CheckDueDateChange(issued, from, day(tc.to), tc.reason)
			if tc.ok {
				if err != nil || got != strings.TrimSpace(tc.reason) {
					t.Fatalf("got %q, %v", got, err)
				}
				return
			}
			if !errors.Is(err, receivable.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestCheckReminder(t *testing.T) {
	t.Parallel()
	if note, err := receivable.CheckReminder(receivable.ChannelWhatsApp, " sent "); err != nil || note != "sent" {
		t.Fatalf("whatsapp = %q, %v", note, err)
	}
	if _, err := receivable.CheckReminder("pigeon", ""); !errors.Is(err, receivable.ErrInvalid) {
		t.Fatalf("unknown channel err = %v", err)
	}
	if _, err := receivable.CheckReminder(receivable.ChannelCall, strings.Repeat("a", 501)); !errors.Is(err, receivable.ErrInvalid) {
		t.Fatalf("long note err = %v", err)
	}
}
