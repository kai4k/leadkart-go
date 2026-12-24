// wire_notifications.go — the composition root of the Notifications inbox (BRD §6.9).

package host

import (
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	notificationsservice "github.com/leadkart/leadkart-go/internal/notifications/service"
)

// WireNotifications wires the Notifications module per BRD §6.9. The HTTP
// inbox (this app) is the read + self-service-action side; the cross-module
// fan-out subscribers live in cmd/worker.
func WireNotifications(deps Deps) notificationsapp.Application {
	return notificationsservice.NewApplication(deps.Pool, deps.Tx, deps.Now)
}
