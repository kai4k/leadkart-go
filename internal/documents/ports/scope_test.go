package ports

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

type teamOf struct{ nodes []hierarchy.Node }

func (t teamOf) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return t.nodes, nil
}

func TestResolveScope_KindWithoutLeadScopeIsAll(t *testing.T) {
	t.Parallel()

	me, report := uuid.NewString(), uuid.NewString()
	ctx := authn.WithClaims(t.Context(), &jwt.Claims{
		TenantID: uuid.NewString(), MembershipID: me,
		Permissions: []string{"orders.invoices.read", "orders.orders.read_team"},
	})
	team := teamOf{nodes: []hierarchy.Node{{ID: me}, {ID: report, Depth: 1}}}

	whole, err := resolveScope(ctx, team, kind.Entry{})
	require.NoError(t, err)
	require.Equal(t, leadscope.Resolve(leadscope.Input{All: true}, nil), whole)

	lead := kind.Entry{LeadScope: leadscope.Perms{ReadAll: "orders.orders.read_all", ReadTeam: "orders.orders.read_team"}}
	narrowed, err := resolveScope(ctx, team, lead)
	require.NoError(t, err)
	require.Equal(t, leadscope.Resolve(leadscope.Input{MembershipID: me, Team: true}, team.nodes), narrowed)
	require.NotEqual(t, whole, narrowed)
}
