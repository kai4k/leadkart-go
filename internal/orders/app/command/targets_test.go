package command_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

const (
	tTenant  = tenant.ID("11111111-1111-1111-1111-111111111111")
	tOwner   = "66666666-6666-6666-6666-666666666666"
	tSenior  = "77777777-7777-7777-7777-777777777777"
	tManager = "22222222-2222-2222-2222-222222222222"
	tRep     = "33333333-3333-3333-3333-333333333333"
	tLeaver  = "44444444-4444-4444-4444-444444444444"
	tOutside = "55555555-5555-5555-5555-555555555555"
)

// fakePlans keeps the stored plans in memory with UpdateMonth's contract; stale names the
// member-months a concurrent first save "already stored" (the repository's StaleError).
type fakePlans struct {
	stored map[string]*targetplan.Plan
	stale  map[string]int
	months []targetplan.Period
}

func (f *fakePlans) UpdateMonth(_ context.Context, tn tenant.ID, period targetplan.Period, members []membership.ID, fn func(map[membership.ID]*targetplan.Plan) (bool, error)) error {
	f.months = append(f.months, period)
	m := map[membership.ID]*targetplan.Plan{}
	for _, id := range members {
		if p, ok := f.stored[string(id)+period.String()]; ok {
			m[id] = targetplan.UnmarshalFromDB(targetplan.Snapshot{TenantID: tn, ID: p.ID(), MembershipID: id, Period: period, ValuePaise: p.ValuePaise(), Lines: p.Lines(), Version: p.Version()})
			continue
		}
		p, _ := targetplan.New(tn, uuid.NewString(), id, period)
		m[id] = p
	}
	ok, err := fn(m)
	if err != nil || !ok {
		return err
	}
	for id, p := range m {
		if v, lost := f.stale[string(id)+period.String()]; lost && p.Version() == 1 {
			return &targetplan.StaleError{MembershipID: id, Period: period, CurrentVersion: v}
		}
	}
	for id, p := range m {
		if p.TakeChange() != nil {
			f.stored[string(id)+period.String()] = p
		}
	}
	return nil
}

func (f *fakePlans) UpdateByID(context.Context, tenant.ID, string, func(*targetplan.Plan) (bool, error)) error {
	return targetplan.ErrNotFound
}

// fakeUoWCount runs the closure directly and counts the transactions it opened.
type fakeUoWCount struct{ opened *int }

func (u fakeUoWCount) WithinTx(ctx context.Context, s pg.TxScope, fn func(context.Context) error) error {
	*u.opened++
	return fakeUoW{}.WithinTx(ctx, s, fn)
}

// The company: the owner (rank 0); a senior manager (15); the manager (20) with the rep and a
// leaver under them; a peer of the manager's outside their team.
var people = map[string]targetplan.Member{
	tOwner:   {MembershipID: tOwner, Name: "Owner", Active: true, Rank: 0},
	tSenior:  {MembershipID: tSenior, Name: "Senior", Active: true, Rank: 15},
	tManager: {MembershipID: tManager, Name: "Manager", Active: true, Rank: 20, ReportsTo: tSenior},
	tRep:     {MembershipID: tRep, Name: "Rep", Active: true, Rank: 50, ReportsTo: tManager},
	tLeaver:  {MembershipID: tLeaver, Name: "Leaver", Active: false, Rank: 50, ReportsTo: tManager},
	tOutside: {MembershipID: tOutside, Name: "Peer", Active: true, Rank: 50, ReportsTo: tSenior},
}

type fakePeople struct{}

