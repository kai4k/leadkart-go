# ADR 0091 — The documents module: rendered A4 documents, their files and share links

**Status:** Accepted (owner, 2026-12-17)
**Date:** 2026-12-19

Builds on ADR 0006 (RLS), ADR 0071 (never delete), ADR 0074 (a write answers the resource), ADR 0085 (the composition root binds queries; no bridge runs a command) and ADR 0087 (every write is audited).

## Context

Invoices, credit and debit notes, receipts, challans, purchase orders and statements have to leave the system as paper: printed, attached, or sent to a party who has no account. Some of them are statutory records that must be kept for eight years and read the same every time. Before this ADR nothing stored a file and nothing rendered one.

## Decision

1. **A new bounded context, `documents`, with its own schema.** It owns uploaded files (letterhead logo, signature), renditions (the archived PDFs) and share links. It owns no business data: it reads source documents and print settings through queries bound at the composition root (ADR 0085). The company address and drug licences stay in Identity, document settings in companysettings.
2. **One pipeline.** A document kind is a source: it loads a printable value, an `html/template` kit lays it out on A4, and a renderer turns the HTML into PDF. Adding a kind adds a source and a template.
3. **Object storage is S3 compatible** (MinIO in development, an S3 bucket in an Indian region in production) behind the `ObjectStore` port. Keys are `t/<tenant>/renditions/<id>.pdf` and `t/<tenant>/files/<id>.png`. Writes are conditional (`If-None-Match: *`): an object is never overwritten.
4. **Retention is the bucket's, not the application's.** Production requires a default Object Lock retention in compliance mode of at least 8 years, with versioning; the process refuses to start without it. The application's credentials may only `s3:PutObject`, `s3:GetObject`, `s3:GetObjectLockConfiguration` and `s3:GetBucketObjectLockConfiguration`.
5. **The first rendition wins.** A rendition is keyed by (kind, source id, source version, variant, params) and is served for every later print. The template version is recorded, not keyed: a template change does not rewrite what was already issued. Rows are append-only (no UPDATE or DELETE grant).
6. **Two variants, two files:** `print` (every copy label, merged) and `share` (one copy, unlabelled).
7. **Pre-render on issue, render on first request otherwise.** Invoices, credit and cancellation notes and receipts are rendered when the event announcing them arrives; every other kind is rendered the first time someone asks. A render is a `GET` and is not audited. The first request of a document does insert one `documents.renditions` row: it is the archive of what was printed, not a business write, and it carries its author and time itself.
8. **Share links** carry 32 random bytes, stored only as a SHA-256, expire after 1 to 30 days (default 7) and can be revoked with a reason. Creating and revoking are audited writes. An unknown, expired and revoked token answer the same 404. Creating, listing and revoking a link ask for the kind's read permission and its lead scope, no more: whoever may hand a party the paper may hand them its link (a rep shares a quote on the phone). An operator looking into a company through `X-Tenant-Id` is read-only and cannot create one.
9. **The renderer is locked down.** Gotenberg publishes no port, runs with JavaScript off and loads local files only. A render has 20 seconds; past that, or when it is down, the API answers `503 renderer_unavailable` with `Retry-After: 5`.
10. **Uploads are images only** (PNG or JPEG, at most 1 MiB and 4096 pixels a side), decoded and re-encoded to PNG, so nothing the sender put in the file beyond its pixels is kept.

## Consequences

- Two more processes to run (object store, Gotenberg) and one more bucket to back up.
- A wrong archived document cannot be replaced; it is corrected by a new version of its source.
- With no object store configured (development only) uploads and renders fail; nothing else does.

## Fitness function

- `TestS3ObjectStore_PutGetAndNoOverwrite`, `TestS3ObjectStore_CheckRetention` (`internal/documents/adapters`, integration): no object is overwritten; only a compliance lock of 8 years passes.
- `TestConfig_ObjectStoreRequiredInProduction` (`internal/common/config`): staging and production refuse to start without the store and the renderer.
- `TestDocumentsMigration_AppendOnly`, `TestDocumentsMigration_Checks`, `TestDocumentsMigration_RLS`, `TestDocumentsMigration_DownRefusesWhileRowsExist` (`internal/common/pg`, integration): the tables are append-only for the application, tenant-isolated, and a rollback never drops records.
