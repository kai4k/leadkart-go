package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type addressRows map[crmlead.ID]query.LeadAddressFacts

func (a addressRows) LeadAddressFacts(_ context.Context, _ tenant.ID, id crmlead.ID) (query.LeadAddressFacts, error) {
	if f, ok := a[id]; ok {
		return f, nil
	}
	return query.LeadAddressFacts{}, query.ErrLeadNotFound
}

// The handler answers the reader's facts; a lead the company does not have stays ErrLeadNotFound for the
// caller to branch on, and a query without its tenant or lead is refused before any read.
func TestLeadAddressFacts_AnswersTheReadersFactsOrNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewLeadAddressFactsHandler(addressRows{leadIDA: {Name: "Sharma Medicals", HasAddress: true}})

	got, err := h.Handle(t.Context(), query.LeadAddressFactsQuery{TenantID: testTenantID, LeadID: leadIDA})
	require.NoError(t, err)
	require.Equal(t, query.LeadAddressFacts{Name: "Sharma Medicals", HasAddress: true}, got)

	_, err = h.Handle(t.Context(), query.LeadAddressFactsQuery{TenantID: testTenantID, LeadID: "01923400-0000-7000-8000-aaaaaaaa0099"})
	require.True(t, errors.Is(err, query.ErrLeadNotFound))

	_, err = h.Handle(t.Context(), query.LeadAddressFactsQuery{LeadID: leadIDA})
	require.Error(t, err)
	_, err = h.Handle(t.Context(), query.LeadAddressFactsQuery{TenantID: testTenantID})
	require.Error(t, err)
}
