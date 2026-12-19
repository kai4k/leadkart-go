package ports_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

func checkoutRequest(t *testing.T, perms []string, tm team, body ports.CheckoutBody) (int, string) {
	t.Helper()
	a, _, _ := buildApp(t)
	a.LeadTeam, a.Members = tm, tm
	market := platformtest.NewFakeMarketplace()
	a.Queries.LeadVisible = query.NewLeadVisibleHandler(market)
	a.Commands.Checkout = command.NewCheckoutHandler(&noRequests{}, noRoom{})
	rec := doRequest(t, wireMux(t, tenantClaims(perms), a), "POST", "/api/v1/marketplace/checkouts", body)
	return rec.Code, rec.Body.String()
}

// The cart's own bounds are answered before the account is asked; the account's block and the assign verdict answer the whole cart,
// and the verdict is the same whichever lead the cart holds (no lead's existence is probed).
func TestCheckout_RefusalsAnswerTheWholeCart(t *testing.T) {
	t.Parallel()
	one := ids.NewV7().String()
	code, body := checkoutRequest(t, buyerPerms, team{}, ports.CheckoutBody{LeadIDs: []string{one, one}})
	require.Equal(t, http.StatusUnprocessableEntity, code, body)
	require.Contains(t, body, "invalid_lines")

	code, body = checkoutRequest(t, buyerPerms, team{}, ports.CheckoutBody{LeadIDs: []string{"not-a-uuid"}})
	require.Equal(t, http.StatusBadRequest, code, body)

	code, body = checkoutRequest(t, buyerPerms, team{}, ports.CheckoutBody{LeadIDs: []string{one}})
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "paid_mode_unavailable", "a company with no account cannot buy: the cart is refused whole")

	code, body = checkoutRequest(t, buyerPerms, team{}, ports.CheckoutBody{LeadIDs: []string{one}, AssignToMembershipID: ids.NewV7().String()})
	require.Equal(t, http.StatusForbidden, code, body)
	require.Contains(t, body, "assign_not_allowed", "and a lead the company cannot see is not a 404: the verdict does not depend on the cart")
}

type noRequests struct{}

func (noRequests) Handle(_ context.Context, _ command.RequestPurchaseCommand) (command.RequestPurchaseResult, error) {
	return command.RequestPurchaseResult{}, errors.New("no purchase is asked of a refused cart")
}

type noRoom struct{}

func (noRoom) Capacity(context.Context, platformlead.TenantID) (command.Capacity, error) {
	return command.Capacity{}, nil
}
