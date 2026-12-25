# ADR 0094 — An export is built by a background job and announced by a notification

**Status:** Accepted. Only where the file is stored is superseded, by [ADR 0097](0097-documents-are-pages-files-are-rows.md).
**Date:** 2026-12-24

**Amends** [ADR 0092](0092-exports-and-reports-are-audited-reads.md): replaces decisions 1 (method), 3 (slots, streaming, abort) and the last consequence. Its rules on who may export, what is audited, "the export is the list", report envelopes, permissions and who may write a file stand. Builds on ADR 0010 (River), 0067 (outbox events) and 0085 (bridges).

## Context

ADR 0092 builds a file inside the request and caps concurrent exports (1 per member, 2 per company, 4 per process). A fifth request is told `429 export_busy` and has to try again by hand. The owner wants the request taken, the file built when a worker is free, and the user told when it is ready.

## Decision

**1. One path for every file export.** CSV, XLSX and portal JSON all go through it. On-screen report JSON stays a direct `GET`.

- `POST …/{resource}/export?<list filters>&format=` checks permission, parses with the list's own function, probes the row cap, stores a request row and publishes `export.requested`. It answers `202` with the export id. Refusals known now (permission, impersonation, operator scope, bad filter, `export_too_large`, `report_too_large`) are answered now.
- A worker subscriber enqueues one River job per request on the `exports_build` queue. The job writes the whole file to `TMPDIR`, uploads it, then marks the request `ready` and publishes `export.ready` in one transaction. A file that is not complete is never offered.
- When the job's last attempt fails, the request is marked `failed` and `export.failed` is published.
- A notifications subscriber turns `export.ready` and `export.failed` into a notification to the requester; the ready one links to the download.
- `GET /api/v1/exports/{id}` gives the status. `GET /api/v1/exports/{id}/file` sends the file. Both are for the requester only; anyone else gets `404`.

**2. The job reads as the requester.** The request row keeps the query string and the caller's verified claims (never the token). The job puts them on its context (`authn.WithClaims`, the tenancy scope) and runs the list's own parse and query handler, so row scope is the requester's at the time of the request. The download checks the export's two permissions again against the live token.

**3. Audit.** The `POST` and the file `GET` each leave one `api.export` row, refusals included, under ADR 0092's rules for filter values. The `GET` row carries the number of rows in the file.

**4. Files last 24 hours.** They go to their own bucket, `LEADKART_OBJECT_STORE__EXPORTS_BUCKET`, **without** Object Lock (the documents bucket is locked in compliance mode, so nothing in it can be deleted), with a lifecycle rule that expires objects after one day. The api refuses a download 24 hours after `ready` whether or not the object is still there. A daily job deletes request rows older than 7 days.

**5. Limits.** The `exports_build` queue runs 4 jobs per worker process; further requests wait. The row caps of ADR 0092 stay (CSV 100,000, XLSX 50,000, report 5,000). The same member asking for the same export while one is pending gets the pending id. A member may have 10 pending; the eleventh answers `429 export_pending_limit`.

**Shape.** A new module `internal/exports` owns the request table, the status and download routes and the job. Each owning module offers a builder for its export kinds (row probe and writer, from the claims on the context and the query values); `internal/host` binds them, so no module imports another. The S3 client moves from `documents/adapters` to `internal/common/objectstore` so both modules use one. The download response is written by `tablehttp`, so the gate on `Content-Disposition` is unchanged.

## Alternatives

- **Keep building in the request** (ADR 0092). Less to run, but the user is refused when the slots are full and must retry.
- **Build in the event subscriber, without River.** A long build would hold the subscriber, and River already gives per-queue concurrency, timeouts and retries.
- **Presigned object-store links.** Anyone holding the link could download it, and the download would not be audited.

## Consequences

- A small export now takes a queue round trip before it downloads; the web polls the status while the user stays on the page.
- The worker, not the api, needs the memory and `TMPDIR` for XLSX.
- `429 export_busy`, the slots, the rolling write deadline and `export_aborted` are removed.
- **Accepted risk:** the queue is shared and first come, first served, so one company with many large exports delays others. The remedy, if it happens, is a per-company limit on running jobs.
- Stored claims hold a member's permissions for up to 7 days in the company's own rows (RLS).

## Fitness function

- ADR 0092's gates (`TestArch_OnlyTheExporterWritesFiles`, `TestExportAudit_*`, `TestImpersonationRefused_EveryExportRoute`), extended to `POST …/export` and `GET /api/v1/exports/{id}/file`.
- Tests: another member and another company get `404`; a revoked permission refuses the download; a failed or unfinished build offers no file; an expired file is refused; the job applies the requester's row scope.
