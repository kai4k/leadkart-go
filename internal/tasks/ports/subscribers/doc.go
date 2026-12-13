// Package subscribers holds the Tasks module's Watermill subscriber handlers: each turns an integration
// event of another module (a call logged, a lead assigned or converted, a cheque event, a member's
// hand-over) into a command of this module, idempotently (ADR 0001, ADR 0067).
package subscribers
