package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activitytarget"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MaxTargetPlans is how many member plans one save carries.
const MaxTargetPlans = 500

// Refusals of a targets save.
var (
	ErrTooManyPlans = errors.New("analytics targets: too many plans")
	ErrSelfTarget   = errors.New("analytics targets: a member may not set their own target")
)

// MemberNotFoundError names a member the caller may not set a target for: outside their reach or
// not in the company. Both answer alike, so the answer is no existence or rank oracle.
type MemberNotFoundError struct{ MembershipID string }

func (e *MemberNotFoundError) Error() string {
	return "analytics targets: member " + e.MembershipID + " not found"
}

// TargetPlanInput is one member's changes for the month: a nil value clears a metric.
type TargetPlanInput struct {
	MembershipID    string
	Targets         map[string]*int64
	ExpectedVersion int
}

// SetActivityTargetsCommand saves the grid of one month, all of it or none.
type SetActivityTargetsCommand struct {
	TenantID tenancy.ID
	// Actor is empty when platform staff acts inside an impersonation session.
	Actor  memberid.ID
	Reach  leadscope.Reach
	Period string
	Plans  []TargetPlanInput
}

// SetActivityTargetsHandler saves activity targets.
type SetActivityTargetsHandler struct {
	plans  activitytarget.Repository
	people activitytarget.MemberLister
	now    func() time.Time
}

// NewSetActivityTargetsHandler wires the handler.
func NewSetActivityTargetsHandler(plans activitytarget.Repository, people activitytarget.MemberLister, now func() time.Time) SetActivityTargetsHandler {
	if plans == nil || people == nil || now == nil {
		panic("command: NewSetActivityTargetsHandler plans, people and clock required")
	}
	return SetActivityTargetsHandler{plans: plans, people: people, now: now}
}

// Handle checks, in this order: the request's shape, self, reach, then each plan under the lock.
func (h SetActivityTargetsHandler) Handle(ctx context.Context, cmd SetActivityTargetsCommand) error {
	if _, err := activitytarget.ParsePeriod(cmd.Period); err != nil {
		return err
	}
	if len(cmd.Plans) > MaxTargetPlans {
		return ErrTooManyPlans
	}
	if len(cmd.Plans) == 0 {
		return nil
	}
	ids := make([]string, 0, len(cmd.Plans))
	members := make([]memberid.ID, 0, len(cmd.Plans))
	seen := map[string]bool{}
	for _, in := range cmd.Plans {
		if cmd.Actor != "" && in.MembershipID == cmd.Actor.String() {
			return ErrSelfTarget
		}
		if seen[in.MembershipID] {
			return fmt.Errorf("%w: member %s appears twice", activitytarget.ErrInvalid, in.MembershipID)
		}
		seen[in.MembershipID] = true
		ids = append(ids, in.MembershipID)
		members = append(members, memberid.ID(in.MembershipID))
	}
	if err := h.checkReach(ctx, cmd, ids); err != nil {
		return err
	}
	now := h.now().UTC()
	return h.plans.UpdateByID(ctx, cmd.TenantID, cmd.Period, members, func(stored map[memberid.ID]*activitytarget.Plan) error {
		for _, in := range cmd.Plans {
			if err := stored[memberid.ID(in.MembershipID)].Set(in.Targets, in.ExpectedVersion, cmd.Actor.String(), now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h SetActivityTargetsHandler) checkReach(ctx context.Context, cmd SetActivityTargetsCommand, ids []string) error {
	// A team reach is decided by the ids alone, so an outsider costs no read of them.
	if !cmd.Reach.Company() {
		for _, id := range ids {
			if !cmd.Reach.Covers(id, 0) {
				return &MemberNotFoundError{MembershipID: id}
			}
		}
	}
	people, err := h.people.Members(ctx, cmd.TenantID, ids, false)
	if err != nil {
		return fmt.Errorf("analytics targets: members: %w", err)
	}
	rank := make(map[string]int, len(people))
	for _, p := range people {
		rank[p.MembershipID] = p.Rank
	}
	for _, id := range ids {
		if r, ok := rank[id]; !ok || !cmd.Reach.Covers(id, r) {
			return &MemberNotFoundError{MembershipID: id}
		}
	}
	return nil
}
