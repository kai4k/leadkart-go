# ADR 0097 — Documents are printable pages; uploads, pages and export files live in Postgres

**Status:** Accepted (owner, 2026-12-25)
**Date:** 2026-12-25

Supersedes ADR 0091 decisions 3, 4, 5, 7 and 9, and the storage place (only) of ADR 0094.

## Context

A PDF renderer (Gotenberg) and an object store (MinIO, or an S3 bucket with Object Lock) were two more services to run, secure, back up and pay for. The browser already prints and saves PDFs, and the database already holds everything else.

## Decision

1. **A printed document is a self-contained HTML page** from the same template kit, pictures inlined, served with `default-src 'none'; style-src 'unsafe-inline'; img-src data:`. The browser prints it or saves it as a PDF. Share links serve the same page; their token, expiry and revocation rules (ADR 0091 decision 8) are unchanged.
2. **The page is the as-issued snapshot.** `documents.renditions` keeps the HTML, keyed and append-only as before, so seller, buyer and print settings reprint as first laid out. Kinds with an issue event are laid out on that event, the others on first request.
3. **Uploaded pictures** (PNG, at most 1 MiB, still decoded and re-encoded) are a `BYTEA` column of `documents.files`, under RLS.
4. **ADR 0094 stands**: River job, request row, `202`, status and `/file` routes, 24 h expiry, `export.ready` / `export.failed`. Only the file's place changes: a `BYTEA` column, gzip for CSV (XLSX is already compressed), at most 32 MiB as stored, deleted by the existing expiry job.
5. **Report PDF export is gone.** A report page is printed from the browser.

## Memory

The worker's limit is 512 MB, the API's 1 GB (`GOMEMLIMIT` 900 MiB). The build still writes to a temporary file. Storing reads the compressed file into memory once, one export at a time, so four builds add at most about 64 MiB (the bytes and the driver's copy), not four times that. A download holds the stored bytes (at most 32 MiB) and decompresses as it writes. The memory XLSX building needs is unchanged.

## Consequences

- No object store and no renderer: two services and their buckets are gone from every environment.
- **Nothing locks a document against the database owner.** Object Lock's 8-year immutability is gone; the application role still cannot update or delete a page. Retention now depends on database backups.
- Backups and the database grow with pages, pictures and up to a day of exports.
- Page breaks, margins and repeated headers are the browser's; print quality varies by browser.
- Migration `20261231900801` empties `documents.files`, `renditions` and `share_links` (pre-launch only).

## Fitness function

- `TestDocumentsMigration_AppendOnly`, `_Checks`, `_RLS`, `_DownRefusesWhileRowsExist` (`internal/common/pg`, integration).
- The exports repository integration tests store and read back a file and purge it at expiry.
