// Package adapters holds the Platform module's outbound adapters (ADR 0002): the pgx/sqlc-backed
// repositories and readers, and the outbox writer. They are concrete types; the app layer depends on
// the interfaces declared beside it and in internal/platform/domain.
package adapters
