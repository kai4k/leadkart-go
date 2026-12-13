# ADR 0083 — One event per domain fact, and a `Registered` event on every creation path

**Status:** Accepted (owner, 2026-12-12)
**Date:** 2026-12-12

Builds on ADR 0067 (events cross modules through the outbox, one wire alias per fact), ADR 0082 (event schemas are pinned) and ADR 0084 (the chunk events are the import log's and the inbox's feed). Design: `2026-12-12-go-conformance-design.md` §4.6 (I5) and §4.8 (I8); decision D4 (owner, 2026-12-12).

## Context

Purchase published seven `*_changed.v1` topics that carried an `Action string`: one topic multiplexing several facts, with no subscriber. And a record made by hand and a record made by an import raised different events (or none), so a consumer that cared about "a supplier now exists" had to listen to two shapes.

## Decision

**One domain event type per fact, and one integration event per fact.** The mapper keeps its panic on an unmapped domain event. No event struct has an `Action` field of kind `string` (`domain/**/events.go` and `integrationevents`); the seven `purchase.*_changed.v1` topics are deleted outright. Purchase's facts are: supplier `Registered`, `Updated`, `Deactivated`, `Reactivated`; material `Registered`, `Updated`, `Deactivated`, `Reactivated`, `StockMoved`; purchase order drafted, edited, placed, received, short-closed, cancelled; goods receipt posted and billed; bill posted, variance accepted, paid, debited; payment recorded and advance applied; debit note issued and credit note recorded; job work sent and received; opening payable `Registered`. The topic of each is `purchase.<fact>.v1`.

**`Registered{Source, Origin}` on both creation paths.** Every importable aggregate records one `Registered` domain event from both factories, `New*` (the form path) and `NewImported` (the import path). `Source` is a closed list: `manual`, `import` and `purchased` (CRM's purchased-lead ingest). The adapter that drains a transaction maps all `Registered` events of one aggregate type into one batched integration event, `<module>.<aggregate>s_registered.v1{source, import_id?, chunk_id?, items: […]}`: `Add` drains one item, `AddMany` drains N, so a chunk of 500 is one outbox row, not 500, and the topic family is the same on both paths.

| Aggregate | Topic | Items carry |
|---|---|---|
| `supplier` | `purchase.suppliers_registered.v1` | `supplier_id`, `kind` |
| `product` | `inventory.products_registered.v1` | `product_id` |
| `batch` | `inventory.batches_registered.v1` | `batch_id`, `product_id`, `opening_qty` |
| `crmlead` | `crm.leads_registered.v1` | `lead_id`, `stage`, `assignee` |
| `customeraccount` | `orders.customer_accounts_registered.v1` | `lead_id` |
| `membership` | `identity.members_registered.v1` | `membership_id`, `person_id`, `reports_to`, `reports_to_active`; event-level `created_by_membership_id` (zero on a system path) |
| `openingreceivable` | `orders.opening_receivables_posted.v1` | `receivable_id`, `lead_id`, `open_paise` |
| `openingpayable` | `purchase.opening_payables_posted.v1` | `payable_id`, `supplier_id`, `open_paise` |

**The domain fact of an opening balance is `Registered`; its topic keeps the name `…_posted`.** The design called the domain event `Posted{Origin}` for the two opening balances and also put both aggregates on the closed list the gate checks for a `Registered` record. The gate matches the literal `Registered`, the design contradicts itself, and a lane may not weaken a gate, so the gate wins (rulings on Lane P and Lane O, 2026-12-12): the domain type is `openingpayable.Registered` and `openingreceivable.Registered`, and the integration topics stay `purchase.opening_payables_posted.v1` and `orders.opening_receivables_posted.v1`, so nothing on the wire changes. The integration types are `OpeningPayablesPostedV1` and `OpeningReceivablesPostedV1`. The same reading holds for any later aggregate whose design name differs from `Registered`: the domain event is `Registered`, the topic may keep the design's name.

**The chunk events stay the import log's and the inbox's fact.** `identity.members_imported.v1` keeps its `ChunkFacts` only; the manager list it carried is gone (the `members_registered` event carries `reports_to` and `reports_to_active`).

**Notifications tell a manager on both paths (owner decision D4).** `MembersImportedSubscriber` is deleted. One `MembersRegisteredSubscriber` on `identity.members_registered.v1` groups items by `reports_to` where `reports_to_active` is set and sends one notice per manager per event, the same category (`members_added`, renamed from `members_imported` in X6a-4 because it covers both paths; the `identity.members_imported.v1` topic stays import-only) and title, deduplicated on (manager, the first new report of the event). The import body stays as it was ("N people were imported to report to you. They can sign in once an admin activates them."), because imported members are created Inactive; a manual add is worded "N people were added to report to you.", because that member is Active. The wording follows `source`: the event carries no per-member status. **The notice has no author.** The notice never claims the importer as its source (a staff import has no member either, ADR 0076); the old subscriber set the importing member as author. A person added by hand under a manager now tells that manager too (D4). **The event names who made the members** (X6a-3, `created_by_membership_id`, absent on a system path; one event per creator), and a manager who added their own report is not told of it.

**Tasks deliberately ignores `crm.leads_registered.v1`.** Registration creates no follow-up task; the follow-up stays on `lead_assigned`. This is recorded here so a reader who looks for the subscriber knows it was a decision, not an omission.

**What is built, and what is still to do.** The aggregates that do not yet record `Registered` are the lines of `internal/architecture/testdata/ratchet/TestArch_ImportableAggregatesRecordRegistered/`; a stale line fails the gate, each lane deletes its own, and X5 leaves the directory empty. The Notifications subscriber follows the Identity event (Lane N, N1, after IDb2).

## Fitness function

`TestArch_NoActionDiscriminatorInEvents` fails on an event struct with a string `Action` field. `TestArch_ImportableAggregatesRecordRegistered` fails when either factory of an aggregate on the closed list does not record `Registered{…}` (an AST check with a negative fixture). `TestArch_IntegrationEventsHaveTopicMethod`, `TestArch_FromDomainEvent_HandlesAllRegisteredDomainEvents` (no domain event without its integration counterpart) and `TestArch_TopicProducerConsumerBijection` (every topic with a subscriber has a producer and the other way round) hold the mapping. ADR 0082's gates pin the resulting schemas.

## Consequences

- A consumer of "a supplier now exists" subscribes to one topic, whichever path made it.
- The batched event makes the outbox cost of an import chunk one row per aggregate type, not one per record.
- Event topics that kept `_posted` read differently from their `Registered` domain fact; this ADR is where the difference is explained.
