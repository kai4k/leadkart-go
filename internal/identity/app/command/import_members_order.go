package command

// orderByManager is the order a chunk's rows are decided and created in, given each row's manager
// row ([inChunkManagers]): a row whose manager is another row of the chunk comes after that row,
// so the manager's new id is known when its report is placed (Kahn's algorithm, ties in row
// order). Rows on a cycle of managers inside the chunk are cyclic; they follow every row that is
// not, and the rows hanging under a cycle (not on it) follow them, each after its manager.
func orderByManager(manager []int) (order []int, cyclic map[int]bool) {
	reports := make([][]int, len(manager))
	for i, m := range manager {
		if m >= 0 {
			reports[m] = append(reports[m], i)
		}
	}
	placed := make([]bool, len(manager))
	order = make([]int, 0, len(manager))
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
	for i := range manager {
		if !placed[i] && onCycle(manager, i) {
			cyclic[i] = true
		}
	}
	var under []int
	for i := range manager {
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

// inChunkManagers is, per row, the index of the row that is its manager, or -1: the addresses as
// the plan parsed them (normalised), the first row holding an address standing for it. A row
// naming itself, or an address that did not parse, has none.
func inChunkManagers(plans []importRowPlan) []int {
	first := make(map[string]int, len(plans))
	for i, p := range plans {
		if _, dup := first[p.email.String()]; !p.email.IsZero() && !dup {
			first[p.email.String()] = i
		}
	}
	manager := make([]int, len(plans))
	for i, p := range plans {
		manager[i] = -1
		if m, ok := first[p.manager.String()]; ok && !p.manager.IsZero() && m != i {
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
