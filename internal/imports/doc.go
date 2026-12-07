// Package imports is the import log bounded context (plan 2026-12-07, ADR 0080): one line per bulk
// import of a company, whatever kind it created (suppliers, products, team members, leads, customer
// accounts), read by each app's import view as "Past imports" (GET /api/v1/imports?kind=).
//
// The module owns schema `imports` and has no business rules of its own. It is fed only by the chunk
// events of the module that owns each kind (`*_imported` for a committed chunk, `*_import_refused`
// for a refused one), so no module writes another's records; a later kind adds one subscriber.
//
//	domain/importlog  the Entry aggregate, its repository and the chunk ledger interfaces
//	app               RecordChunk (command), ListImports and GetImport (queries)
//	ports             GET /api/v1/imports, GET /api/v1/imports/{importId}; subscribers/
//	adapters          the pgx/sqlc repository over imports.import_log and imports.import_chunks
package imports
