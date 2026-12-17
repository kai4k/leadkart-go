package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Task 14 review minor 2: the reader picks the statement by one switch over the filter, and a filter the handler never
// passes (none, or more than one) is a programming error, never a silent read of one of the lists. It fails before any
// database work, so the reader needs no pool here.
func TestCreditReader_RefusesAFilterThatIsNotExactlyOne(t *testing.T) {
	t.Parallel()
	r := adapters.NewCreditReader(nil, nil)
	id := uuid.NewString()
	for name, f := range map[string]query.CreditApplicationFilter{
		"none":              {},
		"party and source":  {PartyID: id, SourceID: id},
		"source and target": {SourceID: id, TargetID: id},
	} {
		rows, err := r.ListCreditApplications(t.Context(), tenant.ID(uuid.NewString()), f, pagination.Cursor{}, 51)
		require.Error(t, err, name)
		require.Nil(t, rows, name)
	}
}
