package integrationevents

//nolint:gochecknoglobals // arch-test registry, as the other modules' catalogues
var allEvents []Event

func register(e Event) Event {
	allEvents = append(allEvents, e)
	return e
}

func all() []Event {
	out := make([]Event, len(allEvents))
	copy(out, allEvents)
	return out
}
