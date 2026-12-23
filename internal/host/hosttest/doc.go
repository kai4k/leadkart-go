// Package hosttest is the shared harness of the HTTP+DB tests that run the real composition root:
// the module tests in internal/<module>/ports, the wiring tests in internal/host and the
// cross-module journeys live in leadkart-web (Playwright). Its helpers carry the integration build tag.
package hosttest
