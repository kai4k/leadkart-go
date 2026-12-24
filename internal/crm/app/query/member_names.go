package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MemberNameReader names the company's members, leavers too, by membership id; an unknown id is left out.
type MemberNameReader interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]string, error)
}
