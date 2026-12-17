package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

type fakeMembers struct{ active map[membership.ID]bool }

func (f fakeMembers) IsActive(_ context.Context, _ tenant.ID, m membership.ID) (bool, error) {
	return f.active[m], nil
}

func newCreate(repo *notificationtest.FakeRepository, now func() time.Time) command.CreateNotificationHandler {
	return command.NewCreateNotificationHandler(repo, now, func() notification.ID { return notification.ID(ids.NewV7().String()) })
}

func newDueSub(repo *notificationtest.FakeRepository, active ...membership.ID) *subscribers.ReminderDueSubscriber {
	m := fakeMembers{active: map[membership.ID]bool{}}
	for _, a := range active {
		m.active[a] = true
	}
	return subscribers.NewReminderDueSubscriber(newCreate(repo, func() time.Time { return alertNow }), m, fakeOffset{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func due(tid, lead uuid.UUID, assigned, responsible membership.ID, at time.Time) *crmevents.CrmReminderDueV1 {
	evt := &crmevents.CrmReminderDueV1{
		ReminderID: uuid.New(), TenantIDClaim: tid, LeadID: lead, AssignedTo: uuid.MustParse(assigned.String()), DueAt: at, OccurredAtUTC: at,
	}
	if responsible != "" {
		evt.Responsible = uuid.MustParse(responsible.String())
	}
	return evt
}

func TestReminderDue_NotifiesTheResponsibleElseTheAssignee(t *testing.T) {
	t.Parallel()
	tid, lead := uuid.New(), uuid.New()
	assignee, standIn := membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	at := alertNow.Add(5 * time.Minute)

	repo := notificationtest.NewFakeRepository()
	sub := newDueSub(repo, assignee, standIn)
	require.NoError(t, sub.Handle(t.Context(), due(tid, lead, assignee, "", at)))
	got := inbox(t, repo, tid, assignee)
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryReminder, got[0].Category())
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetLead, ID: lead.String()}, target, "the notice opens the lead")

	// while the assignee has left, their stand-in is told, not the assignee
	repo = notificationtest.NewFakeRepository()
	sub = newDueSub(repo, assignee, standIn)
	require.NoError(t, sub.Handle(t.Context(), due(tid, lead, assignee, standIn, at)))
	require.Len(t, inbox(t, repo, tid, standIn), 1)
	require.Empty(t, inbox(t, repo, tid, assignee))
}

func TestReminderDue_ALeaverOrAnInactiveMemberGetsNone(t *testing.T) {
	t.Parallel()
	tid, lead := uuid.New(), uuid.New()
	gone := membership.ID(ids.NewV7().String())
	repo := notificationtest.NewFakeRepository()
	sub := newDueSub(repo) // nobody is active
	require.NoError(t, sub.Handle(t.Context(), due(tid, lead, gone, "", alertNow)))
	require.Empty(t, inbox(t, repo, tid, gone))
}

func TestReminderDue_OneNoticePerDueTimeWhateverIsDeliveredTwice(t *testing.T) {
	t.Parallel()
	tid, lead := uuid.New(), uuid.New()
	m := membership.ID(ids.NewV7().String())
	repo := notificationtest.NewFakeRepository()
	clock := alertNow
	sub := subscribers.NewReminderDueSubscriber(newCreate(repo, func() time.Time { return clock }), fakeMembers{active: map[membership.ID]bool{m: true}}, fakeOffset{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	first := due(tid, lead, m, "", alertNow)
	require.NoError(t, sub.Handle(t.Context(), first))
	require.NoError(t, sub.Handle(t.Context(), first))
	require.Len(t, inbox(t, repo, tid, m), 1, "the same event twice is one notice")

	// a rescheduled reminder (the same reminder, a new due time) notifies again, even a minute later
	clock = alertNow.Add(time.Minute)
	again := *first
	again.DueAt = alertNow.Add(48 * time.Hour)
	require.NoError(t, sub.Handle(t.Context(), &again))
	require.Len(t, inbox(t, repo, tid, m), 2, "a new due time is a new notice")
}

type fakeConverted struct{ got []membership.ID }

func (f fakeConverted) LeadConvertedRecipients(context.Context, tenant.ID, string, membership.ID) ([]membership.ID, error) {
	return f.got, nil
}

func TestLeadConverted_TellsTheOwnerAndTheirManagerNotTheConverter(t *testing.T) {
	t.Parallel()
	tid, lead := uuid.New(), uuid.New()
	owner, manager, converter := membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewLeadConvertedSubscriber(newCreate(repo, func() time.Time { return alertNow }), fakeConverted{got: []membership.ID{owner, manager}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	evt := &crmevents.CrmLeadConvertedV1{LeadID: lead, TenantIDClaim: tid, ConvertedByMembershipID: uuid.MustParse(converter.String()), OccurredAtUTC: alertNow}
	require.NoError(t, sub.Handle(t.Context(), evt))
	require.NoError(t, sub.Handle(t.Context(), evt))
	for _, m := range []membership.ID{owner, manager} {
		got := inbox(t, repo, tid, m)
		require.Len(t, got, 1)
		require.Equal(t, notification.CategoryLeadConverted, got[0].Category())
	}
	require.Empty(t, inbox(t, repo, tid, converter), "the converter knows already")
}

// fakeOffset is a company on India time (UTC+05:30) unless it is set.
type fakeOffset struct{ minutes *int }

func (f fakeOffset) OffsetMinutes(context.Context, tenant.ID) (int, error) {
	if f.minutes != nil {
		return *f.minutes, nil
	}
	return 330, nil
}

func TestReminderDue_TheNoticeNamesTheKindAndTheCompanysTime(t *testing.T) {
	t.Parallel()
	tid, lead := uuid.New(), uuid.New()
	m := membership.ID(ids.NewV7().String())
	at := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC) // 15:00 in the company

	for kind, want := range map[string]string{
		"callback":    "Callback due 18 Dec, 15:00 (UTC+05:30).",
		"mature_lead": "Reorder follow-up due 18 Dec, 15:00 (UTC+05:30).",
		"manual":      "Follow-up due 18 Dec, 15:00 (UTC+05:30).",
	} {
		repo := notificationtest.NewFakeRepository()
		require.NoError(t, newDueSub(repo, m).Handle(t.Context(), func() *crmevents.CrmReminderDueV1 {
			evt := due(tid, lead, m, "", at)
			evt.Type = kind
			return evt
		}()))
		got := inbox(t, repo, tid, m)
		require.Len(t, got, 1, kind)
		require.Equal(t, want, got[0].Body(), kind)
	}

	west := -300 // a company west of UTC: the day before
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewReminderDueSubscriber(newCreate(repo, func() time.Time { return alertNow }), fakeMembers{active: map[membership.ID]bool{m: true}}, fakeOffset{minutes: &west}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, sub.Handle(t.Context(), due(tid, lead, m, "", time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC))))
	require.Equal(t, "Follow-up due 17 Dec, 21:00 (UTC-05:00).", inbox(t, repo, tid, m)[0].Body())
}
