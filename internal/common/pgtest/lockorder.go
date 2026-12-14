//go:build integration

package pgtest

import "testing"

// lockProbePath are the nodes that may stand between a nested loop and the lock it takes per outer row: each
// passes the probed row on as it comes. A Hash, a Materialize or a Sort there would read (and lock) the inner
// side apart from the outer order.
var lockProbePath = map[string]bool{"LockRows": true, "Subquery Scan": true, "Result": true, "Limit": true}

// RequireLocksInKeyOrder requires a statement that locks rows by a list of keys to lock them one at a time, in
// the order of the sorted keys: the plan's one LockRows sits on the inner side of a Nested Loop, reached through
// nodes that pass each probed row on (a Subquery Scan, a Limit), and the loop's outer side sorts the keys and
// holds no lock. A nested loop keeps its outer order, so the rows are locked in key order, and two writers that
// lock overlapping lists never deadlock on one another. Nodes above the loop (an UPDATE, a join, a final sort)
// do not change the order the locks were taken in.
func RequireLocksInKeyOrder(t testing.TB, plan, what string) {
	t.Helper()
	root := ParsePlan(t, plan)
	if n := countNodes(root, "LockRows"); n != 1 {
		t.Errorf("%s takes its locks in %d LockRows nodes, want 1:\n%s", what, n, plan)
		return
	}
	loop, ok := lockingLoop(root)
	if !ok {
		t.Errorf("%s does not lock one probed row at a time on the inner side of a nested loop:\n%s", what, plan)
		return
	}
	outer := loop.Plans[0]
	if countNodes(outer, "Sort") == 0 {
		t.Errorf("%s locks its rows in the order the keys came, not sorted:\n%s", what, plan)
	}
	if countNodes(outer, "LockRows") != 0 {
		t.Errorf("%s locks before it orders the keys:\n%s", what, plan)
	}
}

// lockingLoop finds the Nested Loop whose inner side reaches the plan's LockRows through lockProbePath nodes.
func lockingLoop(n PlanNode) (PlanNode, bool) {
	if n.NodeType == "Nested Loop" && len(n.Plans) == 2 && reachesLock(n.Plans[1]) {
		return n, true
	}
	for _, c := range n.Plans {
		if loop, ok := lockingLoop(c); ok {
			return loop, true
		}
	}
	return PlanNode{}, false
}

// reachesLock reports whether n is the LockRows, or passes rows on to it through lockProbePath nodes only.
func reachesLock(n PlanNode) bool {
	if !lockProbePath[n.NodeType] {
		return false
	}
	if n.NodeType == "LockRows" {
		return true
	}
	for _, c := range n.Plans {
		if reachesLock(c) {
			return true
		}
	}
	return false
}

func countNodes(n PlanNode, nodeType string) int {
	c := 0
	n.Walk(func(m PlanNode) {
		if m.NodeType == nodeType {
			c++
		}
	})
	return c
}
