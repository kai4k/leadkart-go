package correction_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
)

var now = time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)

const offset = 330

func draft(change func(*correction.Draft)) correction.Draft {
	d := correction.Draft{
		ID: "c1", TenantID: "t1", Member: "m1", BusinessDate: time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC),
		StartAt: time.Date(2027, 1, 3, 4, 0, 0, 0, time.UTC), Reason: "forgot",
	}
	change(&d)
	return d
}

func TestRequestRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		change func(*correction.Draft)
		want   error
	}{
		"ok":          {func(*correction.Draft) {}, nil},
		"future date": {func(d *correction.Draft) { d.BusinessDate = d.BusinessDate.AddDate(0, 0, 2) }, correction.ErrOutsideWindow},
		"too old":     {func(d *correction.Draft) { d.BusinessDate = d.BusinessDate.AddDate(0, 0, -31) }, correction.ErrOutsideWindow},
		"no times":    {func(d *correction.Draft) { d.StartAt = time.Time{} }, correction.ErrNoTimes},
		"other day":   {func(d *correction.Draft) { d.StartAt = d.StartAt.AddDate(0, 0, -1) }, correction.ErrStartTime},
		"future end":  {func(d *correction.Draft) { d.EndAt = now.Add(time.Hour) }, correction.ErrEndTime},
		"no reason":   {func(d *correction.Draft) { d.Reason = " " }, correction.ErrReason},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := correction.NewRequest(draft(tc.change), "boss", now, offset); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecisions(t *testing.T) {
	t.Parallel()
	c, err := correction.NewRequest(draft(func(*correction.Draft) {}), "boss", now, offset)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Approve("m1", now); !errors.Is(err, correction.ErrSelfDecision) {
		t.Fatalf("self approve = %v", err)
	}
	if err := c.Cancel("boss", now); !errors.Is(err, correction.ErrNotFound) {
		t.Fatalf("cancel by another = %v", err)
	}
	if err := c.Reject("boss", "", now); !errors.Is(err, correction.ErrReason) {
		t.Fatalf("reject without reason = %v", err)
	}
	if err := c.Approve("boss", now); err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel("m1", now); !errors.Is(err, correction.ErrNotPending) {
		t.Fatalf("cancel after approval = %v", err)
	}
}

func TestMarkIsApprovedAndNotForOneself(t *testing.T) {
	t.Parallel()
	c, err := correction.NewMark(draft(func(*correction.Draft) {}), "boss", now, offset)
	if err != nil || c.Snapshot().State != correction.Approved {
		t.Fatalf("mark = %v, %v", c.Snapshot().State, err)
	}
	if _, err := correction.NewMark(draft(func(*correction.Draft) {}), "m1", now, offset); !errors.Is(err, correction.ErrSelfDecision) {
		t.Fatalf("self mark = %v", err)
	}
}
