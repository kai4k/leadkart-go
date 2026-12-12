package integrationevents

// allEvents holds one zero-value of every V1/V2/… record defined in
// this package. Each record file calls [register] in its package-level
// var block; the arch test iterates this slice to enforce marker +
// alias-regex compliance across the catalogue.
//
// The slice is unexported. Tests in this package read it via [all]; the
// event-schema gate in internal/architecture reads a copy through [Catalogue]
// (ADR 0082), and production code never enumerates it.
var allEvents []Event //nolint:gochecknoglobals // arch-test registry mirror of identity catalogue

// register appends e to the package-level catalogue + returns it
// unchanged so the caller can write a single-line var block:
//
//	var _ = register(LeadsRegisteredV1{})
//
// The return-passthrough lets compile-time assertions sit alongside
// without an extra statement.
func register(e Event) Event {
	allEvents = append(allEvents, e)
	return e
}

// all returns a defensive copy of the registered catalogue. Used by
// arch tests in the same package (no external consumers).
func all() []Event {
	out := make([]Event, len(allEvents))
	copy(out, allEvents)
	return out
}
