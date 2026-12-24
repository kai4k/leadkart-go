// wire_imports.go — the worker side of the imports module: every per-row kind's chunk events feed the
// import log (ADR 0080) and the Import inbox (ADR 0081, design 2026-12-12 §4.2.3) in one transaction per
// chunk, each chunk applied and counted once (the chunk ledger).
package main

import importsservice "github.com/leadkart/leadkart-go/internal/imports/service"

// wireImports wires the imports module's chunk subscribers.
func wireImports(deps hostDeps) moduleWiring {
	return moduleWiring{handlers: importsservice.NewEventHandlers(deps.Pool, deps.Tx, deps.Now, deps.Log)}
}
