package supplier_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func TestGSTINClashes_LiveAndWithinTheDrafts(t *testing.T) {
	t.Parallel()
	const g, h = "27AAACM1234C1Z5", "29AAACP1234C1Z5"
	live := map[string]supplier.ID{g: "live-1"}
	got := supplier.GSTINClashes([]supplier.Draft{
		{Key: "A", GSTIN: g, Active: true},                                // clashes with the live supplier
		{Key: "B", GSTIN: h, Active: true},                                // first of h: lands
		{Key: "C", GSTIN: h, Active: true},                                // second of h: clashes with B
		{Key: "D", GSTIN: g, Active: false},                               // inactive: never clashes
		{Key: "E", GSTIN: "", Active: true},                               // no GSTIN: nothing to clash on
		{Key: "F", GSTIN: "33AAACQ1234C1Z5", Refused: true, Active: true}, // refused for another reason: claims nothing
		{Key: "G", GSTIN: "33AAACQ1234C1Z5", Active: true},
	}, live)
	require.Equal(t, map[int]supplier.Clash{0: {Live: "live-1"}, 2: {FirstKey: "B"}}, got)
}

func TestGSTINClashes_AnInactiveDraftNeverBlocksALaterOne(t *testing.T) {
	t.Parallel()
	const g = "27AAACM1234C1Z5"
	got := supplier.GSTINClashes([]supplier.Draft{{Key: "A", GSTIN: g}, {Key: "B", GSTIN: g, Active: true}}, nil)
	require.Empty(t, got)
}

func TestGSTINClashes_ARefusedDraftStillClashesWithALiveSupplier(t *testing.T) {
	t.Parallel()
	const g = "27AAACM1234C1Z5"
	got := supplier.GSTINClashes([]supplier.Draft{{Key: "A", GSTIN: g, Active: true, Refused: true}}, map[string]supplier.ID{g: "live-1"})
	require.Equal(t, map[int]supplier.Clash{0: {Live: "live-1"}}, got)
}
