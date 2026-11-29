package membership

import "github.com/leadkart/leadkart-go/internal/identity/domain/person"

// HandoverTo is who a leaver's work goes to (ADR 0077).
type HandoverTo string

// The three ways the admin names the receiver.
const (
	// HandoverToManager is the leaver's team lead (the nearest active manager above them).
	HandoverToManager HandoverTo = "manager"
	// HandoverToMember is a named active member.
	HandoverToMember HandoverTo = "member"
	// HandoverToAuto is the lightest-loaded of the leaver's teammates, chosen per kind of work.
	HandoverToAuto HandoverTo = "auto"
)

// Valid reports whether t is one of the three.
func (t HandoverTo) Valid() bool {
	return t == HandoverToManager || t == HandoverToMember || t == HandoverToAuto
}

// HandoverPlan is the plan a deactivation carries for the leaver's work. The zero value (empty ID)
// means no plan. Target is the member the work goes to when To is manager or member, and the
// fallback when To is auto and nobody qualifies. Candidates are the teammates auto picks from,
// per kind: identity resolves them (who holds the permission to work that kind), the module that
// owns the records picks the lightest-loaded of them.
type HandoverPlan struct {
	ID string
	// RequestedBy is the admin who deactivated; empty when platform staff did, who are no member of
	// the company: OperatorPersonID is then the platform person the moves are stamped with.
	RequestedBy      ID
	OperatorPersonID person.ID
	To               HandoverTo
	Target           ID
	// Reason is the reason every row the hand-over writes carries ("Left the company: …"), already cut
	// to fit every column it lands in: the modules write it as given.
	Reason string
	// Lead is the leaver's team lead (the default receiver of their reports); not on the event.
	Lead      ID
	LeadCands []ID
	TaskCands []ID
}

// IsZero reports whether there is no plan.
func (p HandoverPlan) IsZero() bool { return p.ID == "" }
