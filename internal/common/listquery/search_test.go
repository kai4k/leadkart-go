package listquery_test

import (
	"net/url"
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
		got, err := filtering.PhoneQuery(url.Values{"phone": {raw}}, "phone")
		if err != nil || got != want {
			t.Errorf("PhoneQuery(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	// Review M-5: a search-as-you-type box passes through "+", "+9", "+91" and "0" on the way to a valid
	// prefix: too short, never an error.
	for _, raw := range []string{"987", "+91 98", "0987", "+", "+9", "+91", "+91 ", "0", "+910", "(0"} {
		_, err := filtering.PhoneQuery(url.Values{"phone": {raw}}, "phone")
		wantCode(t, err, listquery.CodePhoneQueryTooShort, "")
	}
	for _, raw := range []string{"98765abc", "call 98765", "+1 4155550100", "+8", "+92 98765", "98765432101234", "98765.43210"} {
		_, err := filtering.PhoneQuery(url.Values{"phone": {raw}}, "phone")
		wantCode(t, err, listquery.CodeInvalidFilter, "")
	}
}

func TestPrefixQuery(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{"": "", "   ": "", "  Asha  ": "Asha", "ab": "ab", "आशा": "आशा"} {
		if got, err := filtering.PrefixQuery(url.Values{"q": {raw}}, "q", 2, 10); err != nil || got != want {
			t.Errorf("PrefixQuery(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	_, err := filtering.PrefixQuery(url.Values{"q": {" a "}}, "q", 2, 10)
	wantCode(t, err, listquery.CodeSearchQueryTooShort, "")
	_, err = filtering.PrefixQuery(url.Values{"q": {strings.Repeat("x", 11)}}, "q", 2, 10)
	wantCode(t, err, listquery.CodeSearchQueryTooLong, "")
	if got, err := filtering.PrefixQuery(url.Values{"q": {strings.Repeat("आ", 10)}}, "q", 2, 10); err != nil || got == "" {
		t.Fatalf("ten characters in a multi-byte script are ten, not thirty: %q, %v", got, err)
	}
}

// Round 4: a search reads its key from the list's query, once; a repeated `q` or `phone` is refused
// like a repeated flag, never silently its first value.
func TestSearch_ARepeatedKeyIsRefused(t *testing.T) {
	t.Parallel()
	_, prefixErr := filtering.PrefixQuery(url.Values{"q": {"ab", "cd"}}, "q", 2, 10)
	_, phoneErr := filtering.PhoneQuery(url.Values{"phone": {"98765", "98764"}}, "phone")
	if prefixErr == nil || phoneErr == nil {
		t.Fatalf("a repeated search: %v, %v; want both refused", prefixErr, phoneErr)
	}
	wantCode(t, prefixErr, listquery.CodeInvalidFilter, "q: one search")
	wantCode(t, phoneErr, listquery.CodeInvalidFilter, "phone: one search")
}
