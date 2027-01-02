package crmlead

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// FieldOwner is the gap of a customer nobody owns (lane OW, owner 2026-12-14): it is counted in
// "Complete your data" and blocks nothing; any assignment fills it.
const FieldOwner = "owner"

// ReasonImportOwner is the assignment reason of a customer given to the member its import named as
// the owner (the workbook's Owner mobile or Owner email), at the import or when that member arrives.
const ReasonImportOwner = "import: owner"

// OwnerKeys are how an import names a customer's owner: the member's mobile (E.164) and the member's
// sign-in email (lower case), either or both; zero names nobody.
type OwnerKeys struct {
	Mobile string
	Email  string
}

// IsZero reports whether the keys name nobody.
func (k OwnerKeys) IsZero() bool { return k == OwnerKeys{} }

// matches reports whether other names one of k's keys.
func (k OwnerKeys) matches(other OwnerKeys) bool {
	return (k.Mobile != "" && k.Mobile == other.Mobile) || (k.Email != "" && k.Email == other.Email)
}

// PendingOwner returns the owner an imported customer waits for (lane OW): the keys its import named
// that matched no member yet; zero when it waits on nobody.
func (l *CrmLead) PendingOwner() OwnerKeys { return l.pendingOwner }

// AwaitOwner records that an imported customer nobody owns waits for the member its import named
// (keys: an E.164 Indian mobile, a lower-case email, either or both). It is the customer's own note and
// records no event; [CrmLead.ClaimOwner] ends it when that member arrives, and any assignment ends it
// too (a hand assignment wins). Returns [ErrInvalid] for a lead that is not an imported customer, one
// already owned, or a key that is not one.
func (l *CrmLead) AwaitOwner(keys OwnerKeys) error {
	if l.origin == nil || l.assigneeMembershipID != "" {
		return fmt.Errorf("%w: only an imported customer nobody owns waits on an owner", ErrInvalid)
	}
	if keys.Mobile != "" && !isOwnerMobile(keys.Mobile) {
		return fmt.Errorf("%w: owner mobile is not an E.164 Indian mobile", ErrInvalid)
	}
	if keys.Email != "" {
		if a, err := email.New(keys.Email); err != nil || a.String() != keys.Email {
			return fmt.Errorf("%w: owner email is not an address in its stored form", ErrInvalid)
		}
	}
	l.pendingOwner = keys
	return nil
}

// ClaimOwner gives the customer to member, the member who holds one of the keys it waits on: assigned by
// whoever imported it (the importing member or the LeadKart operator), reason [ReasonImportOwner], in
// batchID. It answers whether anything changed: false when the customer waits on none of keys. The wait
// ends either way; a customer someone owns already keeps its owner.
func (l *CrmLead) ClaimOwner(keys OwnerKeys, member, batchID string, now time.Time) (bool, error) {
	if !l.pendingOwner.matches(keys) {
		return false, nil
	}
	if l.assigneeMembershipID != "" {
		l.pendingOwner = OwnerKeys{}
		return true, nil
	}
	operator := ""
	if l.createdByMembershipID == "" {
		operator = l.operatorPersonID.String()
	}
	if err := l.assign(member, l.createdByMembershipID, operator, ReasonImportOwner, batchID, false, now); err != nil {
		return false, err
	}
	return true, nil
}

// isOwnerMobile is the member mobile rule, the one rule of an Indian mobile (phone.ParseIndianMobile) in its
// stored E.164 form.
func isOwnerMobile(s string) bool {
	n, ok := phone.ParseIndianMobile(s)
	return ok && n.String() == s
}

// OwnerKeySet is a set of member keys to look the waiting customers up by: mobiles (E.164) and emails
// (lower case).
type OwnerKeySet struct {
	Mobiles []string
	Emails  []string
}

// IsEmpty reports whether the set names no key.
func (s OwnerKeySet) IsEmpty() bool { return len(s.Mobiles) == 0 && len(s.Emails) == 0 }

// OwnerWaits finds and settles the imported customers waiting on their owner (lane OW). It is apart from
// [Repository] because only the owner relink asks it. Every method joins the ambient unit of work.
type OwnerWaits interface {
	// ListIDsByPendingOwners answers the customers of tenantID waiting on one of keys, in id order,
	// those after `after` ("" from the start), at most limit of them.
	ListIDsByPendingOwners(ctx context.Context, tenantID tenancy.ID, keys OwnerKeySet, after ID, limit int) ([]ID, error)
	// ListPendingOwners locks the customers of tenantID among ids that still wait on an owner (in id order)
	// and answers the keys each waits on; a customer that waits on nobody is absent.
	ListPendingOwners(ctx context.Context, tenantID tenancy.ID, ids []ID) (map[ID]OwnerKeys, error)
	// UpdateByIDs locks the leads of tenantID among ids (in id order), calls updateFn on each, and
	// persists the ones that answer (true, nil) in one statement, draining their events together. Only
	// the owner may change: the assignee and the keys waited on (any other event is refused). (_, err)
	// rolls back all; an id that is not the tenant's is skipped.
	UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []ID, updateFn func(*CrmLead) (bool, error)) error
}

// OnlyAssignmentsPending reports whether every event the lead recorded since it was loaded is an
// assignment: what a store of the owner columns alone keeps whole ([OwnerWaits.UpdateByIDs]).
func (l *CrmLead) OnlyAssignmentsPending() bool {
	for _, e := range l.events {
		if _, ok := e.(AssignedEvent); !ok {
			return false
		}
	}
	return true
}
