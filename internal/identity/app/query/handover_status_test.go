package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

// LVR-I4: a hand-over is never "running" for ever. Until both kinds report it runs; once a kind has not
// reported within the bound (from the hand-over, or from its latest retry) it needs attention; a late
// report still settles it, to done or, when records stayed, needs_owner.
func TestHandoverView_StatusAt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	leads := query.HandoverResultView{Kind: "leads", Assigned: 3}
	tasks := query.HandoverResultView{Kind: "tasks", Assigned: 1}
	left := query.HandoverResultView{Kind: "tasks", Remaining: 2}
	cases := []struct {
		name string
		v    query.HandoverView
		now  time.Time
		want string
	}{
		{"one kind reported, in time", query.HandoverView{CreatedAt: at, Results: []query.HandoverResultView{leads}}, at.Add(14 * time.Minute), query.HandoverRunning},
		{"one kind reported, past the bound", query.HandoverView{CreatedAt: at, Results: []query.HandoverResultView{leads}}, at.Add(15 * time.Minute), query.HandoverNeedsAttention},
		{"nothing reported, past the bound", query.HandoverView{CreatedAt: at}, at.Add(time.Hour), query.HandoverNeedsAttention},
		{"retried: the bound restarts", query.HandoverView{CreatedAt: at, LastRetryAt: at.Add(time.Hour)}, at.Add(time.Hour + 5*time.Minute), query.HandoverRunning},
		{"both reported, nothing left", query.HandoverView{CreatedAt: at, Results: []query.HandoverResultView{leads, tasks}}, at.Add(time.Hour), query.HandoverDone},
		{"both reported late, something left", query.HandoverView{CreatedAt: at, Results: []query.HandoverResultView{leads, left}}, at.Add(48 * time.Hour), query.HandoverNeedsOwner},
	}
	for _, c := range cases {
		if got := c.v.StatusAt(c.now); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if missing := (query.HandoverView{Results: []query.HandoverResultView{leads}}).MissingKinds(); len(missing) != 1 || missing[0] != "tasks" {
		t.Errorf("missing kinds: %v", missing)
	}
}
