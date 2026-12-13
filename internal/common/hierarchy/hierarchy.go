// Package hierarchy is the one description of the reporting tree (ADR 0076 H1-H9):
// each member of a company has at most one manager, and that tree alone decides
// whose records a manager sees. Each module reads the tree through its own port
// (TeamReader), which Identity's reporting-tree adapter satisfies: the tree is Identity's data
// and no other module may read its schema. This package holds only the shared shape.
//
// The tree includes members who have left and passes through them (H4): leaving
// never clears reports_to, so a leaver's records stay visible to the chain above
// them and the reports of a manager who left stay visible to the managers above.
// An inactive member (ADR 0079: switched off, still with the company) is a node
// like any other. A caller that needs people still with the company (an
// assignment target) filters on [Node.Left].
package hierarchy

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

// IDs returns the ids of nodes, in order.
func IDs(nodes []Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}
