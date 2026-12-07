package command

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

func TestOrderByManager(t *testing.T) {
	t.Parallel()
	row := func(addr, manager string) ImportMemberRow {
		return ImportMemberRow{Email: addr, ManagerEmail: manager}
	}
	cases := []struct {
		name       string
		rows       []ImportMemberRow
		wantOrder  []int
		wantCyclic []int
	}{
		{"a chain listed bottom up is created top down",
			[]ImportMemberRow{row("c@x.test", "b@x.test"), row("b@x.test", "a@x.test"), row("a@x.test", "")},
			[]int{2, 1, 0}, nil},
		{"two rows naming each other are a cycle",
			[]ImportMemberRow{row("x@x.test", "y@x.test"), row("y@x.test", "x@x.test")},
			[]int{0, 1}, []int{0, 1}},
		{"a report of a cycle follows it and is not itself cyclic; its own report follows it",
			[]ImportMemberRow{row("d@x.test", "c@x.test"), row("a@x.test", "b@x.test"), row("c@x.test", "a@x.test"), row("b@x.test", "a@x.test")},
			[]int{1, 3, 2, 0}, []int{1, 3}},
		{"emails match after normalisation; a manager outside the chunk is no edge",
			[]ImportMemberRow{row("r@x.test", " M@X.test "), row("m@x.test", "boss@elsewhere.test")},
			[]int{1, 0}, nil},
		{"a row naming itself, a bad address and a duplicate address add no cycle",
			[]ImportMemberRow{row("s@x.test", "S@x.test"), row("not-an-email", "s@x.test"), row("s@x.test", "q@x.test"), row("q@x.test", "")},
			[]int{0, 3, 1, 2}, nil},
		{"an empty chunk", nil, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			order, cyclic := orderByManager(inChunkManagers(planImportRows(tc.rows, bulkimport.NewVerdicts(len(tc.rows)))))
			if !slices.Equal(order, tc.wantOrder) {
				t.Errorf("order = %v, want %v", order, tc.wantOrder)
			}
			var got []int
			for i := range tc.rows {
				if cyclic[i] {
					got = append(got, i)
				}
			}
			if !slices.Equal(got, tc.wantCyclic) {
				t.Errorf("cyclic = %v, want %v", got, tc.wantCyclic)
			}
		})
	}
}
