// Package messagingtest provides integration-test helpers for asserting
// on the transactional outbox without driving the production Watermill
// Forwarder (which is library code, tested by watermill-sql itself).
//
// The canonical assertion after ADR 0064: the producer wrote an enveloped
// row to common.outbox in the same tx as the aggregate write. DrainOutbox
// reads those rows + unwraps the forwarder envelope so tests can assert on
// the destination topic, event_type / tenant metadata, and payload that
// the forwarder will republish — the observable contract, minus the broker
// hop.
//
//lk:kernel substrate test helper
package messagingtest
