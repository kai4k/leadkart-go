package ports

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func TestBulkSkipCode_NamesARefusalAndCallsAFailureAFailure(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "invalid_consignment_note", bulkSkipCode(fmt.Errorf("%w: docket_number mismatch", consignmentnote.ErrInvalid)))
	assert.Equal(t, "internal_error", bulkSkipCode(errors.New("crm is down")))
}

// A caller who sees every order needs no read of the notes: the request itself answers a note that is not there.
func TestBulkDispatchScope_ACompanyWideCallerCostsNoRead(t *testing.T) {
	t.Parallel()
	tid := uuid.NewString()
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, Permissions: []string{permission.IdentityPermissions.Orders.Orders.ReadAll}}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	notes := []command.BulkDispatchNote{{ConsignmentNoteID: consignmentnote.ID(uuid.NewString()), DocketNumber: "BDX-1"}}

	visible, hidden, err := notesInScope(ctx, app.Application{}, tenant.ID(tid), notes) // no query is wired: a read would panic

	require.NoError(t, err)
	assert.Equal(t, notes, visible)
	assert.Empty(t, hidden)
}
