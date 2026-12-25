package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PeopleApproverResolver names who is told of a request whose member has no manager: the Active holders of the
// company decide permission (and the administrators) who outrank the requester, at most twenty.
type PeopleApproverResolver interface {
	PeopleApprovers(ctx context.Context, tenantID tenancy.ID, permission string, requester memberid.ID) ([]memberid.ID, error)
}
