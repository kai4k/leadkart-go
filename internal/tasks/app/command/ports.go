package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// TeamReader answers who is under a member in the reporting tree: the one read of
// Identity's reporting tree a lead scope needs (common/leadscope, ADR 0075). The composition
// root binds it to identity/adapters ReportingTreePG.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// ReportingTree adds the read of who is above a member: what the task target rule
// ([leadscope.TaskTargets]) needs.
type ReportingTree interface {
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
	// Ancestors returns the managers above the member, Depth 1 the direct one.
	Ancestors(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}
