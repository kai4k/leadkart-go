# ADR 0090 — The lead marketplace: purchase saga, lead account, allowance, catalogue (wave 2)

**Status:** Accepted (owner, 2026-12-17; calls 14–15 and 17 amended on review, 2026-12-18)
**Date:** 2026-12-19

**Amends** [ADR 0065](0065-lead-marketplace-multi-buyer-tiers-dynamic-pricing.md) (the sale limit and base price are snapshotted when a lead is published; purchases have states). Builds on ADR 0006 (RLS), ADR 0074 (a write answers the resource), ADR 0089 (list cursors bind their list; keys in `pagination/lists.go`).

## Context

The marketplace is the main revenue line. Wave 1 sold a lead in one transaction. Wave 2 adds a free monthly allowance, wallet debit, a catalogue with tiers, a cart checkout, bulk supply uploads, distribution of bought leads to a company's team and alerts. A purchase now spans the platform schema (lead, account, wallet) and the CRM schema (the buyer's lead), which are separate databases in principle and share no transaction.

## Decision

1. **A purchase is a saga** (`platform.lead_purchases`: Pending → Confirmed | Failed). Pending is written with the stock slot claimed and the money reserved in one platform transaction; `lead_purchased.v1` hands the lead to the CRM; the CRM answers with the lead id (`crm_lead_id`, `crm_linked_existing`), and the purchase is Confirmed. A failure releases the slot and the reserved money (`failure_code`). One aggregate per transaction; no cross-module transaction.
2. **The lead account is the entitlement.** Each company holds a free monthly allowance (set by staff) and a wallet. The allowance is spent first; a daily cap and the sale limit refuse with typed codes. Entries are an append-only ledger.
3. **`lead_sold_out` is the one opacity exception.** A lead sold out to others answers `409 lead_sold_out` to a buyer who has not bought it; every other unreadable lead is `404`, so a buyer cannot probe what exists.
4. **Catalogue and tiers.** Staff publish, unlist and relist leads and set a tier (price, sale limit); a tier change applies to leads published afterwards (the limit and base price are snapshotted at publish — amends ADR 0065).
5. **Checkout of a cart** buys many leads; each line has its own verdict (bought, already owned, sold out, no funds), the cart answers all of them (ADR 0074 §4 envelope: `200` the cart as its read).
6. **Distribution rules** route a company's new leads (bought, imported customers, registered) to members by state/source/round robin, with a fallback; a lead already assigned at checkout, or lost, is not routed. The assignment is of record under the rules' author, reason "distribution rule N" / "distribution fallback". A first-call reminder follows a routed lead.
7. **Allowance alerts** notify the company's admins and purchasers at 20% left, at zero and when the daily cap is reached.

## Amendments recorded here

- **Self-assign (call 17):** a lead may be assigned to anyone but the caller (not "only the caller").
- **Calls 14–15:** no hint before buying that a company already holds a number. A held number attaches the purchase to the existing CRM lead and keeps its owner; `crm_linked_existing` says so after the purchase. `lead_purchases.confirm_in_crm` is dropped (migration `20261229010009`).
- **Chunk-transaction exception:** a bulk upload is written in chunks, one transaction each, because one aggregate per transaction cannot hold thousands of contacts; each chunk is idempotent (`already_approved`, `write_conflict` refusals, `upload_not_yours`) and the upload is resumable.
- **N6:** `platform_leads.phone_key` and the keyer wiring (`PhoneKeySecret`, `NewPhoneKeyer`, `WithPhoneKeyer`) are removed: nothing reads them once calls 14–15 are amended.
- **Field and upload codes:** `consent_required`, `consent_declined`, `invalid_tier`, `invalid_sale_limit`, `invalid_price`, `reason_required` (per-field codes); chunk refusals above.
- **List omissions:** the upload list omits `state_counts` and `approved_count`; a list item never carries per-row counts that need a scan.
- **M11 count semantics:** `approved_count` counts contacts batch-verified and approved once the lead is published; it may trail until the batch finishes and leaves out contacts a later call verified.
- **List cursors:** `pagination.Binding` keys in `internal/common/pagination/lists.go` equal the OpenAPI `x-list-key` (`platform.catalogue_leads`, `platform.contact_uploads`).
- **Shared exporter:** the wave-1.15 purchase export has no shared exporter on main, so the wave adds none (plan: report and skip).

## Fitness function

`TestArch_EveryTenantTableHasRLSAndForce` and the db schema allow-list cover `crm.distribution_rules`, `crm.distribution_picks` and the platform tables; `TestArch_NoDropConstraintWithoutADRRef` (migrations cite this ADR); `TestArch_ReleasedEventSchemasAreStable` (`crm.lead_routed.v1`); the cmd/api e2e groups `Marketplace_*`, `Catalogue_*`, `Supply_*` and the per-route `X-Command-Id` replay and impersonation-refusal tests.
