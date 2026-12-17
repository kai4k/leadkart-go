package listquery_test

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

func TestPhoneQuery(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]listquery.Phone{
		"":                {},
		"   ":             {},
		"+91 98765-43210": {Digits: "9876543210", Exact: true},
		"09876543210":     {Digits: "9876543210", Exact: true},
		"919876543210":    {Digits: "9876543210", Exact: true},
		"(98765) 43210":   {Digits: "9876543210", Exact: true},
		"98765":           {Digits: "98765", Exact: false},
		"9876":            {Digits: "9876", Exact: false},
		"+91 98765":       {Digits: "98765", Exact: false},
		"098765":          {Digits: "98765", Exact: false},
		"987654321":       {Digits: "987654321", Exact: false},
	} {
		got, err := listquery.PhoneQuery(raw)
		if err != nil || got != want {
			t.Errorf("PhoneQuery(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"987", "+91 98", "0987"} {
		_, err := listquery.PhoneQuery(raw)
		wantCode(t, err, listquery.CodePhoneQueryTooShort, "")
	}
	for _, raw := range []string{"98765abc", "call 98765", "+1 4155550100", "98765432101234", "98765.43210", "+91"} {
		_, err := listquery.PhoneQuery(raw)
		wantCode(t, err, listquery.CodeInvalidFilter, "")
	}
}

func TestPrefixQuery(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{"": "", "   ": "", "  Asha  ": "Asha", "ab": "ab", "आशा": "आशा"} {
		if got, err := listquery.PrefixQuery(raw, 2, 10); err != nil || got != want {
			t.Errorf("PrefixQuery(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	_, err := listquery.PrefixQuery(" a ", 2, 10)
	wantCode(t, err, listquery.CodeSearchQueryTooShort, "")
	_, err = listquery.PrefixQuery(strings.Repeat("x", 11), 2, 10)
	wantCode(t, err, listquery.CodeSearchQueryTooLong, "")
	if got, err := listquery.PrefixQuery(strings.Repeat("आ", 10), 2, 10); err != nil || got == "" {
		t.Fatalf("ten characters in a multi-byte script are ten, not thirty: %q, %v", got, err)
	}
}
