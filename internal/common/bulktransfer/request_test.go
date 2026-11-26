package bulktransfer_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
)

func canon(s string) (string, bool) { return s, s != "" && !strings.Contains(s, "!") }

var testCodes = bulktransfer.Codes{InvalidID: "invalid_x_id", TooMany: "too_many_x"}

func TestPick_DeduplicatesNonAdjacentIDsKeepingOrder(t *testing.T) {
	t.Parallel()
	ids, _, err := bulktransfer.Pick[string, int]([]string{"a", "b", "a", "c", "b"}, 5, nil, nil)
	if err != nil || strings.Join(ids, "") != "abc" {
		t.Fatalf("Pick = %v, %v; want [a b c]", ids, err)
	}
}

func TestParse_OneParserForBothModules(t *testing.T) {
	t.Parallel()
	over := make([]string, bulktransfer.Max+1)
	for i := range over {
		over[i] = "id" + strings.Repeat("x", i)
	}
	cases := []struct {
		name string
		raw  bulktransfer.Raw
		code string // "" = accepted
	}{
		{"ids", bulktransfer.Raw{To: "t", IDs: []string{"a"}}, ""},
		{"from", bulktransfer.Raw{To: "t", From: "m"}, ""},
		{"bad to", bulktransfer.Raw{To: "!", IDs: []string{"a"}}, "invalid_membership_id"},
		{"bad id", bulktransfer.Raw{To: "t", IDs: []string{"!"}}, "invalid_x_id"},
		{"bad from", bulktransfer.Raw{To: "t", From: "!"}, "invalid_membership_id"},
		{"too many", bulktransfer.Raw{To: "t", IDs: over}, "too_many_x"},
		{"both", bulktransfer.Raw{To: "t", IDs: []string{"a"}, From: "m"}, "invalid_selection"},
		{"neither", bulktransfer.Raw{To: "t"}, "invalid_selection"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, p := bulktransfer.Parse(tc.raw, canon, testCodes)
			if tc.code == "" {
				if p != nil {
					t.Fatalf("Parse refused: %+v", p)
				}
				return
			}
			if p == nil || p.Status != http.StatusBadRequest || p.Code != tc.code {
				t.Fatalf("Parse = %+v, want 400 %s", p, tc.code)
			}
		})
	}
}

func TestValidate_ReasonAndTargetAre422(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		req  bulktransfer.Request
		code string
	}{
		{"ok", bulktransfer.Request{To: "t", From: "m", Reason: "left"}, ""},
		{"blank", bulktransfer.Request{To: "t", From: "m", Reason: "   "}, "reason_required"},
		{"nul", bulktransfer.Request{To: "t", From: "m", Reason: "a\x00b"}, "reason_invalid_characters"},
		{"long", bulktransfer.Request{To: "t", From: "m", Reason: strings.Repeat("a", 1001)}, "reason_too_long"},
		{"same", bulktransfer.Request{To: "m", From: "m", Reason: "left"}, "same_assignee"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := tc.req.Validate()
			if tc.code == "" {
				if p != nil {
					t.Fatalf("Validate refused: %+v", p)
				}
				return
			}
			if p == nil || p.Status != http.StatusUnprocessableEntity || p.Code != tc.code {
				t.Fatalf("Validate = %+v, want 422 %s", p, tc.code)
			}
		})
	}
}
