package ports

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// An import has one author (preflight H1): the member acting in their own company, else LeadKart
// staff's person, never the impersonation session's synthetic membership.
func TestImportActor_AMemberOrLeadKartStaff(t *testing.T) {
	t.Parallel()
	tid, member, operator := uuid.NewString(), uuid.New(), uuid.New()
	withClaims := func(c *jwt.Claims) *http.Request {
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
		return httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/inventory/products/bulk", strings.NewReader("{}"))
	}

	got, ok := importActor(withClaims(&jwt.Claims{MembershipID: member.String(), TenantID: tid, TenantSlug: "acme"}).Context())
	require.True(t, ok)
	require.Equal(t, bulkimport.Actor{MembershipID: member}, got)

	imp := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme", Act: &jwt.ActClaim{Sub: operator.String(), SessionID: "s"}}
	got, ok = importActor(withClaims(imp).Context())
	require.True(t, ok)
	require.Equal(t, bulkimport.Actor{OperatorPersonID: operator}, got)
}

func TestImportCaller_NoCompanyIsUnauthenticated(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/inventory/batches/bulk", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	_, _, ok := importCaller(w, r)
	require.False(t, ok)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}
