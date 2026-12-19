package amountwords_test

import (
	"errors"
	"math"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
)

func TestRupees_IndianWords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		paise int64
		want  string
	}{
		{0, "Rupees Zero Only"},
		{100, "Rupees One Only"},
		{1, "Rupees Zero and One Paise Only"},
		{1_000_00, "Rupees One Thousand Only"},
		{12_345_678, "Rupees One Lakh Twenty Three Thousand Four Hundred Fifty Six and Seventy Eight Paise Only"},
		{10_000_000_00, "Rupees One Crore Only"},
		{100_000_000_00, "Rupees Ten Crore Only"},
		{1_000_000_000_00, "Rupees One Hundred Crore Only"},
		{1_001_00, "Rupees One Thousand One Only"},
		{11_90, "Rupees Eleven and Ninety Paise Only"},
	}
	for _, tc := range cases {
		got, err := amountwords.Rupees(tc.paise)
		if err != nil || got != tc.want {
			t.Errorf("Rupees(%d) = %q, %v; want %q", tc.paise, got, err, tc.want)
		}
	}
}

func TestRupees_NegativeIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := amountwords.Rupees(-1); !errors.Is(err, amountwords.ErrNegative) {
		t.Errorf("Rupees(-1) error = %v; want ErrNegative", err)
	}
}

func TestRupees_MaxInt64DoesNotPanic(t *testing.T) {
	t.Parallel()
	if _, err := amountwords.Rupees(math.MaxInt64); err != nil {
		t.Errorf("Rupees(MaxInt64) error = %v", err)
	}
}
