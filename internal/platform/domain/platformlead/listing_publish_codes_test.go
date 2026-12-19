package platformlead_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// The codes of a refused publish are the plan's, one per field: the web keys its copy on them.
func TestCheckPublishInput_CodesAreThePlans(t *testing.T) {
	t.Parallel()
	zero, tooMany, negative, tooDear := 0, platformlead.MaxSaleLimit+1, int64(-1), int64(platformlead.MaxPricePaisa+1)
	cases := []struct {
		name            string
		tier            platformlead.Tier
		limit           *int
		price           *int64
		field, wantCode string
	}{
		{"unknown tier", platformlead.Tier("platinum"), nil, nil, "tier", "invalid_tier"},
		{"limit below one", platformlead.TierStandard, &zero, nil, "sale_limit", "invalid_sale_limit"},
		{"limit above the cap", platformlead.TierStandard, &tooMany, nil, "sale_limit", "invalid_sale_limit"},
		{"negative price", platformlead.TierStandard, nil, &negative, "price_override_paisa", "invalid_price"},
		{"price above the cap", platformlead.TierStandard, nil, &tooDear, "price_override_paisa", "invalid_price"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := platformlead.CheckPublishInput(c.tier, c.limit, c.price)
			require.ErrorIs(t, err, platformlead.ErrInvalid)
			fe, ok := fieldcheck.Of(err)
			require.True(t, ok)
			require.Equal(t, c.field, fe.Field)
			require.Equal(t, c.wantCode, fe.Code)
		})
	}
}
