package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/handover"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ErrNoHandover surfaces when a retry names a member who has no hand-over. Wire: 404 handover_not_found.
var ErrNoHandover = errors.New("retry_handover: the member has no hand-over")

// HandoverToRetry is what a retry needs of a member's latest hand-over: its plan as the event carried
// it, the kinds that never reported, and when its bound started (the hand-over or its latest retry).
type HandoverToRetry struct {
	ID      string
	Plan    []byte
	Missing []string
	Since   time.Time
}

// HandoverRetryReader reads a member's latest hand-over for a retry; (nil, nil) when there is none.
type HandoverRetryReader interface {
	LatestForRetry(ctx context.Context, tenantID tenancy.ID, id memberid.ID) (*HandoverToRetry, error)
}

// RetryHandoverCommand asks to re-send a leaver's hand-over that needed attention (LVR-I4).
type RetryHandoverCommand struct {
	TenantID     tenancy.ID
	MembershipID memberid.ID
	// Actor is built once by the port via query.AuthorityFrom; the zero value denies.
	Actor authority.Actor
}

// RetryHandoverHandler retries a hand-over whose modules did not all report within the bound: it
// records the retry (who, when: the bound restarts) and re-sends the stored plan to the kinds that never
// reported, in one transaction. It is idempotent: a hand-over that is still running, has settled, or was
// just retried is answered as it is and nothing is sent. The caller must outrank the member, as for the
// deactivation itself.
type RetryHandoverHandler struct {
	w       authorityWriter
	reads   HandoverRetryReader
	store   HandoverStore
	enqueue HandoverEventEnqueuer
	newID   func() string
}

// NewRetryHandoverHandler wires the handler. Nil now means time.Now.
func NewRetryHandoverHandler(uow pg.UnitOfWork, lock AuthorityLocker, m membership.Repository, r role.Repository, p person.Repository,
	reads HandoverRetryReader, store HandoverStore, enqueue HandoverEventEnqueuer, now func() time.Time, newID func() string) RetryHandoverHandler {
	if reads == nil || store == nil || enqueue == nil || newID == nil {
		panic("command: NewRetryHandoverHandler reads, store, enqueuer and id factory required")
	}
	return RetryHandoverHandler{w: newAuthorityWriter("NewRetryHandoverHandler", uow, lock, m, r, p, now), reads: reads, store: store, enqueue: enqueue, newID: newID}
}

// Handle retries the member's latest hand-over when it needs attention; otherwise it does nothing.
func (h RetryHandoverHandler) Handle(ctx context.Context, cmd RetryHandoverCommand) error {
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return errors.New("retry_handover: tenant and member required")
	}
	if !cmd.Actor.Valid() {
		return authority.ErrNoAuthority
	}
	now := h.w.now()
	return translateAuthorityWrite("retry_handover", h.w.locked(ctx, cmd.TenantID, cmd.Actor, now, func(ctx context.Context, actor authority.Actor) error {
		_, target, err := h.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
		if err != nil {
			return err
		}
		if err := actor.MayActOn(target); err != nil {
			return err
		}
		ho, err := h.reads.LatestForRetry(ctx, cmd.TenantID, cmd.MembershipID)
		if err != nil {
			return fmt.Errorf("retry_handover: read: %w", err)
		}
		if ho == nil {
			return ErrNoHandover
		}
		if len(ho.Missing) == 0 || now.Before(ho.Since.Add(handover.StallAfter)) {
			return nil // settled, still running, or just retried: nothing to re-send
		}
		var plan integrationevents.MemberHandoverPlan
		if err := json.Unmarshal(ho.Plan, &plan); err != nil || plan.HandoverID == uuid.Nil {
			return fmt.Errorf("retry_handover: the stored plan of %s does not decode: %w", ho.ID, err)
		}
		retry := HandoverRetry{ID: h.newID(), HandoverID: ho.ID, TenantID: cmd.TenantID, At: now}
		ev := integrationevents.MemberHandoverRequestedV1{HandoverID: plan.HandoverID, Kinds: ho.Missing, Plan: plan, OccurredAtUTC: now.UTC()}
		if actor.ActsAsMemberOf(cmd.TenantID) {
			retry.RequestedBy = actor.MembershipID()
			if ev.RetriedBy, err = uuid.Parse(actor.MembershipID().String()); err != nil {
				return fmt.Errorf("retry_handover: actor id: %w", err)
			}
		} else {
			retry.OperatorPersonID = actor.OperatorPersonID()
		}
		if ev.TenantIDClaim, err = uuid.Parse(cmd.TenantID.String()); err != nil {
			return fmt.Errorf("retry_handover: tenant id: %w", err)
		}
		if ev.MembershipID, err = uuid.Parse(cmd.MembershipID.String()); err != nil {
			return fmt.Errorf("retry_handover: member id: %w", err)
		}
		if err := h.store.InsertRetry(ctx, retry); err != nil {
			return err
		}
		return h.enqueue.EnqueueInTx(ctx, ev)
	}))
}