func (fakePeople) Members(_ context.Context, _ tenant.ID, ids []string, all bool) ([]targetplan.Member, error) {
	var out []targetplan.Member
	for _, m := range people {
		if all || slices.Contains(ids, m.MembershipID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (fakePeople) Sellers(_ context.Context, _ tenant.ID, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = id == tRep || id == tOutside || id == tManager
	}
	return out, nil
}

type fakeProducts struct{ active map[string]bool }

func (fakeProducts) ProductNames(context.Context, tenant.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (f fakeProducts) ActiveProducts(context.Context, tenant.ID, []string) (map[string]bool, error) {
	return f.active, nil
}

// fakeTree answers the reporting tree of the people above.
type fakeTree struct{}

func (fakeTree) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id, Left: !people[id].Active}}
	for _, m := range people {
		for boss := m.ReportsTo; boss != ""; boss = people[boss].ReportsTo {
			if boss == id {
				out = append(out, hierarchy.Node{ID: m.MembershipID, Left: !m.Active})
				break
			}
		}
	}
	return out, nil
}

func reachOf(t *testing.T, in leadscope.ReachInput) leadscope.Reach {
	t.Helper()
	nodes, err := fakeTree{}.Subtree(t.Context(), tenancy.ID(tTenant.String()), in.TeamRoot())
	if err != nil {
		t.Fatal(err)
	}
	r := leadscope.ResolveReach(in, nodes)
	return r
}

func newSetTargets(plans *fakePlans, opened *int, active ...string) command.SetTargetsHandler {
	act := map[string]bool{}
	for _, a := range active {
		act[a] = true
	}
	if opened == nil {
		opened = new(int)
	}
	// the company's today is 2026-11-15
	now := func() time.Time { return time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC) }
	return command.NewSetTargetsHandler(fakeUoWCount{opened: opened}, plans, fakePeople{}, fakeProducts{active: act},
		func(context.Context, tenant.ID) (int, error) { return 330, nil }, now)
}

func i64(v int64) *int64 { return &v }

func asNotFound(e error) bool {
	var nf *command.MemberNotFoundError
	return errors.As(e, &nf)
}

