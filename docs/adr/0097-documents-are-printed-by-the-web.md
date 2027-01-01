# ADR 0097 — Documents are printed by the web from data

**Status:** Accepted (owner, 2026-12-30)
**Date:** 2026-12-30

Amends ADR 0091: decisions 2, 5, 6 and 7 (the PDF pipeline, renditions, variants, pre-rendering) are withdrawn.

## Context

Go laid documents out as HTML, had Gotenberg turn them into PDF, and archived each PDF in object storage. That needs two more services to run and back up before the first invoice can be printed, and the layout cannot be changed with the rest of the screens.

## Decision

1. The API answers one read per document with everything printed: money in paise, rates in basis points, the amount in words and the UPI QR computed in Go, whether the document is cancelled, and a layout version. The page does no tax or total arithmetic.
2. The web lays the document out; the browser prints it and saves it as PDF.
3. A share link names the record (kind, source id, period), not a file, and answers the same data to anyone holding it until it expires or is revoked.
4. Nothing rendered is stored. `documents.renditions` is dropped and the share links that opened a PDF are removed.
5. Reports export as CSV and XLSX only; on screen they print from the browser.

Object storage still holds logos, signatures and export files. Moving them into Postgres is a separate change.

## Consequences

The statutory record is the business record, which is never deleted (ADR 0071), not a PDF of it. A reprint shows the record as it is now. A sales document keeps the seller and buyer it was issued with (PBI-83); what a document does not itself snapshot (a statement, and until PBI-83 covers them the purchase-side documents) is today's.

## Fitness function

The loader tests check each kind's data, and `TestComponent_ASharedPurchaseOrderOpensUntilItsLinkIsRevoked` opens a share link and refuses it once revoked.
