// Package integrationevents holds the people module's framework-neutral integration events,
// published to `people.events` by the shared outbox forwarder (ADR 0008, ADR 0070).
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// Topic is the destination of every people integration event.
const Topic = "people.events"

// Event is the marker interface every record satisfies.
type Event interface {
	Topic() string
	OccurredAt() time.Time
}

// TenantScoped marks events that belong to one tenant; every people event does.
type TenantScoped interface {
	Event
	TenantID() uuid.UUID
}

//nolint:gochecknoglobals // arch-test registry mirror of the other modules' catalogues
var allEvents []Event

func register(e Event) Event {
	allEvents = append(allEvents, e)
	return e
}

func all() []Event { return append([]Event(nil), allEvents...) }

// Catalogue returns one zero value of every registered event, for the event-schema golden gate (ADR 0082).
func Catalogue() []Event { return all() }