func TestSetTargets(t *testing.T) {
	t.Parallel()
	product, closed := uuid.NewString(), uuid.NewString()
	team := leadscope.ReachInput{MembershipID: tManager, Team: true, Rank: 20}
	owner := leadscope.ReachInput{MembershipID: tOwner, Company: true, Rank: 0}
	admin := leadscope.ReachInput{MembershipID: tSenior, Company: true, Rank: 15}
	base := func(in leadscope.ReachInput) command.SetTargetsCommand {
		return command.SetTargetsCommand{
			TenantID: tTenant, Actor: membership.ID(in.MembershipID),
			Plans: []command.TargetPlanInput{{MembershipID: tRep, Period: "2026-12", ValuePaise: i64(650000000)}},
		}
	}
	tests := []struct {
		name    string
		as      leadscope.ReachInput
		mutate  func(*command.SetTargetsCommand)
		wantErr func(error) bool
	}{
		{"a manager sets a rep under them", team, func(*command.SetTargetsCommand) {}, func(e error) bool { return e == nil }},
		{"never yourself", team, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tManager }, func(e error) bool { return errors.Is(e, command.ErrSelfTarget) }},
		{"never a peer outside the team: 404", team, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tOutside }, asNotFound},
		{"never the manager above you: 404", team, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tSenior }, asNotFound},
		{"never the owner: 404", team, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tOwner }, asNotFound},
		{"an unknown member is the same 404", owner, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = uuid.NewString() }, asNotFound},
		{"a company-wide setter sets anyone below them", admin, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tOutside }, func(e error) bool { return e == nil }},
		{"a company-wide setter never sets someone above them", admin, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tOwner }, asNotFound},
		{"the owner sets the senior manager", owner, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tSenior }, func(e error) bool { return e == nil }},
		{"no reach at all sets nobody", leadscope.ReachInput{MembershipID: tRep}, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tManager }, asNotFound},
		{"a past month is locked for a team setter", team, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10" }, func(e error) bool { return errors.Is(e, command.ErrPeriodLocked) }},
		{"a company-wide setter needs a reason for a past month", owner, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10" }, func(e error) bool { return errors.Is(e, command.ErrReasonNeeded) }},
		{"a reason of spaces is no reason", owner, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10"; c.Reason = "   " }, func(e error) bool { return errors.Is(e, command.ErrReasonNeeded) }},
		{"a reason holding U+0000 is refused, never a 500", owner, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10"; c.Reason = "fix\x00" }, func(e error) bool { return errors.Is(e, textlimit.ErrInvalidCharacters) }},
		{"a reason over 500 characters is refused", owner, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10"; c.Reason = strings.Repeat("r", 501) }, func(e error) bool { return errors.Is(e, textlimit.ErrTooLong) }},
		{"a company-wide setter with a reason edits a past month", owner, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-10"; c.Reason = "fix" }, func(e error) bool { return e == nil }},
		{"a leaver gets no new plan", team, func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tLeaver }, func(e error) bool {
			var ne *command.NotEligibleError
			return errors.As(e, &ne)
		}},
		{"a stale version", team, func(c *command.SetTargetsCommand) { c.Plans[0].ExpectedVersion = 4 }, func(e error) bool {
			var vc *command.VersionConflictError
			return errors.As(e, &vc) && vc.CurrentVersion == 0 && vc.Period == "2026-12"
		}},
		{"a product that is not active is named", team, func(c *command.SetTargetsCommand) {
			c.Plans[0].Lines = &[]command.TargetLineInput{{ProductID: product, Quantity: 1}, {ProductID: closed, Quantity: 3}}
		}, func(e error) bool {
			var pi *command.ProductInactiveError
			return errors.As(e, &pi) && pi.ProductID == closed && errors.Is(e, command.ErrProductClosed)
		}},
		{"product lines", team, func(c *command.SetTargetsCommand) {
			c.Plans[0].Lines = &[]command.TargetLineInput{{ProductID: product, Quantity: 100}}
		}, func(e error) bool { return e == nil }},
		{"a member twice in a month", team, func(c *command.SetTargetsCommand) { c.Plans = append(c.Plans, c.Plans[0]) }, func(e error) bool { return errors.Is(e, targetplan.ErrInvalidPlan) }},
		{"a bad month", team, func(c *command.SetTargetsCommand) { c.Plans[0].Period = "2026-13" }, func(e error) bool { return errors.Is(e, targetplan.ErrInvalidPeriod) }},
		{"more than three months", team, func(c *command.SetTargetsCommand) {
			for _, m := range []string{"2027-01", "2027-02", "2027-03"} {
				c.Plans = append(c.Plans, command.TargetPlanInput{MembershipID: tRep, Period: m, ValuePaise: i64(1)})
			}
		}, func(e error) bool { return errors.Is(e, command.ErrTooManyPeriods) }},
		{"more than 500 plans", team, func(c *command.SetTargetsCommand) { c.Plans = make([]command.TargetPlanInput, 501) }, func(e error) bool { return errors.Is(e, command.ErrTooManyPlans) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plans := &fakePlans{stored: map[string]*targetplan.Plan{}}
			cmd := base(tc.as)
			cmd.Reach = reachOf(t, tc.as)
			tc.mutate(&cmd)
			err := newSetTargets(plans, nil, product).Handle(t.Context(), cmd)
			if !tc.wantErr(err) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestSetTargets_SavesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	plans := &fakePlans{stored: map[string]*targetplan.Plan{}}
	h := newSetTargets(plans, nil)
	cmd := command.SetTargetsCommand{
		TenantID: tTenant, Actor: tManager, Reach: reachOf(t, leadscope.ReachInput{MembershipID: tManager, Team: true}),
		Plans: []command.TargetPlanInput{{MembershipID: tRep, Period: "2026-12", ValuePaise: i64(100)}},
	}
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if p := plans.stored[tRep+"2026-12"]; p == nil || p.Version() != 1 {
		t.Fatalf("stored = %+v", p)
	}
	// the same plan at the new version changes nothing
	cmd.Plans[0].ExpectedVersion = 1
	if err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	if p := plans.stored[tRep+"2026-12"]; p.Version() != 1 {
		t.Errorf("version = %d, want 1 (no change)", p.Version())
	}
	// a stale version is refused with the current one
	cmd.Plans[0].ValuePaise = i64(200)
	cmd.Plans[0].ExpectedVersion = 0
	var vc *command.VersionConflictError
	if err := h.Handle(t.Context(), cmd); !errors.As(err, &vc) || vc.CurrentVersion != 1 {
		t.Fatalf("err = %v", err)
	}
}

// Review TGR-I3: a first save that lost the race to a concurrent one is a version conflict that
// names the member, the month and the version now stored.
func TestSetTargets_ALostFirstSaveIsAConflict(t *testing.T) {
	t.Parallel()
	plans := &fakePlans{stored: map[string]*targetplan.Plan{}, stale: map[string]int{tRep + "2026-12": 1}}
	err := newSetTargets(plans, nil).Handle(t.Context(), command.SetTargetsCommand{
		TenantID: tTenant, Actor: tManager, Reach: reachOf(t, leadscope.ReachInput{MembershipID: tManager, Team: true}),
		Plans: []command.TargetPlanInput{{MembershipID: tRep, Period: "2026-12", ValuePaise: i64(100)}},
	})
	var vc *command.VersionConflictError
	if !errors.As(err, &vc) || vc.MembershipID != tRep || vc.Period != "2026-12" || vc.CurrentVersion != 1 {
		t.Fatalf("err = %v", err)
	}
}

// Review TGR-I7: a quarter spread over its months is one save in one transaction, the months in
// order; a refusal in any month saves none of them.
func TestSetTargets_AcrossMonths_AllOrNone(t *testing.T) {
	t.Parallel()
	reach := reachOf(t, leadscope.ReachInput{MembershipID: tManager, Team: true})
	spread := func(v3 int) command.SetTargetsCommand {
		return command.SetTargetsCommand{TenantID: tTenant, Actor: tManager, Reach: reach, Plans: []command.TargetPlanInput{
			{MembershipID: tRep, Period: "2027-03", ValuePaise: i64(300), ExpectedVersion: v3},
			{MembershipID: tRep, Period: "2027-01", ValuePaise: i64(300)},
			{MembershipID: tRep, Period: "2027-02", ValuePaise: i64(400)},
		}}
	}
	plans := &fakePlans{stored: map[string]*targetplan.Plan{}}
	opened := 0
	if err := newSetTargets(plans, &opened).Handle(t.Context(), spread(0)); err != nil {
		t.Fatal(err)
	}
	if opened != 1 || !slices.Equal(plans.months, []targetplan.Period{"2027-01", "2027-02", "2027-03"}) {
		t.Errorf("one transaction (%d), the months in order: %v", opened, plans.months)
	}
	if len(plans.stored) != 3 {
		t.Fatalf("stored %d months, want 3", len(plans.stored))
	}

	// the third month is stale: the save fails as a whole (the transaction's rollback of the first
	// two months is the integration test's to prove)
	plans = &fakePlans{stored: map[string]*targetplan.Plan{}}
	var vc *command.VersionConflictError
	if err := newSetTargets(plans, nil).Handle(t.Context(), spread(2)); !errors.As(err, &vc) || vc.Period != "2027-03" {
		t.Fatalf("err = %v", err)
	}
	// a single month opens no unit of work of its own (the repository's transaction)
	opened = 0
	if err := newSetTargets(&fakePlans{stored: map[string]*targetplan.Plan{}}, &opened).Handle(t.Context(), command.SetTargetsCommand{
		TenantID: tTenant, Actor: tManager, Reach: reach, Plans: []command.TargetPlanInput{{MembershipID: tRep, Period: "2027-01", ValuePaise: i64(1)}},
	}); err != nil || opened != 0 {
		t.Fatalf("one month: %v, opened %d", err, opened)
	}
}
