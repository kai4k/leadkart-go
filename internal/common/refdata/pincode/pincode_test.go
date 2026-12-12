package pincode_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/refdata/pincode"
)

func TestNew_HappyPath(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"411001", "110001", "999999", "100000"} {
		c, err := pincode.New(raw)
		if err != nil {
			t.Errorf("New(%q): %v", raw, err)
		}
		if c.String() != raw {
			t.Errorf("New(%q).String() = %s", raw, c.String())
		}
	}
}

func TestNew_Rejects(t *testing.T) {
	t.Parallel()
	cases := []string{
		"",        // empty
		"12345",   // too short
		"1234567", // too long
		"012345",  // first digit 0 (India Post reserved)
		"abcdef",  // non-numeric
		"123 456", // whitespace
		"123-456", // dash
		"41100A",  // alpha tail
	}
	for _, raw := range cases {
		if _, err := pincode.New(raw); !errors.Is(err, pincode.ErrInvalid) {
			t.Errorf("New(%q): got %v want ErrInvalid", raw, err)
		}
	}
}

func TestMustNew_PanicsOnInvalid(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic")
		}
	}()
	_ = pincode.MustNew("garbage") // arch-test:ignore-err -- MustNew returns Code (no error); test asserts the panic, not the discarded value.
}
