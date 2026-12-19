package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerVerifyUploadContacts is the stable cqrs name of [VerifyUploadContacts]; the router keys dead letters by it.
const HandlerVerifyUploadContacts = "platform.subscribers.VerifyUploadContacts"

// arch-test:idempotency-via-state-machine — [command.VerifyUploadContactHandler] verifies a contact only while it is in the queue
// (new, in call, busy), decided under the contact's row lock: one that was verified, rejected or marked since is skipped, so a
// delivery that repeats the event finds nothing left to do.

// VerifyUploadContacts verifies the open contacts of an approved upload, each in its own transaction (marketplace D15), driven by
// platform.contact_upload_approved.v1. Each verified contact enqueues platform.contact_verified.v1, so its lead is published by the
// same step a call-verified contact's is.
type VerifyUploadContacts struct {
	cmd command.VerifyUploadContactsHandler
}

// NewVerifyUploadContacts wires the subscriber.
func NewVerifyUploadContacts(cmd command.VerifyUploadContactsHandler) *VerifyUploadContacts {
	return &VerifyUploadContacts{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_upload_approved.v1`.
func (h *VerifyUploadContacts) Handle(ctx context.Context, evt *platformevents.ContactUploadApprovedV1) error {
	if err := h.cmd.Handle(ctx, *evt); err != nil {
		return fmt.Errorf("platform subscribers: verify upload contacts: %w", err)
	}
	return nil
}

func uploadHandler(h *VerifyUploadContacts) cqrs.EventHandler {
	// idempotent (a contact that left the queue is skipped), so a dead letter may be replayed at any time
	return messaging.ReplaySafe(cqrs.NewEventHandler(HandlerVerifyUploadContacts, h.Handle))
}
