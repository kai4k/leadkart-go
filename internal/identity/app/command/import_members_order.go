package command

import "github.com/leadkart/leadkart-go/internal/common/email"

// orderByManager is the order a chunk's rows are decided and created in: a row whose manager is
// another row of the chunk (matched by normalised email; the first row holding an address
// stands for it) comes after that row, so the manager's new id is known when its report is
// placed (Kahn's algorithm, ties in row order). Rows on a cycle of managers inside the chunk are
// cyclic; they follow every row that is not, and the rows hanging under a cycle (not on it)
// follow them, each after its manager. A row naming itself, or an address that does not parse,
// adds no edge.
func orderByManager(rows []ImportMemberRow) (order []int, cyclic map[int]bool) {
	manager := inChunkManagers(rows)
	reports := make([][]int, len(rows))
	for i, m := range manager {
		if m >= 0 {
			reports[m] = append(reports[m], i)
		}
	}
	placed := make([]bool, len(rows))
	order = make([]int, 0, len(rows))
	// release appends the rows reachable from roots, each after its manager.
	release := func(roots []int) {
		queue := roots
		for len(queue) > 0 {
			i := queue[0]
			queue = queue[1:]
			placed[i] = true
			order = append(order, i)
			queue = append(queue, reports[i]...)
		}
	}
	var roots []int
	for i, m := range manager {
		if m < 0 {
			roots = append(roots, i)
		}
	}
	release(roots)
	// What is left sits on a cycle or under one: a row is on a cycle when its managers lead back
	// to it.
	cyclic = map[int]bool{}
	for i := range rows {
		if !placed[i] && onCycle(manager, i) {
			cyclic[i] = true
		}
	}
	var under []int
	for i := range rows {
		if cyclic[i] {
			placed[i] = true
			order = append(order, i)
			for _, r := range reports[i] {
				if !cyclic[r] {
					under = append(under, r)
				}
			}
		}
	}
	release(under)
	return order, cyclic
}

// inChunkManagers is, per row, the index of the row that is its manager, or -1.
func inChunkManagers(rows []ImportMemberRow) []int {
	first := make(map[string]int, len(rows))
	own := make([]string, len(rows))
	for i, r := range rows {
		if a, err := email.New(r.Email); err == nil {
			own[i] = a.String()
			if _, dup := first[own[i]]; !dup {
				first[own[i]] = i
			}
		}
	}
	manager := make([]int, len(rows))
	for i, r := range rows {
		manager[i] = -1
		a, err := email.New(r.ManagerEmail)
		if r.ManagerEmail == "" || err != nil || a.String() == own[i] {
			continue
		}
		if m, ok := first[a.String()]; ok && m != i {
			manager[i] = m
		}
	}
	return manager
}

// onCycle reports whether following the managers up from i leads back to i.
func onCycle(manager []int, i int) bool {
	cur := manager[i]
	for range manager {
		switch cur {
		case -1:
			return false
		case i:
			return true
		}
		cur = manager[cur]
	}
	return false
}
