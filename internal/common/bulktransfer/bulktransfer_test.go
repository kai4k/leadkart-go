package bulktransfer_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

func TestCheckSelection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		named int
		from  string
		ok    bool
	}{
		{"ids only", 3, "", true},
		{"source member only", 0, "m", true},
		{"both", 3, "m", false},
		{"neither", 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := bulktransfer.CheckSelection(tc.named, tc.from)
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, bulktransfer.ErrSelection)) {
				t.Fatalf("CheckSelection(%d, %q) = %v", tc.named, tc.from, err)
			}
		})
	}
}

func TestLimit(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]int{-1: bulktransfer.Max, 0: bulktransfer.Max, 7: 7, bulktransfer.Max: bulktransfer.Max, bulktransfer.Max + 1: bulktransfer.Max} {
		if got := bulktransfer.Limit(in); got != want {
			t.Errorf("Limit(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestPick_NamedIDsAreDeduplicatedAndBounded(t *testing.T) {
	t.Parallel()
	ids, remaining, err := bulktransfer.Pick[string, int](
		[]string{"a", "b", "a", "c", "b"}, 5, pagination.BindTenant("bulktransfer.test", "t-1"), nil, nil)
	if err != nil || remaining != 0 || strings.Join(ids, "") != "abc" {
		t.Fatalf("Pick = %v, %d, %v", ids, remaining, err)
	}
	_, _, err = bulktransfer.Pick[string, int]([]string{"a", "b", "c"}, 2, pagination.BindTenant("bulktransfer.test", "t-1"), nil, nil)
	if !errors.Is(err, bulktransfer.ErrSelection) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestPick_SourceMemberPagesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	bind := pagination.BindTenant("bulktransfer.test", "t-1")
	items := make([]int, 12)
	for i := range items {
		items[i] = i
	}
	list := func(c pagination.Cursor) (pagination.Page[int], error) {
		start := 0
		if c.ID != "" {
			start, _ = strconv.Atoi(strings.TrimLeft(c.ID[24:], "0")) // test cursor: the next start index in the uuid's last group
		}
		end := min(start+5, len(items))
		page := pagination.Page[int]{Items: items[start:end], HasMore: end < len(items)}
		if page.HasMore {
			next, err := pagination.Encode(pagination.Cursor{SortValue: time.Unix(int64(end), 0).UTC(), ID: fmt.Sprintf("00000000-0000-7000-8000-%012d", end)}, bind)
			if err != nil {
				return pagination.Page[int]{}, err
			}
			page.NextCursor = next
		}
		return page, nil
	}
	even := func(i int) (int, bool) { return i, i%2 == 0 } // 0,2,4,6,8,10 qualify

	ids, remaining, err := bulktransfer.Pick(nil, 4, bind, list, even)
	if err != nil || len(ids) != 4 || remaining != 2 {
		t.Fatalf("Pick = %v, remaining %d, %v; want 4 ids and 2 remaining", ids, remaining, err)
	}
	ids, remaining, err = bulktransfer.Pick(nil, 10, bind, list, even)
	if err != nil || len(ids) != 6 || remaining != 0 {
		t.Fatalf("Pick = %v, remaining %d, %v; want all 6", ids, remaining, err)
	}
}
