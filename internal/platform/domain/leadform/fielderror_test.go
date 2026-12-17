package leadform_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
)

// Every refusal names its field and a stable code, and its message carries no value the caller typed.
func TestNew_RefusalsAreTypedFieldErrors(t *testing.T) {
	t.Parallel()
	const secret = "ZZ-7731-secret"
	long := strings.Repeat("a", 201)
	for _, tc := range []struct {
		name        string
		mut         func(*leadform.Input)
		field, code string
	}{
		{"empty name", func(i *leadform.Input) { i.ContactName = " " }, "contact_name", "required"},
		{"long name", func(i *leadform.Input) { i.ContactName = long }, "contact_name", "too_long"},
		{"bad mobile", func(i *leadform.Input) { i.MobileE164 = secret }, "mobile_e164", "invalid_format"},
		{"bad pincode", func(i *leadform.Input) { i.Pincode = secret }, "pincode", "invalid_format"},
		{"empty city", func(i *leadform.Input) { i.City = "" }, "city", "required"},
		{"empty district", func(i *leadform.Input) { i.District = "" }, "district", "required"},
		{"empty state", func(i *leadform.Input) { i.State = "" }, "state", "required"},
		{"business type", func(i *leadform.Input) { i.BusinessType = secret }, "business_type", "not_allowed"},
		{"medicine system", func(i *leadform.Input) { i.MedicineSystem = secret }, "medicine_system", "not_allowed"},
		{"order value", func(i *leadform.Input) { i.OrderValue = secret }, "order_value", "not_allowed"},
		{"buy timeline", func(i *leadform.Input) { i.BuyTimeline = secret }, "buy_timeline", "not_allowed"},
		{"gst claimed, none given", func(i *leadform.Input) { i.GstNumber = "" }, "gst_number", "required"},
		{"gst claimed, malformed", func(i *leadform.Input) { i.GstNumber = secret }, "gst_number", "invalid_format"},
		{"gst given, none claimed", func(i *leadform.Input) { i.HasGst = false }, "gst_number", "mismatch"},
		{"pan claimed, none given", func(i *leadform.Input) { i.PanNumber = "" }, "pan_number", "required"},
		{"pan claimed, malformed", func(i *leadform.Input) { i.PanNumber = secret }, "pan_number", "invalid_format"},
		{"pan given, none claimed", func(i *leadform.Input) { i.HasPan = false }, "pan_number", "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			tc.mut(&in)
			_, err := leadform.New(in)
			if !errors.Is(err, leadform.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			fe, ok := fieldcheck.Of(err)
			if !ok || fe.Field != tc.field || fe.Code != tc.code {
				t.Fatalf("field error = %+v (typed %v), want %s / %s", fe, ok, tc.field, tc.code)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), long) {
				t.Errorf("the message carries the caller's input: %q", err.Error())
			}
		})
	}
}
