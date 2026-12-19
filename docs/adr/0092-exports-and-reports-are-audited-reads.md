# ADR 0092 — Exports and reports are audited reads

**Status:** Accepted
**Date:** 2026-12-19

**Amends** [ADR 0087](0087-every-write-is-audited-at-the-edge.md) (decision 5: an export is recorded although it is a read) and [ADR 0051](0051-shared-kernel-classification.md) (two new `internal/common` packages). Builds on ADR 0038 and 0089 (the list grammar), 0075 (lead scope), 0076 and 0045 (operator scope and impersonation).

## Context

The web needs the registers and reports a business files and shares (decisions D12, D13, PA-R5, PAQ8): a list saved as CSV or Excel, and report screens with totals. An export hands a company's data out as a file, so the owner wants to know who took what. ADR 0087 records writes only, and an export is a GET. A large file also takes longer than the BFF's 10 s time to first byte and the server's 30 s write timeout allow for a buffered answer.

## Decision

**1. An export is a route whose pattern ends in `/export`.** It is registered `GET`, serves the caller's own company only (`authn.RejectTenantScope`), is refused to every impersonation token, and needs both the list's read permission and its export permission. It answers through one injected exporter. The pattern is the rule: the edge, the impersonation policy and the gates read it, so a new export cannot forget them.

**2. The edge records it.** A request routed to a `GET` pattern ending in `/export` leaves one `api.export` row, success, refusal (before routing included) or abort, under ADR 0087's bounds. The row carries the format, the number of rows and the filters used. A filter value is kept only when it is a canonical UUID, a date or a short token; anything else, and always free search text, is recorded as `set`. No row of the file is ever recorded. An operator inside another company is refused, so that attempt is an `api.export` row too.

**3. Probe, then stream.** A count capped at the limit plus one decides `422 export_too_large` before any byte. At most 4 exports stream at once per process; a fifth answers `429 export_busy` with `Retry-After: 5`. The headers leave right after the probe, the write deadline is extended to 5 minutes through `http.ResponseController`, and the rows are walked 200 at a time, at most 100,000. A failure after the headers aborts the connection (`http.ErrAbortHandler`), so a cut file never looks complete, and the row says `export_aborted`.

**4. The export is the list.** It parses the request with the list's own function and calls the list's own query handler, so the sorts, filters (`ListSpec`), scope and refusals are the list's. One column specification drives the JSON report, the CSV and the XLSX. CSV text cells go through `csvsafe`; XLSX strings are typed as strings, never formulas.

**5. Reports (v0).** One envelope (`components/schemas/Report`): `key`, `title`, `period`, `generated_at`, `columns`, `rows`, `totals`, `row_count`, `has_more` (always false). A period is two inclusive business days, at most 366 days, turned into instants with the company's business-day offset. Past 5,000 rows a report answers `422 report_too_large`. Return periods and Indian financial-year arithmetic live once, in `reportperiod`.

**6. Permissions.** `reports.{sales,gst,purchase}.{view,export}` and one export permission per list group. None is platform-reserved; `tenant.admin` implies them.

**7. Who may write a file.** Only `internal/common/tablehttp` and `internal/documents/ports` set `Content-Disposition`. Documents is admitted because an archived business document served under its own read permission is not a data export.

**Kernel.** `reportperiod` is a kernel leaf (report periods and caps); `tablehttp` is a ports-only helper (the column specification, the report envelope and the exporter).

## Consequences

- One audit row per export, success or not.
- At most 4 streaming exports per process; memory is bounded by a page per export and, for XLSX, excelize's spill file.
- A report of more than 5,000 rows is refused in v0; asynchronous export jobs are a follow-up.

## Fitness function

- `TestArch_OnlyTheExporterWritesFiles`: only the exporter sets `Content-Disposition`.
- `TestExportAudit_EveryExportRouteIsAudited`, `TestExportAudit_GateNamesAnUnauditedExport`: every `/export` route in the spec leaves an `api.export` row.
- `TestExportAudit_ImpersonationIsRefusedAndRecorded`, `TestImpersonationRefused_EveryExportRoute`: a support session downloads nothing, and the attempt is recorded.
- `TestAuditWrites_RecordsAnExportRouteOnce`, `TestAuditWrites_ARefusedExportIsAPIExport`, `TestAuditRefusalsBeforeRouting_RecordsARefusedExport`: one row, refusals included.
- `TestE2E_ITC04Export_*`: the real route leaves its row, refuses without the permission and inside operator scope, and records no search text.
