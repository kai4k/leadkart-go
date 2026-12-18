# Runbook: a lead purchase that is stuck

For the on-call engineer. The lead purchase is a saga (ADR 0086, built in `feat/w2-marketplace`): a company asks to buy a
lead, the company's lead account answers (charged or declined), and the lead confirms or fails the purchase. No timer ever
fails a purchase. A purchase that waits too long reads `stalled: true`; a person decides what to do.

## The three steps

| Step | Handler (dead-letter `handler_name`) | Event in | Event out | Replay-safe |
| --- | --- | --- | --- | --- |
| 1. Request | `POST /api/v1/marketplace/purchases` | | `platform.lead_purchase_requested.v1` | n/a (HTTP) |
| 2. The account answers | `platform.subscribers.ChargeAccountOnPurchaseRequested` | requested | `lead_purchase_charged.v1` or `lead_purchase_declined.v1` | **no** |
| 3a. The lead confirms | `platform.subscribers.ConfirmPurchaseOnCharged` | charged | `lead_purchased.v1` (to CRM) | yes |
| 3b. The lead fails it | `platform.subscribers.FailPurchaseOnDeclined` | declined | `lead_purchase_failed.v1` | yes |

Why step 2 is not replay-safe: it moves the company's allowance, and its answer depends on the entitlement as it stands
when it runs. A dead letter replayed hours later would decide an old request against an entitlement staff may have changed
since. Steps 3a and 3b only apply the account's final answer to the purchase they name (pending to confirmed or failed,
once; the same answer again is a no-op), so a late delivery cannot leave wrong state.

The account's answer is final, a refusal too. The ledger (`platform.lead_account_entries`) holds one entry per purchase
(`UNIQUE (purchase_id)`): `complimentary_use` or `charge`, or `declined` with the refusal's `code` and
amount 0. A request delivered again changes nothing (even if staff have raised the allowance since) and repeats the recorded answer, read from the entry and never recomputed.

## Reading the state

```sql
-- the purchase (platform scope: run as the platform role)
SELECT id, lead_id, tenant_id, state, pricing_mode, amount_paisa, failure_code, purchased_at, confirmed_at, failed_at
FROM   platform.lead_purchases WHERE id = '<purchase id>';

-- the account's answer, if it gave one
SELECT kind, amount_paisa, code, at
FROM   platform.lead_account_entries WHERE purchase_id = '<purchase id>';
```

| Purchase | Ledger entry | Meaning |
| --- | --- | --- |
| pending | none | the request never reached the account (step 2 not run or dead-lettered) |
| pending | a charge | the account charged; the confirm (3a) has not run or dead-lettered |
| pending | `declined` | the account refused; the fail (3b) has not run or dead-lettered |
| confirmed | a charge | done; if the buyer's CRM never got the lead (the ingest dead-lettered), replay `crm.subscribers.IngestLeadPurchased` (replay-safe) or press Try again, which publishes the purchase again |
| failed | `declined` | done; the slot is released, the company was not charged |
| confirmed with `declined`, or failed with a charge | | an invariant break: stop and escalate (see "Never") |

## A buyer's purchase is `stalled`

`GET /api/v1/marketplace/purchases/{id}` answers `stalled: true` once the purchase has been pending for
`messaging.SagaStallAfter` (5 minutes). Find the row above, then:

1. **Pending, no ledger entry.** Look in `common.dead_letter` for `ChargeAccountOnPurchaseRequested` with this purchase id.
   - If there is one, read its `reason`. A missing account (`lead account ... not found`) is a registration gap: create the
     account (the registration subscriber, or `InitialiseLeadAccount`) and then send the request again (below). Do not use
     the dead-letter replay for this handler: it is not replay-safe.
   - If there is none, the request event never published or the worker is down. Check the worker and the outbox, then send
     the request again.
2. **Pending, a charge entry.** The confirm did not run. Press Try again (below): the account repeats the recorded charge
   and the lead confirms. Replaying the dead letter of `ConfirmPurchaseOnCharged` (replay-safe) does the same.
3. **Pending, `declined` entry.** Same as 2: Try again repeats the recorded decline and the lead fails the purchase.

### Sending the request again ("Try again")

`POST /api/v1/marketplace/purchases/{purchaseId}/retry` (the buyer, with `marketplace.leads.purchase`) re-sends the
purchase's request event by its id. It takes no new slot and charges nothing by itself. The account answers a purchase once:
if it had already answered, it changes nothing and repeats the recorded answer (so a lost request, a lost charge answer and a
lost decline answer all heal the same way); if it had not, this is the answer. It is safe to press twice. A purchase already
failed is `409 not_pending`; on a confirmed purchase it publishes the purchase to the buyer's CRM again only while the CRM's link is not recorded (the CRM ingests by purchase id, so the lead lands once); once the link is recorded it answers 200 and sends nothing. A Try again restarts the stall clock: the purchase reads `stalled` again only after another 5 minutes.

## Dead letters of the confirm and the fail

These two are replay-safe, so the dead-letter replay job may redeliver them. A dead letter with `ErrPurchaseSettled` is not
a transient fault: it is the opposite answer (a charge, then a decline, or the reverse for one purchase), which the saga
never produces. It dead-letters at once and stays visible on purpose. Treat it as an invariant break.

## Never

- Never `UPDATE platform.lead_purchases` by hand to settle a purchase, and never delete a ledger entry: the ledger is
  append-only and the answer is final.
- Never fail a pending purchase "because it is old": the account may have charged it. Read the ledger first.
- Never raise a company's allowance to "let a declined purchase through": a decline is final. The company buys the lead
  again (a new purchase, a new request) once it may.
