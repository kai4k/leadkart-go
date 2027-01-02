# Modules

> **Last updated:** 2026-12-24, from the code on `main` (`internal/*`, `migrations/`, sqlc models).
> A map, not the authority: code, then `docs/adr/`, then this page. Update it when a module gains or loses an aggregate, a schema table or an event family.

Each module is `internal/<module>/{domain,app,ports,adapters}` with its own Postgres schema and its own `integrationevents` package. Modules never import each other's layers; they change each other only by integration events (outbox-first, at-least-once, idempotent handlers) and read each other only through query handlers bound in `internal/host/bridges` (ADR 0085). Work another module can refuse is a saga, never a shared transaction (ADR 0086). Every write is audited at the HTTP edge (ADR 0087). Business records are never deleted (ADR 0071).

## At a glance

| Module | Schema | Aggregates (`domain/`) | Events | Jobs |
|---|---|---|---|---|
| Identity | `identity` | tenant, person, membership, role, rolehierarchy, refreshtoken, permissionrequest, impersonation, emailchange, preference, passwordpolicy, login | 58 | login phantom purge |
| Company settings | `companysettings` | commercesettings (versioned commerce policy, GST rates, schedule classes), bankaccount | 2 | policy republish |
| Platform | `platform` | unverifiedcontact, verificationcall, platformlead, leadaccount, leadform | 5 | — |
| CRM | `crm` | crmlead, calllog, reminder, assignmenthistory | 13 | mature-lead scan, custody refresh |
| Orders | `orders` | quotation, order, invoice, creditnote, payment, cheque, depositslip, receivable, openingreceivable, customeraccount, approval, writeoff, targetplan, dispatchrequest, receipt, creditapplication, advancerefund, cancelsettlement, receipteffect, tokenanswer | 37 | receivable scan |
| Inventory | `inventory` | product, batch, stockmovement, stockrequest, receiving | 19 | expiry and reorder scans |
| Purchase | `purchase` | supplier, purchaseorder, goodsreceipt, bill, payment, debitnote, creditapplication, openingpayable, material, jobwork | 42 | bill due scan |
| Dispatch | `dispatch` | consignmentnote | 7 | — |
| Tasks | `tasks` | workitem | 7 | overdue scan |
| Notifications | `notifications` | notification | — (consumer only) | — |
| Imports | `imports` | importlog, inbox | 1 | — |
| Documents | `documents` | — | — | — |
| People | `people` | workdaypolicy, holiday | 4 | — |
| Analytics | `analytics` | activitytarget (and the insert-only `facts` projection) | — (consumer only) | — |
| Home | `home` | memberlayout | — | — |

Shared building blocks live in `internal/common/` (commerce policy registry, `expiry` business day, GST tax, money, pagination, outbox and messaging, Transactor and RLS, VOs such as GSTIN, PAN, drug licence, postal address). `shared.product_category_gst_defaults` is the one shared reference table.

## Identity (`internal/identity`)

Companies (tenants: Pending, Active, Suspended), people, memberships (Active, Inactive, Left), roles with a rank hierarchy and grant authority (ADR 0068, 0069), permission requests, member handover, email-change requests, refresh-token families, impersonation, look preferences, the password policy. Tables include `tenants`, `persons`, `tenant_memberships`, `roles`, `role_assignments`, `role_hierarchy_edges`, `refresh_token_families`, `permission_requests`, `email_change_requests`, `member_handovers`, `processed_messages`. Events: tenant, person, membership, role, permission-request, email-change, impersonation and session lifecycles; `members_registered` / `members_imported` from the workbook importer.

## People (`internal/people`, ADR 0095)

The company's working days: workday rules (start time, late grace, half and full day, weekly offs; one row per company, defaults until saved) and the holiday calendar. Holidays are deactivated, never deleted. Tables: `workday_policy`, `holidays`.

## Analytics (`internal/analytics`, ADR 0096)

Rep activity per member per day (PBI-32), built from other modules' integration events only, and monthly activity targets set in a grid. Tables: `facts`, `activity_targets`.

## Company settings (`internal/companysettings`, ADR 0070)

The company's versioned commerce policy (`commercepolicy` registry: expiry, fulfilment, pricing, invoice, tax, doc prefixes, e-invoice, e-way, payment, credit, drug schedule, purchase tolerances, targets, approvals), its history with who changed what and why, the GST rate list, and bank accounts. Every accepted change publishes `policy_changed.v1`; Orders, Inventory and Purchase each keep their own `policy_replica` fed by it. Tables: `commerce_policy`, `policy_history`, `gst_rates`, `bank_accounts`.

## Platform (`internal/platform`)

