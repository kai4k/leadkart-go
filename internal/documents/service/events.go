package service

import (
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/ports/subscribers"
)

// NewEventHandlers answers the module's subscribers.
func NewEventHandlers(a app.Application, log *slog.Logger) []cqrs.EventHandler {
	return subscribers.Handlers(subscribers.NewPrerender(a.Commands.RenderDocument, log))
}
