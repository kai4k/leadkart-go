package authn_test

import (
	"testing"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

func TestExportCaller_IsTheEffectiveTenantAndTheMember(t *testing.T) {
	t.Parallel()
	_, _, ok := authn.ExportCaller(t.Context())
	assert.False(t, ok, "no claims, no caller")

	scoped := uuid.NewString()
	ctx := authn.WithClaims(t.Context(), &tokenclaims.Claims{MembershipID: "m-1", TenantID: uuid.NewString()})
	tid, member, ok := authn.ExportCaller(tenancy.WithID(ctx, tenancy.ID(scoped)))
	require.True(t, ok)
	assert.Equal(t, tenancy.ID(scoped), tid, "an operator's export counts against the company it reads")
	assert.Equal(t, "m-1", member)

	_, member, ok = authn.ExportCaller(authn.WithClaims(t.Context(), &tokenclaims.Claims{RegisteredClaims: jwtv5.RegisteredClaims{Subject: "p-1"}}))
	assert.True(t, ok)
	assert.Equal(t, "p-1", member, "a token without a membership is capped by its subject")
}
