# ADR 0092 — Exports and reports are audited reads

**Status:** Accepted; delivery amended by [ADR 0094](0094-exports-are-built-by-a-job.md)
**Date:** 2026-12-19

**Amends** [ADR 0087](0087-every-write-is-audited-at-the-edge.md) (decision 5: an export is recorded although it is a read) and [ADR 0051](0051-shared-kernel-classification.md) (two new `internal/common` packages). Builds on ADR 0038 and 0089 (the list grammar), 0075 (lead scope), 0076 and 0045 (operator scope and impersonation).

## Context

The web needs the registers and reports a business files and shares (decisions D12, D13, PA-R5, PAQ8): a list saved as CSV or Excel, and report screens with totals. An export hands a company's data out as a file, so the owner wants to know who took what. ADR 0087 records writes only, and an export is a GET. A large file also takes longer than the BFF's 10 s time to first byte and the server's 30 s write timeout allow for a buffered answer.

## Decision

**1. An export is a route whose pattern ends in `/export`.** It is registered `GET`, serves the caller's own company only (`authn.RejectTenantScope`), is refused to every impersonation token, and needs both the list's read permission and its export permission. It answers through one injected exporter. The pattern is the rule: the edge, the impersonation policy and the gates read it, so a new export cannot forget them.

**2. The edge records it.** A request routed to a `GET` pattern ending in `/export` leaves one `api.export` row, success, refusal (before routing included) or abort, under ADR 0087's bounds. The row carries the format, the number of rows and the filters used. A filter value is kept only when it is a canonical UUID, a date or a short token; anything else, and always free search text, is recorded as `set`. No row of the file is ever recorded. An operator inside another company is refused, so that attempt is an `api.export` row too.

**3. A slot, a probe, then the file.** (Replaced by [ADR 0094](0094-exports-are-built-by-a-job.md): no slots, no streaming; the caps and the probe stay.) An export takes a slot before it reads anything: 1 at a time per member, 2 per company, 4 per process. A request over any of them answers `429 export_busy` with `Retry-After: 5`, and the message says whose limit it was. Everything the file needs is read inside the slot, under one deadline of 5 minutes and under the row cap, so a route hands the exporter a loader, never loaded rows. A count capped at the limit plus one decides `422 export_too_large` before any byte. A `HEAD` answers `405` and reads nothing.

- **CSV is streamed.** The headers leave right after the probe and the rows are walked 200 at a time, at most 100,000. A walked page is read and its rows closed before it is written, so no database connection waits on the client.
- **XLSX is built whole before a byte of it is sent** (excelize assembles the zip in memory; past 16 MiB of sheet XML the stream writer spills to `TMPDIR`), so it has its own cap of 50,000 rows, over all sheets of a book. Past it the answer is `422 export_too_large` naming CSV as the way out. Measured with `BenchmarkWriteBook` (15 columns, Ryzen 9 7900): 10,000 rows 0.14 s, 0.7 MiB file, 31 MiB peak heap; 50,000 rows 0.7–1.1 s, 3.5 MiB, 60 MiB; 100,000 rows 1.9–3.5 s, 7 MiB, 60 MiB. At 50,000 the four slots together peak near 240 MiB of a 1 GiB container and the first byte is about a second away (more on 1.5 CPUs).
- **A client that stops reading loses its slot.** The socket write deadline is rolled forward 30 s for each 32 KiB written, never past the 5 minutes; time spent reading the database does not count against it.
- **A cut file never looks complete.** A failure after the headers, the deadline, or a list that grew past the cap while it was being written aborts the connection (`http.ErrAbortHandler`), and the row says `export_aborted`.

**4. The export is the list.** It parses the request with the list's own function and calls the list's own query handler, so the sorts, filters (`ListSpec`), scope and refusals are the list's. One column specification drives the JSON report, the CSV and the XLSX. CSV text cells go through `csvsafe`; XLSX strings are typed as strings, never formulas.

**5. Reports (v0).** One envelope (`components/schemas/Report`): `key`, `title`, `period`, `generated_at`, `columns`, `rows`, `totals`, `row_count`, `has_more` (always false). A period is two inclusive business days, at most 366 days, turned into instants with the company's business-day offset. Past 5,000 rows a report answers `422 report_too_large`. Return periods and Indian financial-year arithmetic live once, in `reportperiod`.

**6. Permissions.** `reports.{sales,gst,purchase}.{view,export}` and one export permission per list group. None is platform-reserved; `tenant.admin` implies them.

**7. Who may write a file.** Only `internal/common/tablehttp` and `internal/documents/ports` set `Content-Disposition`. Documents is admitted because an archived business document served under its own read permission is not a data export.

**Kernel.** `reportperiod` is a kernel leaf (report periods and caps); `tablehttp` is a ports-only helper (the column specification, the report envelope and the exporter).

## Consequences

- One audit row per export, success or not.
- At most 4 exports run per process. A CSV costs a page of rows; an XLSX costs about 60 MiB of heap and a spill file of tens of MiB, so `TMPDIR` must be writable (a container with a read-only root mounts a `tmpfs` at `/tmp`).
- **Accepted risk:** the company cap is half the process cap, so two companies can hold all four slots. A client that reads just over 32 KiB every 30 s is never stalled and keeps its slot for the full 5 minutes; meanwhile everyone else gets `429`. The remedy, if it happens, is a minimum throughput floor or a lower company cap.
- The caps are per process: with more than one api replica, a member's and a company's limits are per replica.
- A report of more than 5,000 rows is refused in v0; asynchronous export jobs are a follow-up.

## Fitness function

- `TestArch_OnlyTheExporterWritesFiles`: only the exporter sets `Content-Disposition`.
- `TestExportAudit_EveryExportRouteIsAudited`, `TestExportAudit_GateNamesAnUnauditedExport`: every `/export` route in the spec leaves an `api.export` row.
- `TestExportAudit_ImpersonationIsRefusedAndRecorded`, `TestImpersonationRefused_EveryExportRoute`: a support session downloads nothing, and the attempt is recorded.
- `TestAuditWrites_RecordsAnExportRouteOnce`, `TestAuditWrites_ARefusedExportIsAPIExport`, `TestAuditRefusalsBeforeRouting_RecordsARefusedExport`: one row, refusals included.
- `TestAccept_*`, `TestWrite_AListPastTheCapFails`, `TestWriteBook_OverTheCapFails`, `TestWriteFile_LoadsThenWritesUnlessOverTheCap`: the ask, the probe and the caps of a built file. Decision 3's slots, streaming and write deadline are replaced by the job of ADR 0094, whose tests it names.
- `TestITC04_TheFileIsAskedForOnlyOnTheExportRoute`, `TestItc04Params_KeepsThePeriodAndTheTable`, `TestPurchaseHTTP_EachStepNeedsItsOwnPermission`: ITC-04 is asked for on its export route only, with its permission, and no search text is kept; the row and the operator-scope refusal are the gates above.
