package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

var now = func() time.Time { return time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC) }

type policies struct{ p *workdaypolicy.Policy }

func (f *policies) UpdateByID(_ context.Context, _ tenancy.ID, fn func(*workdaypolicy.Policy) (bool, error)) error {
	_, err := fn(f.p)
	return err
}

type holidays map[holiday.ID]*holiday.Holiday

func (f holidays) Add(_ context.Context, h *holiday.Holiday) error {
	f[h.Snapshot().ID] = h
	return nil
}

func (f holidays) UpdateByID(_ context.Context, _ tenancy.ID, id holiday.ID, fn func(*holiday.Holiday) (bool, error)) error {
	h, ok := f[id]
	if !ok {
		return holiday.ErrNotFound
	}
	_, err := fn(h)
	return err
}

func TestChangeWorkdayPolicyHandler(t *testing.T) {
	t.Parallel()
	p, err := workdaypolicy.New("t")
	if err != nil {
		t.Fatal(err)
	}
	h := command.NewChangeWorkdayPolicyHandler(&policies{p}, now)
	grace := 5
	cmd := command.ChangeWorkdayPolicyCommand{TenantID: "t", Changes: workdaypolicy.Changes{LateGraceMinutes: &grace}}
	if err := h.Handle(t.Context(), cmd); err != nil || p.Version() != 1 {
		t.Fatalf("change: err=%v version=%d", err, p.Version())
	}
	if err := h.Handle(t.Context(), cmd); !errors.Is(err, workdaypolicy.ErrVersionConflict) {
		t.Fatalf("stale version: %v", err)
	}
}

func TestHolidayHandlers(t *testing.T) {
	t.Parallel()
	repo := holidays{}
	ctx := t.Context()
	id, err := command.NewAddHolidayHandler(repo, now, func() holiday.ID { return "h1" }).Handle(ctx,
		command.AddHolidayCommand{TenantID: "t", OnDate: now(), Name: "Founders", Kind: holiday.Public})
	if err != nil || id != "h1" {
		t.Fatalf("add: %v %q", err, id)
	}
	if err := command.NewRenameHolidayHandler(repo, now).Handle(ctx, command.RenameHolidayCommand{TenantID: "t", ID: id, Name: "Day"}); err != nil {
		t.Fatal(err)
	}
	if err := command.NewDeactivateHolidayHandler(repo, now).Handle(ctx, command.DeactivateHolidayCommand{TenantID: "t", ID: id, Reason: "moved"}); err != nil {
		t.Fatal(err)
	}
	if s := repo[id].Snapshot(); s.Active || s.Name != "Day" {
		t.Fatalf("after deactivate: %+v", s)
	}
	reactivate := command.NewReactivateHolidayHandler(repo, now)
	if err := reactivate.Handle(ctx, command.ReactivateHolidayCommand{TenantID: "t", ID: id}); err != nil || !repo[id].Snapshot().Active {
		t.Fatalf("reactivate: %v", err)
	}
	if err := reactivate.Handle(ctx, command.ReactivateHolidayCommand{TenantID: "t", ID: "none"}); !errors.Is(err, holiday.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}
