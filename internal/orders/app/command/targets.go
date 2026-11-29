package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// MaxTargetPlans is how many member plans one grid save carries.
const MaxTargetPlans = 500

// Refusals of a targets save, each with its stable wire code in the port.
var (
	ErrTooManyPlans  = errors.New("orders targets: too many plans")
	ErrPeriodLocked  = errors.New("orders targets: period is locked")
	ErrReasonNeeded  = errors.New("orders targets: a reason is required")
	ErrSelfTarget    = errors.New("orders targets: a member may not set their own target")
	ErrProductClosed = errors.New("orders targets: product is not active")
)

// NotEligibleError names a member that cannot be given a target: outside the caller's team,
// not in the company, or inactive with no plan yet.
type NotEligibleError struct{ MembershipID string }

func (e *NotEligibleError) Error() string {
	return "orders targets: member " + e.MembershipID + " is not eligible"
}

// VersionConflictError is a plan changed since the caller read it.
type VersionConflictError struct {
	MembershipID   string
	CurrentVersion int
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("orders targets: plan of %s is at version %d", e.MembershipID, e.CurrentVersion)
}

// TargetLineInput is a product line of a plan.
type TargetLineInput struct {
	ProductID string
	Quantity  int64
}

// TargetPlanInput is one member's plan in a save. Lines nil keeps the stored lines.
type TargetPlanInput struct {
	MembershipID    string
	ValuePaise      *int64
	Lines           *[]TargetLineInput
	ExpectedVersion int
}

// SetTargetsCommand saves a month's plans in one transaction (the grid).
type SetTargetsCommand struct {
	TenantID tenant.ID
	Period   string
	Actor    membership.ID
	// ActSub names the platform operator when platform staff acts (Actor is then empty).
	ActSub string
	Reason string
	Plans  []TargetPlanInput
	// Anyone is the Owner and Admin tier: they may set any member and edit a past month.
	Anyone bool
	// InScope reports whether the member is one the caller may set (inside their team scope).
	// Ignored when Anyone.
	InScope func(member string) bool
}

// SetTargetsHandler saves target plans.
type SetTargetsHandler struct {
	plans    targetplan.Repository
	people   targetplan.MemberLister
	products targetplan.Products
	offset   func(ctx context.Context, tenantID tenant.ID) (int, error)
	now      func() time.Time
}

// NewSetTargetsHandler wires the handler. offset answers the company's business-day offset
// from UTC in minutes (its commerce policy), which decides which month is "past".
func NewSetTargetsHandler(
	plans targetplan.Repository, people targetplan.MemberLister, products targetplan.Products,
	offset func(ctx context.Context, tenantID tenant.ID) (int, error), now func() time.Time,
) SetTargetsHandler {
	if plans == nil || people == nil || products == nil || offset == nil {
		panic("command: NewSetTargetsHandler plans, people, products and offset required")
	}
	if now == nil {
		now = time.Now
	}
	return SetTargetsHandler{plans: plans, people: people, products: products, offset: offset, now: now}
}

// Handle checks every plan, then saves all of them or none.
func (h SetTargetsHandler) Handle(ctx context.Context, cmd SetTargetsCommand) error {
	period, err := targetplan.ParsePeriod(cmd.Period)
	if err != nil {
		return err
	}
	if len(cmd.Plans) > MaxTargetPlans {
		return ErrTooManyPlans
	}
	now := h.now().UTC()
	if err := h.checkPeriod(ctx, cmd, period, now); err != nil {
		return err
	}
	members, productIDs, err := checkPlans(cmd)
	if err != nil {
		return err
	}
	known, err := h.checkPeople(ctx, cmd.TenantID, members)
	if err != nil {
		return err
	}
	if err := h.checkProducts(ctx, cmd.TenantID, productIDs); err != nil {
		return err
	}
	change := targetplan.Change{Actor: cmd.Actor, ActSub: cmd.ActSub, Reason: cmd.Reason}
	return h.plans.UpdateMonth(ctx, cmd.TenantID, period, members, func(stored map[membership.ID]*targetplan.Plan) (bool, error) {
		changed := false
		for _, in := range cmd.Plans {
			did, err := applyPlan(stored[membership.ID(in.MembershipID)], in, known[in.MembershipID].Active, change, now)
			if err != nil {
				return false, err
			}
			changed = changed || did
		}
		return changed, nil
	})
}

