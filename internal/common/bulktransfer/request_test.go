package bulktransfer_test

import (
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
)

func canon(s string) (string, bool) { return s, s != "" && !strings.Contains(s, "!") }

var testCodes = bulktransfer.Codes{InvalidID: "invalid_x_id", TooMany: "too_many_x"}

func TestPick_DeduplicatesNonAdjacentIDsKeepingOrder(t *testing.T) {
	t.Parallel()
	ids, _, err := bulktransfer.Pick[string, int]([]string{"a", "b", "a", "c", "b"}, 5, pagination.BindTenant("bulktransfer.test", "t-1"), nil, nil)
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
		raw  bulktransfer.Request
		code string // "" = accepted
	}{
		{"ids", bulktransfer.Request{To: "t", IDs: []string{"a"}}, ""},
		{"from", bulktransfer.Request{To: "t", From: "m"}, ""},
		{"bad to", bulktransfer.Request{To: "!", IDs: []string{"a"}}, "invalid_membership_id"},
		{"bad id", bulktransfer.Request{To: "t", IDs: []string{"!"}}, "invalid_x_id"},
		{"bad from", bulktransfer.Request{To: "t", From: "!"}, "invalid_membership_id"},
		{"too many", bulktransfer.Request{To: "t", IDs: over}, "too_many_x"},
		{"both", bulktransfer.Request{To: "t", IDs: []string{"a"}, From: "m"}, "invalid_selection"},
		{"neither", bulktransfer.Request{To: "t"}, "invalid_selection"},
		{"batch", bulktransfer.Request{To: "t", Batch: "b"}, ""},
		{"bad batch", bulktransfer.Request{To: "t", Batch: "!"}, "invalid_selection"},
		{"batch and ids", bulktransfer.Request{To: "t", Batch: "b", IDs: []string{"a"}}, "invalid_selection"},
		{"batch and from", bulktransfer.Request{To: "t", Batch: "b", From: "m"}, "invalid_selection"},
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

// Parse is the one place the reason is trimmed (review G4 final M-2): what Validate sees is already trimmed.
func TestParse_TrimsTheReasonOnce(t *testing.T) {
	t.Parallel()
	got, p := bulktransfer.Parse(bulktransfer.Request{To: "t", From: "m", Reason: "  left  "}, canon, testCodes)
	if p != nil || got.Reason != "left" {
		t.Fatalf("Parse = %+v, %+v; want the reason trimmed to %q", got, p, "left")
	}
	if p := (bulktransfer.Request{To: "t", From: "m", Reason: ""}).Validate(); p == nil || p.Code != "reason_required" {
		t.Fatalf("an empty reason: %+v, want reason_required", p)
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
		{"blank", bulktransfer.Request{To: "t", From: "m", Reason: ""}, "reason_required"},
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
