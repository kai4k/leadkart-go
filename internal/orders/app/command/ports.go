package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who is under a member in the reporting tree. The composition root binds it to
// Identity's reporting tree.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}
