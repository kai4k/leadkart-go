//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — sets responsible_membership_id (the stand-in an assignee's leaver gets, written by the leaver
// flow in another test) directly on stored reminders.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// walkFollowUps pages the worklist to its end under f.
func (w *ownerWorld) walkFollowUps(t *testing.T, f reminder.FollowUpFilter, sort listquery.Sort, pageSize int) []reminder.ID {
	t.Helper()
	var got []reminder.ID
	var cursor pagination.Cursor
	for pages := 0; pages < 100; pages++ {
		page, err := w.reminders.ListFollowUps(w.ctx, w.tid, f, sort, cursor, pageSize)
		require.NoError(t, err)
		for _, r := range page.Items {
			got = append(got, r.ID())
		}
		if !page.HasMore {
			return got
		}
		cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListCrmFollowUps, w.tid), sort.String(), pagination.ValueTime)
		require.NoError(t, err)
	}
	require.Fail(t, "the cursor never ends")
	return nil
}

// assigned stores a pending reminder on the lead assigned to member, due at due.
func (w *ownerWorld) assigned(t *testing.T, lead crmlead.ID, member string, due time.Time) reminder.ID {
	t.Helper()
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), w.tid, lead, member, w.actor, due, "call", w.now)
	require.NoError(t, err)
	require.NoError(t, w.reminders.Add(w.ctx, r))
	return r.ID()
}

// "Mine" is the reminders assigned to the member and the ones held for them as a stand-in: read as two seeks (each its own
// partial index, in due order) and merged, a reminder that is both once, in the company's order, both ways, at every page size.
func TestFollowUps_MineIsTheAssignedAndTheStoodInForOnce(t *testing.T) {
	w := newOwnerWorld(t)
	ctx := t.Context()
	me, other := uuid.NewString(), uuid.NewString()
	lead := w.lead(t, me, 1)
	at := func(h int) time.Time { return w.now.Add(time.Duration(h) * time.Hour) }
	assigned := w.assigned(t, lead, me, at(1))
	stoodIn := w.assigned(t, lead, other, at(2))
	both := w.assigned(t, lead, me, at(3))
	w.assigned(t, lead, other, at(4)) // not mine
	w.assigned(t, lead, other, at(3)) // not mine, and ties with `both` on the due time
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: "tenant_id = $1", Args: []any{w.tid.String()}}, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = $1", Args: []any{w.tid.String()}})
	_, err = owner.Exec(ctx, `UPDATE crm.reminders SET responsible_membership_id = $2 WHERE id = ANY($1)`, []string{stoodIn.String(), both.String()}, me)
	require.NoError(t, err)

	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		want := []reminder.ID{assigned, stoodIn, both}
		if dir == listquery.Desc {
			slices.Reverse(want)
		}
		for _, size := range []int{1, 2, 3, 7} {
			got := w.walkFollowUps(t, reminder.FollowUpFilter{Mine: me}, listquery.Sort{Key: "due", Dir: dir}, size)
			require.Equal(t, want, got, "%s, page size %d: mine is the assigned and the stood-in-for, each once", dir, size)
		}
	}
}

// A search that found leads reads each lead on its own seek and merges them: only those leads' reminders, once, in the
// order of the whole read, whatever the page size; a scoped caller's units are the leads, never the scope's members.
func TestFollowUps_ALeadSetIsOneSeekPerLead(t *testing.T) {
	w := newOwnerWorld(t)
	ann, bob := uuid.NewString(), uuid.NewString()
	a, b, c := w.lead(t, ann, 1), w.lead(t, bob, 2), w.lead(t, ann, 3)
	byLead := map[reminder.ID]crmlead.ID{}
	var all []reminder.ID
	for i := range 12 {
		lead := []crmlead.ID{a, b, c}[i%3]
		id := w.remind(t, lead, map[crmlead.ID]string{a: ann, b: bob, c: ann}[lead], w.now.Add(time.Duration(i/2)*time.Minute)) // due times tie in twos
		byLead[id] = lead
		all = append(all, id)
	}
	for _, dir := range []listquery.Dir{listquery.Asc, listquery.Desc} {
		sort := listquery.Sort{Key: "due", Dir: dir}
		whole := w.walkFollowUps(t, reminder.FollowUpFilter{}, sort, 5)
		require.ElementsMatch(t, all, whole)
		var want []reminder.ID
		for _, id := range whole {
			if byLead[id] != b {
				want = append(want, id)
			}
		}
		for _, f := range []reminder.FollowUpFilter{
			{LeadIDs: []string{a.String(), c.String()}},
			{LeadIDs: []string{a.String(), c.String(), a.String()}}, // a repeated lead reads once
			{LeadIDs: []string{a.String(), c.String()}, LeadScope: []string{ann}},
		} {
			for _, size := range []int{1, 3, 50} {
				require.Equal(t, want, w.walkFollowUps(t, f, sort, size), "%s, page size %d, %+v: the leads' reminders once, in the company's order", dir, size, f)
			}
		}
		// a lead the scope does not hold is read on its own seek and then dropped by the check on the lead
		require.Empty(t, w.walkFollowUps(t, reminder.FollowUpFilter{LeadIDs: []string{b.String()}, LeadScope: []string{ann}}, sort, 5))
	}
}
