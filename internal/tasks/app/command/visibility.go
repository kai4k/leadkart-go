package command

import (
	"slices"

	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// Visibility is the caller's work-item scope as a command takes it (ADR 0076 W8): the check runs
// inside the command, on the row the command has locked, so a reassignment that lands between a
// handler's pre-read and the write cannot slip an out-of-scope task through. A task is visible
// when it is assigned to one of Members (nil Members means nobody), or when AssignedBy made the
// assignment ("assigned by me", section 2.3). A nil *Visibility on a command means unrestricted:
// read_all callers, operators and system callers.
type Visibility struct {
	Members    []string
	AssignedBy string
}

// allows reports whether the work item is visible; a nil Visibility sees everything.
func (v *Visibility) allows(w *workitem.WorkItem) bool {
	if v == nil {
		return true
	}
	if slices.Contains(v.Members, w.AssignedToMembershipID()) {
		return true
	}
	return v.AssignedBy != "" && v.AssignedBy == w.AssignedByMembershipID()
}

// guard turns an out-of-scope task into [workitem.ErrNotFound], exactly as for one that does not
// exist, so every command answers 404 before it does anything else (ADR 0076 W2, V10).
func (v *Visibility) guard(w *workitem.WorkItem) error {
	if v.allows(w) {
		return nil
	}
	return workitem.ErrNotFound
}
