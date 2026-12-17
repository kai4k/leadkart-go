package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// Staff two-step sign-in (production lane Task 15): a reset of the person's second factor and a
// recovery code used each tell the person in the inbox named by the event, once per fact (a
// redelivery is one notice); an event that names no inbox tells nobody.
func TestMfaNotices_ResetAndRecoveryCodeUsed(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewMfaNoticesSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tenantID, member, person := uuid.New(), uuid.New(), uuid.New()
	at := alertNow.Add(-time.Minute)
	reset := &identityevents.MfaResetV1{PersonID: person, FactorID: uuid.New(), ByPersonID: uuid.New(),
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	used := &identityevents.MfaRecoveryCodeUsedV1{PersonID: person, FactorID: uuid.New(), CodesLeft: 9,
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	for range 2 {
		require.NoError(t, sub.HandleReset(t.Context(), reset))
		require.NoError(t, sub.HandleRecoveryCodeUsed(t.Context(), used))
	}
	got := noticesFor(t, repo, tenantID, member)
	require.Len(t, got, 2)
	byType := map[string]*notification.Notification{}
	for _, n := range got {
		require.Equal(t, notification.CategoryAccountSecurity, n.Category())
		byType[n.SourceEntityType()] = n
	}
	require.Contains(t, byType[subscribers.SourceMfaReset].Body(), "reset")
	require.Contains(t, byType[subscribers.SourceMfaRecoveryCodeUsed].Body(), "9 recovery codes left")

	nobody := &identityevents.MfaResetV1{PersonID: person, FactorID: uuid.New(), ByPersonID: uuid.New(), OccurredAtUTC: at}
	require.NoError(t, sub.HandleReset(t.Context(), nobody))
	require.Len(t, noticesFor(t, repo, tenantID, member), 2)
}

// Review sec2 I-3, M-10: a second-factor lock after a right password, a factor replaced from Security
// and new recovery codes each tell the person once; an enrolment at sign-in tells nobody (the person
// is there doing it).
func TestMfaNotices_LockoutReplacementAndNewCodes(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewMfaNoticesSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tenantID, member, person := uuid.New(), uuid.New(), uuid.New()
	at := alertNow.Add(-time.Minute)
	lock := &identityevents.MfaCodeLockoutV1{PersonID: person, FactorID: uuid.New(), LockedUntil: at.Add(30 * time.Minute), Streak: 2,
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	replaced := &identityevents.MfaEnrolledV1{PersonID: person, FactorID: uuid.New(),
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	codes := &identityevents.MfaRecoveryCodesRegeneratedV1{PersonID: person, FactorID: uuid.New(),
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	atSignIn := &identityevents.MfaEnrolledV1{PersonID: person, FactorID: uuid.New(), AtSignIn: true,
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at.Add(time.Second)}
	for range 2 {
		require.NoError(t, sub.HandleCodeLockout(t.Context(), lock))
		require.NoError(t, sub.HandleEnrolled(t.Context(), replaced))
		require.NoError(t, sub.HandleRecoveryCodesRegenerated(t.Context(), codes))
		require.NoError(t, sub.HandleEnrolled(t.Context(), atSignIn))
	}
	got := noticesFor(t, repo, tenantID, member)
	require.Len(t, got, 3)
	byType := map[string]*notification.Notification{}
	for _, n := range got {
		require.Equal(t, notification.CategoryAccountSecurity, n.Category())
		byType[n.SourceEntityType()] = n
	}
	// Round 4: the lock is on the codes, and a session can reach it without the password being entered again.
	locked := byType[subscribers.SourceMfaCodeLockout].Body()
	require.Contains(t, locked, "codes are paused until "+lock.LockedUntil.UTC().Format("2 Jan"))
	require.Contains(t, locked, "change your password")
	require.NotContains(t, locked, "sign-in locked")
	require.Contains(t, byType[subscribers.SourceMfaReplaced].Body(), "authenticator")
	require.Contains(t, byType[subscribers.SourceMfaRecoveryCodesRegenerated].Body(), "recovery codes")
}

// Round 5, F1b: wrong codes that set no lock, ended by a right one, tell the person how many and what to do; a
// redelivery is one notice; those after a lock say they came on top of the ones it told.
func TestMfaNotices_WrongCodesBelowTheLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		afterLock bool
		says      string
	}{{false, "7 wrong two-step codes were entered for your account since your last sign-in"}, {true, "7 more wrong two-step codes were entered for your account after the pause we told you of"}} {
		repo := notificationtest.NewFakeRepository()
		create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
		sub := subscribers.NewMfaNoticesSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
		tenantID, member := uuid.New(), uuid.New()
		for range 2 {
			require.NoError(t, sub.HandleWrongCodes(t.Context(), &identityevents.MfaWrongCodesV1{PersonID: uuid.Max, FactorID: uuid.New(), WrongCodes: 7, AfterLock: tc.afterLock,
				NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: alertNow}))
		}
		got := noticesFor(t, repo, tenantID, member)
		require.Len(t, got, 1)
		require.Equal(t, notification.CategoryAccountSecurity, got[0].Category())
		require.Equal(t, subscribers.SourceMfaWrongCodes, got[0].SourceEntityType())
		require.Contains(t, got[0].Body(), tc.says)
		require.Contains(t, got[0].Body(), "If that was not you, change your password")
	}
}
