//go:build integration

package pgtest

import (
	"slices"
	"strings"
	"testing"
)

// RequireSeekWalk requires a plan to be a recursive walk of LIMIT 1 seeks down index (the shape a page of a
// key whose rows the planner cannot be trusted to count takes: purchase lane PL, finding C-1): a Recursive
// Union; every read of index an Index Scan or Index Only Scan directly under a Limit (one row a seek), never
// a bitmap or sequential scan of the table, and the keysets in the Index Cond of the seeks; the only sort
// orders the walked keys (a Sort whose input reads no table), bounded by the walk's steps, never a product's
// rows. The indexes read are EXACTLY index and those in also (the key the walked rows are read back by), no other.
func RequireSeekWalk(t testing.TB, plan, index string, keysets []string, also ...string) {
	t.Helper()
	root := ParsePlan(t, plan)
	if !strings.Contains(plan, `"Node Type": "Recursive Union"`) {
		t.Errorf("the plan is not a recursive walk of seeks:\n%s", plan)
	}
	found := map[string]bool{}
	var visit func(n, parent PlanNode)
	visit = func(n, parent PlanNode) {
		switch {
		case n.NodeType == "Seq Scan" || strings.HasPrefix(n.NodeType, "Bitmap"):
			t.Errorf("the plan reads %s by a %s, not a seek:\n%s", n.Relation, n.NodeType, plan)
		case strings.HasSuffix(n.NodeType, "Sort") && readsATable(n):
			t.Errorf("the plan sorts rows of a table (%s), not only the walked keys:\n%s", n.NodeType, plan)
		}
		if n.IndexName == index {
			if parent.NodeType != "Limit" {
				t.Errorf("the plan reads %s under a %s, not a LIMIT 1 seek:\n%s", index, parent.NodeType, plan)
			}
			for _, k := range keysets {
				if strings.Contains(n.IndexCond, k) {
					found[k] = true
				}
			}
		}
		for _, c := range n.Plans {
			visit(c, n)
		}
	}
	visit(root, PlanNode{})
	for _, k := range keysets {
		if !found[k] {
			t.Errorf("the keyset %q is not in the Index Cond of a seek of %s:\n%s", k, index, plan)
		}
	}
	want := slices.Compact(slices.Sorted(slices.Values(append([]string{index}, also...))))
	if got := IndexNames(plan); !slices.Equal(got, want) {
		t.Errorf("the plan reads %v, want exactly %v:\n%s", got, want, plan)
	}
}

// readsATable reports whether n or a node beneath it reads a relation.
func readsATable(n PlanNode) bool {
	read := false
	n.Walk(func(c PlanNode) { read = read || c.Relation != "" })
	return read
}
