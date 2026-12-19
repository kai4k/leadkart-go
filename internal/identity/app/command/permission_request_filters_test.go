package command_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// The approver queue narrows by requester and by the business day of the request,
// and answers oldest first unless the newest are asked for (lists plan, L22).
func TestApproverQueue_RequesterDateAndOrder(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	c := w.cast(t)
	first := w.pending(t, c.exec, p.Crm.Leads.Read, 0)
	other := w.pending(t, w.member(t, w.exec), p.Crm.Leads.Read, 0)
	admin := actorAs(t, c.admin.ID(), authority.RankAdmin)

	ids := func(q command.ListDecidablePermissionRequestsQuery) []string {
		t.Helper()
		q.TenantID, q.Actor = awTenant, admin
		res, err := w.queue.Handle(t.Context(), q)
		if err != nil {
			t.Fatalf("queue: %v", err)
		}
		out := []string{}
		for _, it := range res.Page.Items {
			out = append(out, it.Request.ID().String())
		}
		return out
	}
	day := func(shift int) *time.Time {
		y, m, d := testNow.UTC().Date()
		v := time.Date(y, m, d+shift, 0, 0, 0, 0, time.UTC)
		return &v
	}
	oldest := []string{first.ID().String(), other.ID().String()}
	newest := []string{other.ID().String(), first.ID().String()}
	for name, tc := range map[string]struct {
		q    command.ListDecidablePermissionRequestsQuery
		want []string
	}{
		"oldest first":   {command.ListDecidablePermissionRequestsQuery{}, oldest},
		"newest first":   {command.ListDecidablePermissionRequestsQuery{NewestFirst: true}, newest},
		"one requester":  {command.ListDecidablePermissionRequestsQuery{Requesters: []membership.ID{c.exec.ID()}}, []string{first.ID().String()}},
		"from tomorrow":  {command.ListDecidablePermissionRequestsQuery{Created: listquery.DateRange{From: day(2)}}, []string{}},
		"up to earlier":  {command.ListDecidablePermissionRequestsQuery{Created: listquery.DateRange{To: day(-2)}}, []string{}},
		"around the day": {command.ListDecidablePermissionRequestsQuery{Created: listquery.DateRange{From: day(-1), To: day(1)}}, oldest},
	} {
		if got := ids(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
