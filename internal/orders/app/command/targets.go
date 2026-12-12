package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

// MaxTargetPlans is how many member plans one save carries.
const MaxTargetPlans = 500

// MaxTargetPeriods is how many months one save spans: a quarter spread over its months.
const MaxTargetPeriods = 3

// Refusals of a targets save, each with its stable wire code in the port.
var (
	ErrTooManyPlans   = errors.New("orders targets: too many plans")
	ErrTooManyPeriods = errors.New("orders targets: too many months")
	ErrPeriodLocked   = errors.New("orders targets: period is locked")
	ErrReasonNeeded   = errors.New("orders targets: a reason is required")
	ErrSelfTarget     = errors.New("orders targets: a member may not set their own target")
	ErrProductClosed  = errors.New("orders targets: product is not active")
)

// MemberNotFoundError names a member the caller may not set a target for: outside their reach
// (above them, beside them, or not in the company). Both answer 404 alike, so the answer is no
// existence or rank oracle.
type MemberNotFoundError struct{ MembershipID string }

func (e *MemberNotFoundError) Error() string {
	return "orders targets: member " + e.MembershipID + " not found"
}

// NotEligibleError names a member the caller reaches who cannot get a new plan: inactive with no
// plan for the month yet.
type NotEligibleError struct{ MembershipID string }

func (e *NotEligibleError) Error() string {
	return "orders targets: member " + e.MembershipID + " is not eligible"
}

// VersionConflictError is a plan changed since the caller read it.
type VersionConflictError struct {
	MembershipID   string
	Period         string
	CurrentVersion int
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("orders targets: plan of %s for %s is at version %d", e.MembershipID, e.Period, e.CurrentVersion)
}

// ProductInactiveError names a product line whose product is not active (or not in the
// catalogue): a target line names only a product that can be sold.
type ProductInactiveError struct{ ProductID string }

func (e *ProductInactiveError) Error() string {
	return "orders targets: product " + e.ProductID + " is not active"
}

// Is makes errors.Is(err, ErrProductClosed) true.
func (e *ProductInactiveError) Is(target error) bool { return target == ErrProductClosed }

// TargetLineInput is a product line of a plan.
type TargetLineInput struct {
	ProductID string
	Quantity  int64
}

// TargetPlanInput is one member's plan for one month in a save. Lines nil keeps the stored lines.
type TargetPlanInput struct {
	MembershipID    string
	Period          string
	ValuePaise      *int64
	Lines           *[]TargetLineInput
	ExpectedVersion int
}

// SetTargetsCommand saves plans in one transaction, all or none: the grid (one month) or a
// quarter spread over its months (up to [MaxTargetPeriods]).
type SetTargetsCommand struct {
	TenantID tenant.ID
	Actor    membership.ID
	// ActSub names the platform operator when platform staff acts (Actor is then empty).
	ActSub string
	Reason string
	Plans  []TargetPlanInput
	// Reach is whom the caller may set (authn.ResolveReach): the members under them, or, for
	// the Owner and Administrator tier, every member they outrank. A company-wide reach also
	// edits a past month, with a reason.
	Reach leadscope.Reach
}

// SetTargetsHandler saves target plans.
type SetTargetsHandler struct {
	uow      pg.UnitOfWork
	plans    targetplan.Repository
	people   targetplan.MemberLister
	products targetplan.Products
	offset   func(ctx context.Context, tenantID tenant.ID) (int, error)
	now      func() time.Time
}

// NewSetTargetsHandler wires the handler. offset answers the company's business-day offset
// from UTC in minutes (its commerce policy), which decides which month is "past"; uow holds the
// months of one save in one transaction.
func NewSetTargetsHandler(
	uow pg.UnitOfWork, plans targetplan.Repository, people targetplan.MemberLister, products targetplan.Products,
	offset func(ctx context.Context, tenantID tenant.ID) (int, error), now func() time.Time,
) SetTargetsHandler {
	if uow == nil || plans == nil || people == nil || products == nil || offset == nil {
		panic("command: NewSetTargetsHandler uow, plans, people, products and offset required")
	}
	if now == nil {
		panic("NewSetTargetsHandler requires a clock")
	}
	return SetTargetsHandler{uow: uow, plans: plans, people: people, products: products, offset: offset, now: now}
}

// Handle checks every plan, then saves all of them or none. The check order: the request's own
// shape, self (403), reach (404), the months (422 locked / reason), the people (422 inactive),
// the products (422), then the versions under the lock (409).
func (h SetTargetsHandler) Handle(ctx context.Context, cmd SetTargetsCommand) error {
	if len(cmd.Plans) > MaxTargetPlans {
		return ErrTooManyPlans
	}
	byPeriod, members, productIDs, err := checkPlans(cmd)
	if err != nil {
		return err
	}
	known, err := h.checkPeople(ctx, cmd, members)
	if err != nil {
		return err
	}
	now := h.now().UTC()
	if err := h.checkPeriods(ctx, cmd, slices.Collect(maps.Keys(byPeriod)), now); err != nil {
		return err
	}
	if err := h.checkProducts(ctx, cmd.TenantID, productIDs); err != nil {
		return err
	}
	change := targetplan.Change{Actor: cmd.Actor, ActSub: cmd.ActSub, Reason: cmd.Reason}
	periods := slices.Sorted(maps.Keys(byPeriod)) // one lock order for every save: by month, then member
	save := func(ctx context.Context) error {
		for _, period := range periods {
			if err := h.saveMonth(ctx, cmd.TenantID, period, byPeriod[period], known, change, now); err != nil {
				return err
			}
		}
		return nil
	}
	if len(periods) <= 1 {
		return save(ctx) // one month: the repository's own transaction
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, save)
}

