package integrationevents

// allEvents holds one zero-value of every V1/V2/… record defined in this package. Each record calls
// [register] in its package-level var block; the arch test iterates this slice.
//
//nolint:gochecknoglobals // arch-test registry mirror of the other modules' catalogues
var allEvents []Event

// register appends e to the catalogue and returns it unchanged: `var _ = register(XV1{})`.
func register(e Event) Event {
	allEvents = append(allEvents, e)
	return e
}

// all returns a defensive copy of the registered catalogue. Used by arch tests in the same package.
func all() []Event {
	out := make([]Event, len(allEvents))
	copy(out, allEvents)
	return out
}
