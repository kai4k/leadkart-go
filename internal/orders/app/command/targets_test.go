package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

const (
	tTenant  = tenant.ID("11111111-1111-1111-1111-111111111111")
	tManager = "22222222-2222-2222-2222-222222222222"
	tRep     = "33333333-3333-3333-3333-333333333333"
	tLeaver  = "44444444-4444-4444-4444-444444444444"
	tOutside = "55555555-5555-5555-5555-555555555555"
)

// fakePlans keeps the stored plans in memory with UpdateMonth's contract.
type fakePlans struct{ stored map[string]*targetplan.Plan }

func (f *fakePlans) UpdateMonth(_ context.Context, tn tenant.ID, period targetplan.Period, members []membership.ID, fn func(map[membership.ID]*targetplan.Plan) (bool, error)) error {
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
		if p.TakeChange() != nil {
			f.stored[string(id)+period.String()] = p
		}
	}
	return nil
}

func (f *fakePlans) UpdateByID(context.Context, tenant.ID, string, func(*targetplan.Plan) (bool, error)) error {
	return targetplan.ErrNotFound
}

type fakePeople struct{}

func (fakePeople) Members(_ context.Context, _ tenant.ID, ids []string, _ bool) ([]targetplan.Member, error) {
	all := map[string]targetplan.Member{
		tManager: {MembershipID: tManager, Name: "Manager", Active: true},
		tRep:     {MembershipID: tRep, Name: "Rep", Active: true, ReportsTo: tManager},
		tLeaver:  {MembershipID: tLeaver, Name: "Leaver", Active: false, ReportsTo: tManager},
	}
	var out []targetplan.Member
	for _, id := range ids {
		if m, ok := all[id]; ok {
			out = append(out, m)
		}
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

func newSetTargets(plans *fakePlans, active ...string) command.SetTargetsHandler {
	act := map[string]bool{}
	for _, a := range active {
		act[a] = true
	}
	// the company's today is 2026-11-15
	now := func() time.Time { return time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC) }
	return command.NewSetTargetsHandler(plans, fakePeople{}, fakeProducts{active: act},
		func(context.Context, tenant.ID) (int, error) { return 330, nil }, now)
}

func i64(v int64) *int64 { return &v }

func TestSetTargets(t *testing.T) {
	t.Parallel()
	product := uuid.NewString()
	inScope := func(m string) bool { return m == tRep || m == tLeaver }
	base := func() command.SetTargetsCommand {
		return command.SetTargetsCommand{
			TenantID: tTenant, Period: "2026-12", Actor: tManager, InScope: inScope,
			Plans: []command.TargetPlanInput{{MembershipID: tRep, ValuePaise: i64(650000000)}},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*command.SetTargetsCommand)
		wantErr func(error) bool
	}{
		{"a manager sets a rep's month", func(*command.SetTargetsCommand) {}, func(e error) bool { return e == nil }},
		{"never yourself", func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tManager }, func(e error) bool { return errors.Is(e, command.ErrSelfTarget) }},
		{"outside the team", func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tOutside }, func(e error) bool {
			var ne *command.NotEligibleError
			return errors.As(e, &ne)
		}},
		{"a past month is locked", func(c *command.SetTargetsCommand) { c.Period = "2026-10" }, func(e error) bool { return errors.Is(e, command.ErrPeriodLocked) }},
		{"an admin needs a reason for a past month", func(c *command.SetTargetsCommand) { c.Period = "2026-10"; c.Anyone = true }, func(e error) bool { return errors.Is(e, command.ErrReasonNeeded) }},
		{"an admin with a reason edits a past month", func(c *command.SetTargetsCommand) { c.Period = "2026-10"; c.Anyone = true; c.Reason = "fix" }, func(e error) bool { return e == nil }},
		{"a leaver gets no new plan", func(c *command.SetTargetsCommand) { c.Plans[0].MembershipID = tLeaver }, func(e error) bool {
			var ne *command.NotEligibleError
			return errors.As(e, &ne)
		}},
		{"a stale version", func(c *command.SetTargetsCommand) { c.Plans[0].ExpectedVersion = 4 }, func(e error) bool {
			var vc *command.VersionConflictError
			return errors.As(e, &vc) && vc.CurrentVersion == 0
		}},
		{"a product that is not active", func(c *command.SetTargetsCommand) {
			c.Plans[0].Lines = &[]command.TargetLineInput{{ProductID: uuid.NewString(), Quantity: 3}}
		}, func(e error) bool { return errors.Is(e, command.ErrProductClosed) }},
		{"product lines", func(c *command.SetTargetsCommand) {
			c.Plans[0].Lines = &[]command.TargetLineInput{{ProductID: product, Quantity: 100}}
		}, func(e error) bool { return e == nil }},
		{"more than 500 plans", func(c *command.SetTargetsCommand) { c.Plans = make([]command.TargetPlanInput, 501) }, func(e error) bool { return errors.Is(e, command.ErrTooManyPlans) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plans := &fakePlans{stored: map[string]*targetplan.Plan{}}
			cmd := base()
			tc.mutate(&cmd)
			err := newSetTargets(plans, product).Handle(t.Context(), cmd)
			if !tc.wantErr(err) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestSetTargets_SavesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	plans := &fakePlans{stored: map[string]*targetplan.Plan{}}
	h := newSetTargets(plans)
	cmd := command.SetTargetsCommand{
		TenantID: tTenant, Period: "2026-12", Actor: tManager, InScope: func(string) bool { return true },
		Plans: []command.TargetPlanInput{{MembershipID: tRep, ValuePaise: i64(100)}},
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
