# ADR 0090 — The lead marketplace: purchase saga, lead account, allowance, catalogue (wave 2)

**Status:** Accepted (owner, 2026-12-17; calls 14–15 and 17 amended on review, 2026-12-18; calls 14–15 amended again, owner 2026-12-25)
**Date:** 2026-12-19

**Amends** [ADR 0065](0065-lead-marketplace-multi-buyer-tiers-dynamic-pricing.md) (the sale limit and base price are snapshotted when a lead is published; purchases have states). Builds on ADR 0006 (RLS), ADR 0074 (a write answers the resource), ADR 0089 (list cursors bind their list; keys in `pagination/lists.go`).

## Context

The marketplace is the main revenue line. Wave 1 sold a lead in one transaction. Wave 2 adds a free monthly allowance, wallet debit, a catalogue with tiers, a cart checkout, bulk supply uploads, distribution of bought leads to a company's team and alerts. A purchase now spans the platform schema (lead, account, wallet) and the CRM schema (the buyer's lead), which are separate databases in principle and share no transaction.

## Decision

1. **A purchase is a saga** (`platform.lead_purchases`: Pending → Confirmed | Failed), one aggregate per transaction, no cross-module transaction. (a) The request claims a sale slot on the lead and records the Pending purchase. (b) The company's account charges or declines it, in its own transaction. (c) The lead confirms the purchase, or fails it (`failure_code`) and releases the slot. Nothing is reserved on the account before the charge. A confirmed purchase emits `lead_purchased.v1`; the CRM takes the lead in, and its answer (`crm_lead_id`, `crm_linked_existing`) is projected onto the purchase afterwards.
2. **The lead account is the entitlement.** Each company holds a free monthly allowance (set by staff) and a wallet. The allowance is spent first; a daily cap and the sale limit refuse with typed codes. Entries are an append-only ledger.
3. **`lead_sold_out` is the one opacity exception.** A lead sold out to others answers `409 lead_sold_out` to a buyer who has not bought it; every other unreadable lead is `404`, so a buyer cannot probe what exists.
4. **Catalogue and tiers.** Staff publish, unlist and relist leads and set a tier (price, sale limit); a tier change applies to leads published afterwards (the limit and base price are snapshotted at publish — amends ADR 0065). Relist refuses on the do-not-contact register, read under the number's lock.
5. **Checkout of a cart** buys many leads, each line its own purchase request. A line's `result` is one of `requested`, `lead_sold_out`, `already_owned`, `purchase_pending`, `lead_not_found`, `allowance_exhausted`, `daily_cap_reached`; the cart answers all of them (`200`). There is no funds verdict: a wallet shortfall fails the purchase in the saga. The room checkout offers is what is left after the company's pending purchases.
6. **Distribution rules** route a company's new leads registered with no assignee (typed in, imported, bought without naming a member) to members by territory (pincode prefix, district, GST state) or round-robin, under an open-lead cap, with a fallback member. There is no source criterion. The cap counts leads assigned and leads picked but not yet assigned, inside the rules lock. A lead already assigned, lost, or waiting for the owner its import named is not routed. `crm.lead_routed.v1` carries the import id as `batch_id`, so a routed import notifies once per batch. The assignment is of record under the author of the rules in force, as an import's owner claim is under its importer (a system actor would need an ADR 0077 change), reason "distribution rule N" / "distribution fallback". The first-call reminder follows any `crm.lead_assigned.v1` of a never-called lead with no pending reminder, routed or not, including one assigned at creation or named at purchase.
7. **Allowance alerts** notify the company's admins and purchasers when a fifth of the allowance is left, when it is used up and when the daily cap is reached.

## Design calls recorded here (spec `2026-12-17-w2-marketplace-design.md`)

- **Call 3, permissions move with the routes:** `marketplace.leads.browse`, `marketplace.leads.purchase`, `marketplace.purchases.read`, `marketplace.wallet.read` replace the `platform.*` names; `platform.lead_entitlements.manage`, `platform.marketplace_catalogue.manage` and `crm.distribution_rules.manage` are new; `platform.lead_credits.topup` is removed. Clients derive scope behaviour from a permission's module, so tenant-plane permissions do not sit under `platform.`.
- **Call 13, bulk upload** is the strict import kind `platform_contacts` over `common/bulkimport` (dry run, then commit all-or-nothing per chunk). Its log is `platform.contact_uploads`; the tenant imports inbox never lists it. Batch approve is a saga: the upload records the approval and a subscriber verifies each still-open contact in its own transaction.
- **Call 27, verify publishes by event:** verify marks the contact (with its calls) and enqueues `platform.contact_verified.v1`; a subscriber adds the lead in its own transaction, idempotent on the id and `source_contact_id`. Re-verify moves the lead by event too.
- **Self-assign (call 17):** naming yourself needs no assign permission and skips the eligibility check; naming anyone else needs `crm.leads.assign` and a member the buyer may assign to (403 `assign_not_allowed`, 422 `assignee_not_eligible`).

