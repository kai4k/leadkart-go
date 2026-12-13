package membership

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportedMember is one row of a bulk import (plan 2026-12-07), as the import handler decided
// it: the new membership's ids, the import that creates it, its roles and its manager.
type ImportedMember struct {
	ID       ID
	PersonID person.ID
	TenantID tenant.ID
	// CreatedBy is the importing member; zero when platform staff import inside the operator
	// scope (they have no membership in the company), as for [New].
	CreatedBy ID
	// ImportID is the bulk import (a UUID the wizard chose); stored canonical.
	ImportID string
	// RoleIDs are the roles of the row; no role twice.
	RoleIDs []role.ID
	// ReportsTo is the manager; zero = top of the tree. Never the member itself.
	ReportsTo ID
	// ReportsToActive is whether the manager is an Active member now (an existing one; a manager
	// created in the same chunk starts Inactive): the fact the registered event carries.
	ReportsToActive bool
	// Mobile is the row's mobile as typed ([ParseMobile]); blank for none.
	Mobile string
}

// NewImported constructs a membership added by a bulk import: [StatusInactive] (the admin
// activates imported members as a next step, which issues their passwords), with the row's
// roles and manager and the import that created it. It records [Registered] like [New]; the
// repository's drain batches a chunk's into one integration event, and the manager change of a new
// member is recorded in the reporting-line history by the handler. Returns
// [ErrInvalid] (wrapped) on a zero id, a non-UUID id, role or import id, a duplicate role, a
// member reporting to itself, or a member created by itself.
func NewImported(in ImportedMember, now time.Time) (*Membership, error) {
	if in.ID.IsZero() || in.PersonID.IsZero() || in.TenantID.IsZero() {
		return nil, fmt.Errorf("%w: id, person and tenant required", ErrInvalid)
	}
	id, err := ParseID(string(in.ID))
	if err != nil {
		return nil, err
	}
	importID, err := ids.Canonical(in.ImportID)
	if err != nil {
		return nil, fmt.Errorf("%w: import id %q is not a UUID", ErrInvalid, in.ImportID)
	}
	createdBy, err := optionalID(in.CreatedBy)
	if err != nil {
		return nil, err
	}
	reportsTo, err := optionalID(in.ReportsTo)
	if err != nil {
		return nil, err
	}
	mobile, err := ParseMobile(in.Mobile)
	if err != nil {
		return nil, err
	}
	switch {
	case createdBy == id:
		return nil, fmt.Errorf("%w: createdBy cannot equal id", ErrInvalid)
	case reportsTo == id:
		return nil, fmt.Errorf("%w: cannot report to self", ErrInvalid)
	}
	roles := make([]role.ID, 0, len(in.RoleIDs))
	for _, raw := range in.RoleIDs {
		r, err := role.ParseID(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%w: role id %q is not a UUID", ErrInvalid, raw)
		}
		if slices.Contains(roles, r) {
			return nil, fmt.Errorf("%w: role %s given twice", ErrInvalid, r)
		}
		roles = append(roles, r)
	}
	m := &Membership{
		id:               id,
		personID:         in.PersonID,
		tenantID:         in.TenantID,
		status:           StatusInactive,
		joinedAt:         now.UTC(),
		roleAssignments:  roles,
		reportsTo:        reportsTo,
		createdBy:        createdBy,
		importID:         importID,
		mobile:           mobile,
		mobileSetByAdmin: mobile != "", // the team import is an admin's
	}
	m.record(Registered{
		MembershipID: id, PersonID: in.PersonID, TenantID: in.TenantID, ReportsTo: reportsTo,
		ReportsToActive: !reportsTo.IsZero() && in.ReportsToActive, Source: SourceImport, CreatedBy: createdBy, ImportID: importID, At: m.joinedAt,
	})
	return m, nil
}

// optionalID canonicalises an optional membership id: zero stays zero.
func optionalID(raw ID) (ID, error) {
	if raw.IsZero() {
		return "", nil
	}
	return ParseID(string(raw))
}
