package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// keysReader answers what it holds among the keys asked, and counts the reads.
type keysReader struct {
	held  map[openingpayable.Key]openingpayable.ID
	err   error
	reads int
}

func (r *keysReader) ListIDsByKey(_ context.Context, _ tenant.ID, keys []openingpayable.Key) (map[openingpayable.Key]openingpayable.ID, error) {
	r.reads++
	if r.err != nil {
		return nil, r.err
	}
	out := map[openingpayable.Key]openingpayable.ID{}
	for _, k := range keys {
		if id, ok := r.held[k]; ok {
			out[k] = id
		}
	}
	return out, nil
}

func TestOpeningPayableIDs_AnswerThePostedKeys(t *testing.T) {
	t.Parallel()
	diff := openingpayable.KeyOf("s1", openingpayable.KindDifference, "ignored", openingpayable.Key{}.BillDate)
	r := &keysReader{held: map[openingpayable.Key]openingpayable.ID{diff: "p1"}}
	h := query.NewOpeningPayableIDsHandler(r)

	got, err := h.Handle(t.Context(), query.OpeningPayableIDsQuery{TenantID: "t", Keys: []openingpayable.Key{
		diff, openingpayable.KeyOf("s2", openingpayable.KindDifference, "", openingpayable.Key{}.BillDate)}})
	require.NoError(t, err)
	require.Equal(t, map[openingpayable.Key]openingpayable.ID{diff: "p1"}, got)

	none, err := h.Handle(t.Context(), query.OpeningPayableIDsQuery{TenantID: "t"})
	require.NoError(t, err)
	require.Empty(t, none)
	require.Equal(t, 1, r.reads, "no keys, no read")

	r.err = errors.New("db down")
	_, err = h.Handle(t.Context(), query.OpeningPayableIDsQuery{TenantID: "t", Keys: []openingpayable.Key{diff}})
	require.ErrorContains(t, err, "db down")
}
