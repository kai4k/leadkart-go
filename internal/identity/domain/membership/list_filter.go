package membership

import "github.com/leadkart/leadkart-go/internal/identity/domain/role"

// ManagerFilter narrows a members listing by the state of the member's manager link
// (ADR 0076 L8: the members list flags "reports to a manager who left").
type ManagerFilter string

// The manager filters of the users list (?manager=).
const (
	ManagerAny ManagerFilter = ""
	// ManagerNone: members with no manager (the top of a tree).
	ManagerNone ManagerFilter = "none"
	// ManagerLeft: members whose manager has left the company (the leaver's reports waiting to move).
	// A switched-off manager is still with the company, so their reports are not listed (ADR 0079).
	ManagerLeft ManagerFilter = "left"
)

// ParseManagerFilter reads the ?manager= query value; empty is [ManagerAny].
func ParseManagerFilter(s string) (ManagerFilter, bool) {
	switch f := ManagerFilter(s); f {
	case ManagerAny, ManagerNone, ManagerLeft:
		return f, true
	}
	return ManagerAny, false
}

// SortField is what the members listing is ordered by.
type SortField string

// The members listing's sort fields; the zero value is [SortAdded].
const (
	// SortAdded: when the membership was created.
	SortAdded SortField = "added"
	// SortName: first and last name, ignoring case.
	SortName SortField = "name"
	// SortJoinedOn: the joining date; members with none come last either way.
	SortJoinedOn SortField = "joined_on"
)

// ListFilter is every narrowing of the members listing; the zero value is "every member of the
// listing's status". Filters combine with AND.
type ListFilter struct {
	// Status selects active, inactive, left or all members; the zero value is the active listing.
	Status StatusFilter
	// ReportsTo keeps the direct reports of one member, of any status the listing allows.
	ReportsTo ID
	// Manager keeps members by the state of their manager link.
	Manager ManagerFilter
	// RoleID keeps the holders of one role.
	RoleID role.ID
	// Query keeps the members whose name, email, designation or department contains it, ignoring case
	// (C3-2); "" is no search. The port bounds it to 2..100 characters.
	Query string
	// ImportID keeps the members one bulk import created (canonical UUID); "" is no filter.
	ImportID string
	// Department keeps the members of one department, ignoring case; "" is no filter.
	Department string
	// EmploymentType keeps the members of one employment type; "" is no filter.
	EmploymentType EmploymentType
	// Sort and Ascending order the listing; the zero value is newest added first.
	Sort      SortField
	Ascending bool
}

// Narrowed reports whether any filter beyond the status, or any order but newest added first, is set
// (those listings read through the filtered statement; the plain ones keep the ADR 0038
// partial-index path).
func (f ListFilter) Narrowed() bool {
	return !f.ReportsTo.IsZero() || f.Manager != ManagerAny || f.RoleID != "" || f.Query != "" || f.ImportID != "" ||
		f.Department != "" || f.EmploymentType != "" || f.Ascending || (f.Sort != "" && f.Sort != SortAdded)
}
