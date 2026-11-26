package hierarchy_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
)

func TestIDsAndActiveIDs(t *testing.T) {
	t.Parallel()
	nodes := []hierarchy.Node{
		{ID: "a", Active: true, Depth: 0},
		{ID: "b", Active: false, Depth: 1},
		{ID: "c", Active: true, Depth: 2},
	}
	if got, want := hierarchy.IDs(nodes), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("IDs = %v, want %v", got, want)
	}
	if got, want := hierarchy.ActiveIDs(nodes), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("ActiveIDs = %v, want %v", got, want)
	}
	if got := hierarchy.IDs(nil); got == nil || len(got) != 0 {
		t.Errorf("IDs(nil) = %#v, want an empty non-nil slice", got)
	}
}

func TestMaxReportingDepthIs64(t *testing.T) {
	t.Parallel()
	if hierarchy.MaxReportingDepth != 64 {
		t.Fatalf("MaxReportingDepth = %d, ADR 0076 H8 fixes it at 64", hierarchy.MaxReportingDepth)
	}
}
