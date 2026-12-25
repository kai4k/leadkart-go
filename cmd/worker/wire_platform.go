// wire_platform.go — the worker side of the Platform module.
package main

import platformservice "github.com/leadkart/leadkart-go/internal/platform/service"

func wirePlatform(deps hostDeps) moduleWiring {
	stalls, handlers := platformservice.NewEventHandlers(deps.Pool, deps.Tx)
	return moduleWiring{stalls: stalls, handlers: handlers}
}
