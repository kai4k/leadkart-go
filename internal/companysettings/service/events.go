package service

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
)

// NewEventHandlers builds every subscriber of the module over its application.
func NewEventHandlers(application app.Application) []cqrs.EventHandler {
	return subscribers.Handlers(subscribers.NewTenantRegisteredSubscriber(application.Commands.SeedSettings))
}
