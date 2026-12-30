# ADR 0098 — Files are kept in Postgres

**Status:** Accepted (owner, 2026-12-30)
**Date:** 2026-12-30

Replaces ADR 0091 decisions 3 and 4 (S3 compatible store, Object Lock). Builds on ADR 0006 (RLS), ADR 0071 (never delete) and ADR 0097 (the web prints; no rendered file is archived).

## Context

After ADR 0097 the only stored files are small uploads (logo, signature, employee documents) and built export files. An object store was a second process to run, secure and back up for them, and its Object Lock existed for archived PDFs that are no longer made.

## Decision

1. `common.stored_files` holds every file: tenant, key, content type, bytes. The `objectstore` port keeps `Put`, `PutFile` and `Get`; the Postgres adapter is its only implementation. Row-level security isolates companies.
2. An upload is never rewritten or deleted. An export file is replaced by a retried build, and an hourly purge deletes it once it can no longer be downloaded (24 hours after it is ready).
3. One database backup covers the files.

## Consequences

- The database and its backups grow with the files. Move large or numerous files out again behind the same port if that hurts.
- A file is read into memory whole, on writing and on download.
- Files already in a development bucket are not copied across.

## Fitness function

- `TestPostgres_PutGetAndReplace` (`internal/common/objectstore`, integration).
- `TestStoredFilesMigration_OnlyExportsAreDeleted` (`internal/common/pg`, integration).
- `TestExportRequestRepository_PurgeRemovesOnlyTheCompanysOldRows` (`internal/exports/adapters`, integration).