The lead marketplace side run by platform staff: unverified contacts, verification calls, verified platform leads, lead tiers, lead accounts (entitlement and ledger) and purchases, lead forms. `lead_purchased.v1` hands a bought lead to the company's CRM. Tables: `unverified_contacts`, `verification_calls`, `platform_leads`, `lead_tiers`, `lead_accounts`, `lead_account_entries`, `lead_purchases`. Wave 2 (ADR 0090): purchase saga (Pending→Confirmed|Failed), free allowance and wallet, catalogue and tiers, contact uploads, cart checkout; tables also `contact_uploads`, `catalogue` columns on `platform_leads`.

## CRM (`internal/crm`)

The company's leads and customers (stage and temperature state machines, custody), call logs, reminders (callback, mature lead, manual) and assignment history, lead handover between members, the customer workbook import. Tables: `crm_leads`, `call_logs`, `reminders`, `reminder_assignment_history`, `assignment_history`. Wave 2 (ADR 0090): distribution rules (`distribution_rules`, `distribution_picks`) route new leads and create a first-call reminder. PBI-74: campaigns (a named list of leads and its results; nothing is sent), a public web enquiry form, per-company lead settings (mature days, custom fields) and lead tags. Tables also `campaigns`, `campaign_leads`, `web_enquiries`, `lead_settings`.

## Orders (`internal/orders`, ADR 0063)

Quotation → order → pack → invoice → dispatch → delivery, with cancellation and its settlement. Quotations and orders number per company (`QT-0001`, `SO-0001`, also `WO-` write-offs, `DS-` deposit slips) in `document_number_sequences`. Tax documents (invoice, credit note, cancellation note) number gapless per company, kind and financial year in `invoice_number_sequences`: `PREFIX/YY-YY/NNNNN`, at most 16 characters (Rule 46(b)), the company's `doc.*_prefix`, the year of the IST business day. Money: payments, cheques (recorded, deposited, cleared, bounced, represented, notice, complaint), deposit slips, receivables with due dates and ageing, opening receivables from the old books, customer accounts (credit limits and terms), write-offs, the sales ledger. Discount and write-off approvals by rank tier; sales targets. In the dispatch saga Orders records its decision on each attempt Dispatch sends in `dispatch_requests`, so a redelivered request is answered again and a stale one never accepted late. Apply credit (plan 2): customer receipts (`RCT-`, money on account, a token earmarked to its order and taken by the token saga, `order_token_answers` holding the order's one answer per receipt), credit applications from a receipt, an opening credit or an overpaid invoice to invoices and opening bills (reversed, never edited), advance refunds (`RFD-`), the cancel's settlement (one row per cancelled order: its cancellation note, then the money refunded or kept as the person chose; a cancelled order's invoice is frozen until it is recorded) and the order steps of receipt cancels (`receipt_order_effects`). Tables: `quotations`, `orders`, `invoices`, `credit_notes`, `document_number_sequences`, `invoice_number_sequences`, `payments`, `payment_reminder_log`, `cheques`, `cheque_allocations`, `cheque_returns`, `deposit_slips`, `deposit_slip_cheques`, `receivables`, `invoice_due_date_changes`, `opening_receivables`, `customer_accounts`, `customer_account_history`, `approval_requests`, `write_offs`, `sales_ledger`, `target_plans`, `target_plan_lines`, `target_plan_history`, `dispatch_requests`, `receipts`, `credit_applications`, `advance_refunds`, `order_cancel_settlements`, `receipt_order_effects`, `order_token_answers`, `order_batch_allocations`, `policy_replica`, `schemes`, `scheme_customers`.

Sales rules (W1): confirm judges the company's advance (`payment.advance_mode`) and may start at `quotation_approved`; dispatch judges `payment.dispatch_gate`; an order packs and is invoiced only once its stock is held. Confirm asks Inventory for the hold (`orders.order_confirmed.v1`), a person asks again with `orders.order_stock_reservation_retried.v1`, and Orders records the answer (`inventory.order_stock_reserved.v1`, `inventory.stock_reservation_failed.v1`) on the order and in `order_batch_allocations`.

Schemes (PBI-25): buy x get y free per product, for all or named customers, with dates. A quotation line names one; the free units are computed by the server, frozen on the line with `pricing.scheme_valuation`, reserved and shipped with the billed ones, and priced at zero. A scheme is switched off, never deleted.

## Inventory (`internal/inventory`)

