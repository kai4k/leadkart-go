package integrationevents

// Catalogue returns one zero value of every registered event of this module. It exists for the
// event-schema golden gate (internal/architecture, ADR 0082), which reflects over the records to
// pin their wire shape; production code never calls it.
func Catalogue() []Event { return all() }
