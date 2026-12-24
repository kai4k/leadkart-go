package integrationevents

// Catalogue returns one zero value of every event, for the event-schema golden gate (ADR 0082).
func Catalogue() []Event { return all() }
