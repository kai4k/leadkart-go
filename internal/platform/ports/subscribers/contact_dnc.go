package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerUnlistLeadOnDoNotContact is the stable cqrs name of [UnlistLeadOnDoNotContact]; the router keys dead letters by it.
const HandlerUnlistLeadOnDoNotContact = "platform.subscribers.UnlistLeadOnDoNotContact"

// arch-test:idempotency-via-natural-key-precheck — [command.FollowDoNotContactHandler] applies a change to a lead only when the
// change's version is newer than the last one the lead applied, so a replayed or out-of-order delivery is a no-op.

// UnlistLeadOnDoNotContact makes the leads of a number follow its do-not-contact mark. It is a second aggregate (each lead) in a
// second transaction, driven by the event. The event carries the register's version after the change: a lead applies it only when
// that is newer than the last one it applied, so a late or replayed "on" cannot unlist a lead whose mark was lifted since. Lifting
// the mark does not list a lead again, a number with no lead has nothing to unlist, and a purchase already made is untouched.
type UnlistLeadOnDoNotContact struct {
	cmd command.FollowDoNotContactHandler
}

// NewUnlistLeadOnDoNotContact wires the subscriber.
func NewUnlistLeadOnDoNotContact(cmd command.FollowDoNotContactHandler) *UnlistLeadOnDoNotContact {
	return &UnlistLeadOnDoNotContact{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_do_not_contact_set.v1`.
func (h *UnlistLeadOnDoNotContact) Handle(ctx context.Context, evt *platformevents.ContactDoNotContactSetV1) error {
	err := h.cmd.Handle(ctx, command.FollowDoNotContactCommand{Mobile: evt.MobileE164, Version: evt.Version, On: evt.On})
	if err != nil {
		return fmt.Errorf("platform subscribers: follow do-not-contact: %w", err)
	}
	return nil
}
