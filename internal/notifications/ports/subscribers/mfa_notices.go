package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// The CI-stable handler names.
const (
	HandlerMfaReset                    = "notifications.subscribers.MfaReset"
	HandlerMfaRecoveryCodeUsed         = "notifications.subscribers.MfaRecoveryCodeUsed"
	HandlerMfaCodeLockout              = "notifications.subscribers.MfaCodeLockout"
	HandlerMfaEnrolled                 = "notifications.subscribers.MfaEnrolled"
	HandlerMfaRecoveryCodesRegenerated = "notifications.subscribers.MfaRecoveryCodesRegenerated"
	HandlerMfaWrongCodes               = "notifications.subscribers.MfaWrongCodes"
)

const mfaNoticeDeepLink = "/account"

// wrongCodesTitle heads both notices of wrong codes, with a lock and without.
const wrongCodesTitle = "Wrong two-step codes were entered for your account"

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id)
// suppresses a re-delivered event (ErrDuplicateInDedupWindow → success); the source id is the person
// and the fact's time, so a redelivery of one fact is one row and each fact its own.

// MfaNoticesSubscriber tells a person, in the inbox the event names, that LeadKart staff reset their
// second factor or that one of their recovery codes was used (staff two-step sign-in): security
// notices, since someone who is not them may be behind either.
type MfaNoticesSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewMfaNoticesSubscriber wires the subscriber. log is required.
func NewMfaNoticesSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *MfaNoticesSubscriber {
	if log == nil {
		panic("subscribers: NewMfaNoticesSubscriber log required")
	}
	return &MfaNoticesSubscriber{create: create, log: log}
}

// HandleReset is the typed cqrs handler for identity.mfa_reset.v1.
func (h *MfaNoticesSubscriber) HandleReset(ctx context.Context, evt *identityevents.MfaResetV1) error {
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaReset,
		title: "Two-step sign-in was reset",
		body:  "LeadKart support reset your two-step sign-in and signed you out everywhere. If you did not ask for this, contact support now.",
		id:    noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

// HandleRecoveryCodeUsed is the typed cqrs handler for identity.mfa_recovery_code_used.v1.
func (h *MfaNoticesSubscriber) HandleRecoveryCodeUsed(ctx context.Context, evt *identityevents.MfaRecoveryCodeUsedV1) error {
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaRecoveryCodeUsed,
		title: "A recovery code was used",
		body: "One of your recovery codes was used to sign in; you have " + strconv.Itoa(evt.CodesLeft) +
			" recovery codes left. If this was not you, change your password and contact support.",
		id: noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

// HandleCodeLockout is the typed cqrs handler for identity.mfa_code_lockout.v1: after a right password,
// or inside a session, wrong second-factor codes locked the person's codes (review sec2 I-3, round 4).
// One per lock.
func (h *MfaNoticesSubscriber) HandleCodeLockout(ctx context.Context, evt *identityevents.MfaCodeLockoutV1) error {
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaCodeLockout,
		title: wrongCodesTitle,
		body: "Someone with your password, or using a session of yours, entered wrong two-step codes again and again. Your codes are paused until " +
			evt.LockedUntil.UTC().Format(lockedUntilLayout) + ". If this was not you, change your password now and contact support.",
		id: noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

// HandleWrongCodes is the typed cqrs handler for identity.mfa_wrong_codes.v1: the person signed in or stepped up
// after wrong codes that set no lock (round 5, F1b).
func (h *MfaNoticesSubscriber) HandleWrongCodes(ctx context.Context, evt *identityevents.MfaWrongCodesV1) error {
	body := strconv.Itoa(evt.WrongCodes) + " wrong two-step codes were entered for your account since your last sign-in."
	if evt.AfterLock {
		body = strconv.Itoa(evt.WrongCodes) + " more wrong two-step codes were entered for your account after the pause we told you of."
	}
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaWrongCodes,
		title: wrongCodesTitle,
		body:  body + " If that was not you, change your password now and contact support.",
		id:    noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

// HandleEnrolled is the typed cqrs handler for identity.mfa_enrolled.v1: a factor replaced from
// Security tells the person (review sec2 M-10); an enrolment at sign-in tells nobody (the person is
// there doing it).
func (h *MfaNoticesSubscriber) HandleEnrolled(ctx context.Context, evt *identityevents.MfaEnrolledV1) error {
	if evt.AtSignIn {
		return nil
	}
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaReplaced,
		title: "Your authenticator was replaced",
		body:  "A new authenticator app now signs you in and your other sessions were ended. If you did not do this, contact support now.",
		id:    noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

// HandleRecoveryCodesRegenerated is the typed cqrs handler for
// identity.mfa_recovery_codes_regenerated.v1 (review sec2 M-10).
func (h *MfaNoticesSubscriber) HandleRecoveryCodesRegenerated(ctx context.Context, evt *identityevents.MfaRecoveryCodesRegeneratedV1) error {
	return h.tell(ctx, mfaNotice{
		tenantID: evt.NotifyTenantID, membershipID: evt.NotifyMembershipID, source: SourceMfaRecoveryCodesRegenerated,
		title: "New recovery codes were made",
		body:  "Your earlier recovery codes no longer work. If you did not do this, contact support now.",
		id:    noticeID(evt.PersonID, evt.OccurredAtUTC),
	})
}

type mfaNotice struct {
	tenantID, membershipID, source, title, body, id string
}

func (h *MfaNoticesSubscriber) tell(ctx context.Context, n mfaNotice) error {
	if n.tenantID == "" || n.membershipID == "" {
		return nil // the person is Active nowhere: no inbox to tell
	}
	if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenant.ID(n.tenantID),
		RecipientMembershipID: membership.ID(n.membershipID),
		Category:              notification.CategoryAccountSecurity,
		Title:                 n.title,
		Body:                  n.body,
		SourceModule:          "identity",
		SourceEntityType:      n.source,
		SourceEntityID:        n.id,
		DeepLink:              mfaNoticeDeepLink,
	}); err != nil {
		return fmt.Errorf("notifications %s: %w", n.source, err)
	}
	return nil
}

func noticeID(personID uuid.UUID, at time.Time) string {
	return personID.String() + ":" + at.UTC().Format(time.RFC3339Nano)
}

// MfaNoticesHandlers registers every MFA notice. Replay-safe: each says a fact happened, which does not
// un-happen; the dedup window keeps a double delivery to one row.
func MfaNoticesHandlers(s *MfaNoticesSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaReset, s.HandleReset)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaRecoveryCodeUsed, s.HandleRecoveryCodeUsed)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaCodeLockout, s.HandleCodeLockout)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaEnrolled, s.HandleEnrolled)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaRecoveryCodesRegenerated, s.HandleRecoveryCodesRegenerated)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMfaWrongCodes, s.HandleWrongCodes)),
	}
}

// lockedUntilLayout is when a second-factor lock ends, as a notice says it (UTC).
const lockedUntilLayout = "2 Jan 2006 15:04 MST"
