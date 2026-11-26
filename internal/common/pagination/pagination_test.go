package pagination_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// A caller-supplied page_size is parsed once for every list: blank is "use the default" (0), a
// positive integer is passed on to be clamped, anything else is an error the port answers 400.
func TestParsePageSize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{"": 0, "  ": 0, "1": 1, " 25 ": 25, "5000": 5000} {
		if got, err := pagination.ParsePageSize(in); err != nil || got != want {
			t.Errorf("ParsePageSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "-1", "abc", "1.5", "9999999999999999999"} {
		if _, err := pagination.ParsePageSize(in); !errors.Is(err, pagination.ErrInvalidPageSize) {
			t.Errorf("ParsePageSize(%q) error = %v, want ErrInvalidPageSize", in, err)
		}
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 5, 18, 12, 34, 56, 0, time.UTC)
	original := pagination.Cursor{
		SortValue: ts,
		ID:        "019234ab-cd56-7890-abcd-ef0123456789",
	}

	token := pagination.Encode(original)
	if token == "" {
		t.Fatal("encode returned empty token for non-zero cursor")
	}

	decoded, err := pagination.Decode(token)
	if err != nil {
		t.Fatalf("decode round-trip: %v", err)
	}
	if !decoded.SortValue.Equal(original.SortValue) {
		t.Errorf("sort value = %v, want %v", decoded.SortValue, original.SortValue)
	}
	if decoded.ID != original.ID {
		t.Errorf("id = %q, want %q", decoded.ID, original.ID)
	}
}

func TestFirstPageSentinels(t *testing.T) {
	t.Parallel()

	want := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	if got := pagination.FirstPageSortValue(); !got.Equal(want) {
		t.Errorf("FirstPageSortValue = %v, want %v", got, want)
	}
	if pagination.FirstPageID != uuid.Max.String() {
		t.Errorf("FirstPageID = %q, want uuid.Max %q", pagination.FirstPageID, uuid.Max.String())
	}
}

func TestEncodeEmptyCursor(t *testing.T) {
	t.Parallel()

	got := pagination.Encode(pagination.Cursor{})
	if got != "" {
		t.Errorf("empty cursor encoded as %q, want empty string", got)
	}
}

func TestDecodeEmptyString(t *testing.T) {
	t.Parallel()

	c, err := pagination.Decode("")
	if err != nil {
		t.Fatalf("decode empty: %v", err)
	}
	if !c.SortValue.IsZero() || c.ID != "" {
		t.Errorf("empty string should decode to zero cursor, got %+v", c)
	}
}

func TestDecodeRejectsGarbage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
	}{
		{"not_base64", "not!!base64@@@"},
		{"valid_base64_but_not_json", pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 5, 18, 12, 34, 56, 0, time.UTC), ID: "x"}) + "garbage"},
		{"truncated", "eyJzIjoi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := pagination.Decode(tc.input)
			if err == nil {
				t.Fatal("expected error decoding garbage; got nil")
			}
			if !errors.Is(err, pagination.ErrInvalidCursor) {
				t.Errorf("error %v should wrap ErrInvalidCursor", err)
			}
		})
	}
}

