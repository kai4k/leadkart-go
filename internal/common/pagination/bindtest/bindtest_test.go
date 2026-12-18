package bindtest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
)

// OpensFor holds the issued cursor to its sort and value kind: the mint that is right on both opens, and each wrong one is what DecodeFor refuses.
func TestOpensFor_HoldsTheSortAndTheValueKind(t *testing.T) {
	t.Parallel()
	b := pagination.BindTenant("test.list", "a-company")
	num := int64(3)
	issued, err := pagination.Encode(pagination.Cursor{Key: "rank:desc", ID: "2f9f6c0e-9a5c-4c53-a2f9-3b7b1a0e4d11", Num: &num}, b)
	require.NoError(t, err)
	bindtest.OpensFor(t, issued, b, "rank:desc", pagination.ValueNum)
	_, err = pagination.DecodeFor(issued, b, "rank:desc", pagination.ValueTime)
	require.Error(t, err, "a number minted for a list that decodes a time")
	_, err = pagination.DecodeFor(issued, b, "rank:asc", pagination.ValueNum)
	require.Error(t, err, "a cursor of another sort")
}