// checkPeriod locks a past month: only the Owner and Admin tier edit one, and with a reason.
func (h SetTargetsHandler) checkPeriod(ctx context.Context, cmd SetTargetsCommand, period targetplan.Period, now time.Time) error {
	off, err := h.offset(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("orders targets: policy: %w", err)
	}
	if period >= targetplan.PeriodOf(expiry.BusinessDay(now, off)) {
		return nil
	}
	if !cmd.Anyone {
		return ErrPeriodLocked
	}
	if cmd.Reason == "" {
		return ErrReasonNeeded
	}
	return nil
}

// checkPlans refuses a plan the caller may not set (their own, one outside their team, a member
// twice) and lists the members and the products the plans name.
func checkPlans(cmd SetTargetsCommand) (members []membership.ID, productIDs []string, err error) {
	seen := map[string]bool{}
	for _, in := range cmd.Plans {
		if cmd.Actor != "" && in.MembershipID == cmd.Actor.String() {
			return nil, nil, ErrSelfTarget
		}
		if !cmd.Anyone && (cmd.InScope == nil || !cmd.InScope(in.MembershipID)) {
			return nil, nil, &NotEligibleError{MembershipID: in.MembershipID}
		}
		if seen[in.MembershipID] {
			return nil, nil, fmt.Errorf("%w: member %s appears twice", targetplan.ErrInvalidPlan, in.MembershipID)
		}
		seen[in.MembershipID] = true
		members = append(members, membership.ID(in.MembershipID))
		if in.Lines == nil {
			continue
		}
		for _, l := range *in.Lines {
			if !slices.Contains(productIDs, l.ProductID) {
				productIDs = append(productIDs, l.ProductID)
			}
		}
	}
	return members, productIDs, nil
}

// checkPeople reads the members asked: one that is not in the company is not eligible.
func (h SetTargetsHandler) checkPeople(ctx context.Context, tenantID tenant.ID, members []membership.ID) (map[string]targetplan.Member, error) {
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.String())
	}
	people, err := h.people.Members(ctx, tenantID, ids, false)
	if err != nil {
		return nil, fmt.Errorf("orders targets: members: %w", err)
	}
	known := make(map[string]targetplan.Member, len(people))
	for _, p := range people {
		known[p.MembershipID] = p
	}
	for _, id := range ids {
		if _, ok := known[id]; !ok {
			return nil, &NotEligibleError{MembershipID: id}
		}
	}
	return known, nil
}

// checkProducts refuses a product line that names a product that is not active.
func (h SetTargetsHandler) checkProducts(ctx context.Context, tenantID tenant.ID, productIDs []string) error {
	if len(productIDs) == 0 {
		return nil
	}
	active, err := h.products.ActiveProducts(ctx, tenantID, productIDs)
	if err != nil {
		return fmt.Errorf("orders targets: products: %w", err)
	}
	for _, p := range productIDs {
		if !active[p] {
			return ErrProductClosed
		}
	}
	return nil
}

// applyPlan sets one member's plan; an inactive member keeps their plan but gets no new one.
func applyPlan(p *targetplan.Plan, in TargetPlanInput, active bool, change targetplan.Change, now time.Time) (bool, error) {
	lines := p.Lines()
	if in.Lines != nil {
		lines = lines[:0]
		for _, l := range *in.Lines {
			lines = append(lines, targetplan.Line{ProductID: l.ProductID, Quantity: l.Quantity})
		}
	}
	if p.Version() == 0 && !active && (in.ValuePaise != nil || len(lines) > 0) {
		return false, &NotEligibleError{MembershipID: in.MembershipID}
	}
	did, err := p.Set(targetplan.SetInput{
		ValuePaise: in.ValuePaise, Lines: lines, ExpectedVersion: in.ExpectedVersion, Change: change, Now: now,
	})
	if errors.Is(err, targetplan.ErrVersionConflict) {
		return false, &VersionConflictError{MembershipID: in.MembershipID, CurrentVersion: p.Version()}
	}
	return did, err
}