func (h SetTargetsHandler) saveMonth(
	ctx context.Context, tenantID tenant.ID, period targetplan.Period, plans []TargetPlanInput,
	known map[string]targetplan.Member, change targetplan.Change, now time.Time,
) error {
	members := make([]membership.ID, 0, len(plans))
	for _, in := range plans {
		members = append(members, membership.ID(in.MembershipID))
	}
	err := h.plans.UpdateByPeriod(ctx, tenantID, period, members, func(stored map[membership.ID]*targetplan.Plan) (bool, error) {
		changed := false
		for _, in := range plans {
			did, err := applyPlan(stored[membership.ID(in.MembershipID)], in, known[in.MembershipID].Active, change, now)
			if err != nil {
				return false, err
			}
			changed = changed || did
		}
		return changed, nil
	})
	var stale *targetplan.StaleError
	if errors.As(err, &stale) {
		return &VersionConflictError{MembershipID: stale.MembershipID.String(), Period: stale.Period.String(), CurrentVersion: stale.CurrentVersion}
	}
	return err
}

// checkPeriods locks a past month: only a company-wide reach (the Owner and Administrator tier,
// platform staff) edits one, and with a reason.
func (h SetTargetsHandler) checkPeriods(ctx context.Context, cmd SetTargetsCommand, periods []targetplan.Period, now time.Time) error {
	off, err := h.offset(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("orders targets: policy: %w", err)
	}
	current := targetplan.PeriodOf(expiry.BusinessDay(now, off))
	for _, period := range periods {
		if period >= current {
			continue
		}
		if !cmd.Reach.Company() {
			return ErrPeriodLocked
		}
		if strings.TrimSpace(cmd.Reason) == "" {
			return ErrReasonNeeded
		}
	}
	return nil
}

// checkPlans refuses a malformed save (a bad month, a member twice in a month, too many months)
// and the caller's own plan, and groups the plans by month with the members and products named.
func checkPlans(cmd SetTargetsCommand) (map[targetplan.Period][]TargetPlanInput, []string, []string, error) {
	byPeriod := map[targetplan.Period][]TargetPlanInput{}
	seen := map[string]bool{}
	for _, in := range cmd.Plans {
		period, err := targetplan.ParsePeriod(in.Period)
		if err != nil {
			return nil, nil, nil, err
		}
		if cmd.Actor != "" && in.MembershipID == cmd.Actor.String() {
			return nil, nil, nil, ErrSelfTarget
		}
		key := in.MembershipID + "@" + period.String()
		if seen[key] {
			return nil, nil, nil, fmt.Errorf("%w: member %s appears twice in %s", targetplan.ErrInvalidPlan, in.MembershipID, period)
		}
		seen[key] = true
		byPeriod[period] = append(byPeriod[period], in)
	}
	if len(byPeriod) > MaxTargetPeriods {
		return nil, nil, nil, ErrTooManyPeriods
	}
	members := ids.Distinct(func(yield func(string) bool) {
		for _, in := range cmd.Plans {
			if !yield(in.MembershipID) {
				return
			}
		}
	})
	products := ids.Distinct(func(yield func(string) bool) {
		for _, in := range cmd.Plans {
			if in.Lines == nil {
				continue
			}
			for _, l := range *in.Lines {
				if !yield(l.ProductID) {
					return
				}
			}
		}
	})
	return byPeriod, members, products, nil
}

// checkPeople reads the members asked: one the caller does not reach, or that is not in the
// company, is [MemberNotFoundError] (the same answer for both).
func (h SetTargetsHandler) checkPeople(ctx context.Context, cmd SetTargetsCommand, members []string) (map[string]targetplan.Member, error) {
	if !cmd.Reach.Company() {
		// a team reach names its members: one outside it is refused before anything is read
		for _, id := range members {
			if !cmd.Reach.Covers(id, 0) {
				return nil, &MemberNotFoundError{MembershipID: id}
			}
		}
	}
	people, err := h.people.Members(ctx, cmd.TenantID, members, false)
	if err != nil {
		return nil, fmt.Errorf("orders targets: members: %w", err)
	}
	known := make(map[string]targetplan.Member, len(people))
	for _, p := range people {
		known[p.MembershipID] = p
	}
	for _, id := range members {
		p, ok := known[id]
		if !ok || !cmd.Reach.Covers(id, p.Rank) {
			return nil, &MemberNotFoundError{MembershipID: id}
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
			return &ProductInactiveError{ProductID: p}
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
		ValuePaise: in.ValuePaise, Lines: lines, ExpectedVersion: in.ExpectedVersion, Change: change,
		MemberActive: active, Now: now,
	})
	if errors.Is(err, targetplan.ErrVersionConflict) {
		return false, &VersionConflictError{MembershipID: in.MembershipID, Period: p.Period().String(), CurrentVersion: p.Version()}
	}
	return did, err
}
