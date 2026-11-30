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

// HandoverReach is how far the deactivating caller's write scope reaches for one kind of work (ADR
// 0075/0076 W5): the whole company, their team (their own subtree), or only themself. A hand-over
// never moves work to someone outside it, at planning time and again when the work moves.
type HandoverReach struct {
	All  bool
	Team bool
}

// HandoverPlan is the plan a deactivation carries for the leaver's work. The zero value (empty ID)
// means no plan. Target is the member the work goes to when To is manager or member, and the
// fallback when To is auto. Manager is "the team lead" for the work: the nearest member up the
// leaver's chain who may take every kind of it (else a Company Owner who may), empty when nobody
// may; it is the next receiver after a named member who can no longer take it. Candidates are the
// teammates auto picks from, per kind: identity resolves them (who holds the permission to work that
// kind, inside the caller's scope), the module that owns the records picks the lightest-loaded.
type HandoverPlan struct {
	ID string
	// RequestedBy is the admin who deactivated; empty when platform staff did, who are no member of
	// the company: OperatorPersonID is then the platform person the moves are stamped with.
	RequestedBy      ID
	OperatorPersonID person.ID
	To               HandoverTo
	Target           ID
	Manager          ID
	// Reason is the reason every row the hand-over writes carries ("Left the company: …"), already cut
	// to fit every column it lands in: the modules write it as given.
	Reason string
	// LeadReach and TaskReach are the caller's write scope for leads and tasks: the modules re-check
	// every receiver against them when the work moves.
	LeadReach HandoverReach
	TaskReach HandoverReach
	// Lead is the leaver's team lead (the default receiver of their reports); not on the event.
	Lead      ID
	LeadCands []ID
	TaskCands []ID
}

// IsZero reports whether there is no plan.
func (p HandoverPlan) IsZero() bool { return p.ID == "" }

// PlannedHandover is what a deactivation would decide for a member, by the same rules (the dialog's
// preview): the team lead their reports go to by default, who "the team lead" means for the work, how
// many direct reports they have, and how many teammates auto-assign would choose from.
type PlannedHandover struct {
	TeamLead       ID
	WorkManager    ID
	DirectReports  int
	AutoCandidates int
}
