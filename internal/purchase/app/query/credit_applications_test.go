package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// applicationPages records the filter a credit-application list was read with.
type applicationPages struct {
	got *query.CreditApplicationFilter
}

func (a applicationPages) ListPage(_ context.Context, _ tenant.ID, f query.CreditApplicationFilter, _ query.Page) (pagination.Page[query.CreditApplicationRow], error) {
	*a.got = f
	return pagination.Page[query.CreditApplicationRow]{}, nil
}

// The list is of one thing: a supplier's entries, a source's or a target's. None, or more than one at once, is
// ErrInvalidFilter before anything is read; exactly one reaches the reader as it was asked.
func TestListCreditApplications_ExactlyOneFilter(t *testing.T) {
	t.Parallel()
	tid, id := tenant.ID(ids.NewV7().String()), ids.NewV7().String()
	refused := query.NewListCreditApplicationsHandler(nil) // never reached: the filter is judged first
	for name, f := range map[string]query.CreditApplicationFilter{
		"none":              {},
		"party and source":  {PartyID: id, SourceID: id},
		"party and target":  {PartyID: id, TargetID: id},
		"source and target": {SourceID: id, TargetID: id},
		"all three":         {PartyID: id, SourceID: id, TargetID: id},
	} {
		_, err := refused.Handle(t.Context(), query.ListCreditApplicationsQuery{TenantID: tid, Filter: f})
		require.ErrorIs(t, err, query.ErrInvalidFilter, name)
	}

	var got query.CreditApplicationFilter
	h := query.NewListCreditApplicationsHandler(applicationPages{got: &got})
	for _, f := range []query.CreditApplicationFilter{{PartyID: id}, {SourceID: id}, {TargetID: id}} {
		_, err := h.Handle(t.Context(), query.ListCreditApplicationsQuery{TenantID: tid, Filter: f})
		require.NoError(t, err)
		require.Equal(t, f, got)
	}
}
