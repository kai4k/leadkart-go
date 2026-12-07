// Package hierarchy is the one description of the reporting tree (ADR 0076 H1-H9):
// each member of a company has at most one manager, and that tree alone decides
// whose records a manager sees. Every module reads the tree through [Reader];
// the implementation lives in the composition root, because the tree is Identity's
// data and no other module may read its schema.
//
// The tree includes members who have left and passes through them (H4): leaving
// never clears reports_to, so a leaver's records stay visible to the chain above
// them and the reports of a manager who left stay visible to the managers above.
// An inactive member (ADR 0079: switched off, still with the company) is a node
// like any other. A caller that needs people still with the company (an
// assignment target) filters on [Node.Left].
package hierarchy

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MaxReportingDepth is the deepest reporting chain a company may have (ADR 0076
// H8): the identity command refuses a deeper tree at write time, the database
// trigger on identity.tenant_memberships.reports_to refuses it for writes that
// bypass the command, and the read walk is cut at it so a bad row can never make
// a request loop.
const MaxReportingDepth = 64

// Node is one member of a subtree.
type Node struct {
	// ID is the membership id, canonical lower-case UUID text.
	ID string
	// Left is true for a member who has left; they stay in the tree (H4).
	Left bool
	// Depth is 0 for the member the walk started from, 1 for their direct reports.
	Depth int
}

// Reader reads the tree of one company. All answers are tenant-scoped.
type Reader interface {
	// Subtree returns the member and everyone under them at any depth, active or
	// not, each once, member first. An unknown member yields an empty slice. When
	// the walk meets a cycle or the depth cap it returns what it found and reports
	// the truncation (ERROR log plus the counter leadkart.hierarchy.walk_truncated);
	// it never loops and never widens a scope.
	Subtree(ctx context.Context, tenantID tenancy.ID, memberID string) ([]Node, error)

	// Ancestors returns the members above memberID, nearest first: the manager at Depth 1, the
	// manager's manager at Depth 2, and so on to the top, left or not (H4), each once and never
	// the member themself. It walks the same reports_to links as Subtree, upward, so X is among
	// the Ancestors of R exactly when R is in X's Subtree (and X is not R). An unknown member, or
	// one with no manager, yields an empty slice. A cycle or the depth cap ends the walk with what
	// it found and is reported as Subtree reports it.
	Ancestors(ctx context.Context, tenantID tenancy.ID, memberID string) ([]Node, error)

	// EffectiveManager returns the nearest ACTIVE member above memberID (H5): the
	// manager when active, else the manager's manager, and so on. When nobody
	// above is active it returns the company's active Company Owner, and "" only
	// when the company has none either. It is computed when asked and never stored.
	EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error)
}

// IDs returns the ids of nodes, in order.
func IDs(nodes []Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}
