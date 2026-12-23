package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// untouchedReads fails the test if a handler reaches the read model: a refused query must not
// cost a round-trip.
type untouchedReads struct{ t *testing.T }

func (u untouchedReads) IsCurrentMember(context.Context, tenancy.ID, string) (bool, error) {
	u.t.Error("read model reached for a refused query")
	return false, nil
}

func (u untouchedReads) Ancestors(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	u.t.Error("read model reached for a refused query")
	return nil, nil
}

func (u untouchedReads) ActiveHoldersWithRank(context.Context, tenancy.ID, []string) ([]query.RankedHolder, error) {
	u.t.Error("read model reached for a refused query")
	return nil, nil
}

func (u untouchedReads) ActiveMembershipsHoldingAny(context.Context, tenancy.ID, []string) ([]memberid.ID, error) {
	u.t.Error("read model reached for a refused query")
	return nil, nil
}

// requirePanics fails unless every builder panics: a constructor must refuse a nil dependency.
func requirePanics(t *testing.T, builds map[string]func()) {
	t.Helper()
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("want a panic on a nil dependency")
				}
			}()
			build()
		})
	}
}
