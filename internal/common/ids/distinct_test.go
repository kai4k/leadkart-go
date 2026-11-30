package ids_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

func TestDistinct_KeepsTheFirstOfEachInOrder(t *testing.T) {
	t.Parallel()
	got := ids.Distinct(slices.Values([]string{"b", "a", "b", "c", "a"}))
	if !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Errorf("Distinct = %v", got)
	}
	if got := ids.Distinct(slices.Values([]string(nil))); len(got) != 0 {
		t.Errorf("nothing in, nothing out: %v", got)
	}
}