## Amendments recorded here

- **Calls 14–15:** no hint before buying that a company already holds a number. A held number attaches the purchase to the existing CRM lead and keeps its owner; `crm_linked_existing` says so after the purchase. `lead_purchases.confirm_in_crm` is dropped (migration `20261229010009`).
- **Calls 14–15, 2026-12-25 (owner):** hide, do not warn. A lead whose number is a company's own customer (a CRM lead at Converted) is left out of that company's browse and detail, and a purchase of it, a cart item included, is refused with `lead_not_found`. Other companies still see it, and a lead the company already bought stays visible to it. A held number that is not a customer's still attaches as above. CRM publishes `crm.customer_phones_set.v1` (conversion, import of a converted lead, a corrected number); platform projects it into `platform.tenant_customer_phones` keyed by the CRM lead, so a replay rebuilds it. Numbers converted before this shipped are not backfilled (pre-launch). Known exposure: hiding tells a company that a number it recorded as a customer is a listed lead. The customer mark is the company's own (convert, import, phone edit), so it can test numbers it already holds against listings; only Converted leads feed it, and the writes are audited.
- **Chunk-transaction exception:** a bulk upload is written in chunks, one transaction each, because one aggregate per transaction cannot hold thousands of contacts; each chunk is idempotent (`already_approved`, `write_conflict` refusals, `upload_not_yours`) and the upload is resumable.
- **N6:** `platform_leads.phone_key` and the keyer wiring (`PhoneKeySecret`, `NewPhoneKeyer`, `WithPhoneKeyer`) are removed: nothing reads them once calls 14–15 are amended.

## Codes, lists and counts

- **Per-field codes:** `consent_required`, `consent_declined`, `invalid_tier`, `invalid_sale_limit`, `invalid_price`; `reason`: `required` (catalogue unlist, relist, edit), `reason_required` (upload approval); `lead_ids`: `invalid_lines` (checkout).
- **409s:** `limit_below_buyers`, `already_unlisted`, `already_listed`, `tier_not_found`, `do_not_contact` (the plan's `contact_do_not_contact` became the existing code).
- **List omissions:** the upload list omits `state_counts` and `approved_count`; a list item never carries per-row counts that need a scan.
- **M11 count semantics:** `approved_count` counts contacts batch-verified and approved once the lead is published; it may trail until the batch finishes and leaves out contacts a later call verified.
- **List cursors:** `pagination.Binding` keys in `internal/common/pagination/lists.go` equal the OpenAPI `x-list-key` (`platform.catalogue_leads`, `platform.contact_uploads`).
- **Shared exporter:** the wave-1.15 purchase export has no shared exporter on main, so the wave adds none (plan: report and skip).

## Fitness function

- Last slot: `TestPlatformLeadRepository_UpdateByIDLocksTheLastSlot`.
- Allowance gone between check and charge: `TestComponent_PurchaseDeclinedReleasesTheSlot`.
- Events delivered twice: `TestChargeAccount_ReplayChargesOnceAndRepeatsTheAnswer`, `TestConfirmPurchase_EnqueuesLeadPurchasedOnceAndReplayIsANoOp`, `TestIngest_AttachReplayIsANoOp`.
- A held number: `TestIngest_AttachesToTheLeadHoldingThePhone`, `TestHTTP_Marketplace_BuyingAHeldNumberAttaches`.
- Browse never leaks: `TestBrowse_ProjectionHoldsNoPII`, `TestRLS_UnlistedLeadInvisibleToNonOwner`.
- Cross-sort cursor: `TestBrowse_CursorOfAnotherSortIsInvalid`.
- One aggregate on verify: `TestVerify_WritesOnlyTheContact`, `TestPublishLead_ReplayIsANoOp`, `TestReverify_LeadMovesByEvent`.
- Distribution: `TestRouteLead_TheCapHoldsAcrossABurst`, `TestDistributionRepository_ACustomerAwaitingItsOwnerIsNotRoutedOrAssigned`.
- Schema: `TestArch_EveryTenantTableHasRLSAndForce`, `TestArch_NoDropConstraintWithoutADRRef`, `TestArch_ReleasedEventSchemasAreStable`.
