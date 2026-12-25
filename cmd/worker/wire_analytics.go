// wire_analytics.go — the worker side of the Analytics module: the subscribers that record the rep
// activity facts.
package main

import analyticsservice "github.com/leadkart/leadkart-go/internal/analytics/service"

func wireAnalytics(deps hostDeps) moduleWiring {
	return moduleWiring{handlers: analyticsservice.NewSubscribers(deps.Pool, deps.Tx)}
}
