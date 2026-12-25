package service

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/ports/subscribers"
)

// NewEventHandlers builds every subscriber of the module over its application.
func NewEventHandlers(application app.Application) []cqrs.EventHandler {
	return subscribers.Handlers(
		subscribers.NewSignInSubscriber(application.Commands.RecordSignIn),
		subscribers.NewMembersRegisteredSubscriber(application.Commands.GrantLeave),
	)
}