func TestClampPageSize(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   int
		want int
	}{
		{"zero_returns_default", 0, pagination.DefaultPageSize},
		{"negative_returns_default", -5, pagination.DefaultPageSize},
		{"one_passes_through", 1, 1},
		{"in_range_passes_through", 75, 75},
		{"exactly_max_passes_through", pagination.MaxPageSize, pagination.MaxPageSize},
		{"above_max_caps", pagination.MaxPageSize + 1, pagination.MaxPageSize},
		{"way_above_max_caps", 100_000, pagination.MaxPageSize},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := pagination.ClampPageSize(tc.in)
			if got != tc.want {
				t.Errorf("ClampPageSize(%d) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildPage_PartialPage(t *testing.T) {
	t.Parallel()

	// Caller fetched 3 rows with LIMIT (page_size=5)+1=6; got fewer back.
	items := []int{1, 2, 3}
	page := pagination.BuildPage(items, 5, func(i int) pagination.Cursor {
		return pagination.Cursor{SortValue: time.Unix(int64(i), 0).UTC(), ID: ""}
	})
	if page.HasMore {
		t.Error("partial page should have has_more=false")
	}
	if page.NextCursor != "" {
		t.Errorf("partial page should have empty next_cursor; got %q", page.NextCursor)
	}
	if len(page.Items) != 3 {
		t.Errorf("got %d items, want 3", len(page.Items))
	}
}

func TestBuildPage_FullPageDetectsMore(t *testing.T) {
	t.Parallel()

	// Caller fetched LIMIT page_size+1 = 6 rows; the 6th signals "more exists".
	items := []int{1, 2, 3, 4, 5, 6}
	page := pagination.BuildPage(items, 5, func(i int) pagination.Cursor {
		return pagination.Cursor{SortValue: time.Unix(int64(i), 0).UTC(), ID: "id-" + string(rune('0'+i))}
	})
	if !page.HasMore {
		t.Error("full page should have has_more=true")
	}
	if page.NextCursor == "" {
		t.Error("full page should have non-empty next_cursor")
	}
	if len(page.Items) != 5 {
		t.Errorf("got %d items, want 5 (peek row dropped)", len(page.Items))
	}
	// Cursor must point at the LAST item of the returned page (item 5),
	// not the peek row (item 6) — that's what makes "give me the next page"
	// correctly continue from after item 5.
	decoded, err := pagination.Decode(page.NextCursor)
	if err != nil {
		t.Fatalf("decode next_cursor: %v", err)
	}
	if decoded.SortValue != time.Unix(5, 0).UTC() {
		t.Errorf("next_cursor points at sort=%v, want %v (item 5)", decoded.SortValue, time.Unix(5, 0).UTC())
	}
}

func TestBuildPage_ExactlyPageSize(t *testing.T) {
	t.Parallel()

	// Caller fetched LIMIT page_size+1 = 6 rows; got exactly 5 back.
	// This means EXACTLY one page worth of data exists; no more.
	items := []int{1, 2, 3, 4, 5}
	page := pagination.BuildPage(items, 5, func(i int) pagination.Cursor {
		return pagination.Cursor{SortValue: time.Unix(int64(i), 0).UTC(), ID: ""}
	})
	if page.HasMore {
		t.Error("exactly-page-size result should have has_more=false")
	}
	if page.NextCursor != "" {
		t.Errorf("last page should have empty next_cursor; got %q", page.NextCursor)
	}
}

// A non-positive page size from a caller that forgot to clamp must not index
// items[-1]: BuildPage falls back to the default page size itself.
func TestBuildPage_NonPositivePageSizeUsesDefault(t *testing.T) {
	t.Parallel()
	cursorFn := func(i int) pagination.Cursor {
		return pagination.Cursor{SortValue: time.Unix(int64(i), 0).UTC(), ID: ""}
	}
	for _, size := range []int{0, -1, -100} {
		items := []int{1, 2, 3}
		page := pagination.BuildPage(items, size, cursorFn)
		if len(page.Items) != 3 || page.HasMore || page.NextCursor != "" {
			t.Errorf("pageSize %d with 3 items: items=%d hasMore=%v cursor=%q, want all 3 items on one page", size, len(page.Items), page.HasMore, page.NextCursor)
		}
	}

	many := make([]int, pagination.DefaultPageSize+1)
	for i := range many {
		many[i] = i + 1
	}
	page := pagination.BuildPage(many, 0, cursorFn)
	if len(page.Items) != pagination.DefaultPageSize || !page.HasMore || page.NextCursor == "" {
		t.Errorf("pageSize 0 with %d items: items=%d hasMore=%v, want a full default page with a next cursor", len(many), len(page.Items), page.HasMore)
	}
}