Products and batches (MRP, expiry as month-end, sellability through `common/expiry` at the company's business day), stock movements, stock requests (holds for orders, FEFO), receiving purchased stock and returning it to the maker. It answers the saga steps of Orders (ship the hold or refuse), Purchase (goods received, debit-note returns) and the expiry and reorder alerts. Tables: `products`, `batches`, `stock_movements`, `stock_requests`, `alert_emissions`, `policy_replica`.

Each reservation request is decided once and answered: `inventory.order_stock_reserved.v1` with the batches held, or `inventory.stock_reservation_failed.v1` with the short lines and the batch gap. A retried request (`orders.order_stock_reservation_retried.v1`) is decided the same way.

## Purchase (`internal/purchase`)

Suppliers, purchase orders (draft, placed, received, short-closed, cancelled), goods receipts (a saga with Inventory), supplier bills with variance review against the receipt, supplier payments, debit notes (returns, a saga with Inventory) and supplier credit notes, credit applications and their reversals (payment, opening credit or debit note against bills and opening payables), opening payables, materials and job work challans. Documents number per company (`PO-`, `GRN-`, `PB-`, `PAY-`, `DN-`, `JW-`) in `document_counters`; a supplier's invoice is unique per supplier and financial year of its bill date. Tables: `suppliers`, `purchase_orders`, `goods_receipts`, `goods_receipt_keys`, `bills`, `bill_receipts`, `supplier_payments`, `debit_notes`, `credit_applications`, `opening_payables`, `materials`, `material_movements`, `jobwork_challans`, `item_last_purchases`, `document_counters`, `alert_emissions`, `policy_replica`.

## Dispatch (`internal/dispatch`, ADR 0086)

Consignment notes: `pending → dispatching → dispatched | dispatch_failed`, then `in_transit → delivered | failed`; a `pending` or `dispatch_failed` note whose order went back to quotation becomes `withdrawn` (a newer pack brings it back to `pending`). Dispatch is a saga: the note goes `dispatching`, Orders locks the order, Inventory ships the hold, and the note ends `dispatched` or `dispatch_failed` with the reason. `consignment_delivered.v1` drives the order to delivered. Dispatch records the orders sent back to quotation (`order_reopens`, so a reopen and the next pack decide by time whichever arrives first) and the orders cancelled before their note existed (`order_cancellations`, so a note created late is made failed, as the cancel would have). Tables: `consignment_notes`, `order_reopens`, `order_cancellations`.

## Tasks (`internal/tasks`)

Work items (types, priorities, states), auto-created and auto-completed from other modules' events (call-back calls, lead assignment and conversion follow-ups, cheque follow-ups), assignment within the reporting tree with history, overdue and hierarchy-overdue alerts, handover. Tables: `work_items`, `work_item_assignment_history`, `lead_owner`.

## Notifications (`internal/notifications`)

The in-app inbox. Subscribers decide who hears about what (approvals, receivables due and overdue, stock alerts, purchase bills due and orders overdue, email-change and handover steps, new members, a sign-in elsewhere); deduplicated per source. Table: `notifications`.

## Imports (`internal/imports`, ADR 0080, 0081, 0084)

The import log and the Import inbox for workbook imports (people, customers, suppliers, products and batches, customer accounts, opening receivables and payables). Each module owns its kind's rows and source keys and its retry command; Imports is fed only by each kind's chunk events. Tables: `import_log`, `import_chunks`, `inbox_rows`, `claimed_keys`.

## Documents (`internal/documents`, ADR 0091)

The paper the system issues: uploaded letterhead images, the data the web prints documents from (ADR 0097) and expiring share links. It owns no business data.

## Home (`internal/home`)

The role-based dashboard: composes Today, money, approvals and company-completeness facts from the other modules through bridge queries. It owns only each member's widget layout (`home.member_layouts`); every figure is read live. No events.

## Cross-cutting

- **Messaging:** Watermill CQRS event bus per transaction over the watermill-sql outbox and a Forwarder (ADR 0008, 0064, 0067); event schemas are pinned (ADR 0082); dead letters with replay.
- **Background jobs:** river (ADR 0010); no job deletes business data or the audit trail.
- **Audit:** `common.audit_log_entry`, written at the edge for every write, including platform staff and impersonation (ADR 0087).
- **Reports and list exports (ADR 0094):** Orders serves the sales register, GSTR-1 and GSTR-3B (and ITC-04 is a Purchase return); Purchase serves the purchase register, the purchase lines register (Rule 65) and the ITC summary. Report screens are direct `GET`s; every file is `POST …/export`, built by a worker job and downloaded from `GET /api/v1/exports/{id}/file`. A list's file takes the list's own filters; who asked is audited (ADR 0092). `internal/host/export_audit_gate_test.go` lists all 28.
- **Idempotency:** `X-Command-Id` replays per caller and route (`common.command_idempotency`).

## Doctrine references

- [`docs/doctrine/tdl_canon.md`](doctrine/tdl_canon.md): the thought-process canon.
- [`docs/adr/`](adr/): sealed decisions; superseded ones in `docs/adr/archive/`.
- [`docs/BFF_API_CHANGES.md`](BFF_API_CHANGES.md): every API change the web must handle.
- `api/openapi.yaml`: the HTTP contract.
