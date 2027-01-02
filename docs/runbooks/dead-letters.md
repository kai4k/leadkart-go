# Dead letters and stuck sagas

A handler that fails every retry, or runs past its attempt timeout twice, is dead-lettered: its message is kept in
`common.dead_letter` for good (ADR 0071), with the handler's name, the reason and the raw payload. The replay job
(`common.dead_letter_replay`, at most 3 replays with backoff) delivers a timed-out dead letter again, but only for a
handler its module marked with `messaging.ReplaySafe`. Every other handler's dead letter waits for a person: this page
says, per handler, what the missed event leaves and how to put it right.

A saga record (a goods receipt, a goods-return debit note, a consignment note being dispatched, an order's or a
receipt's next step, a lead purchase) that waits more than 5 minutes for its answer is stalled; "Stuck sagas" below says
what the person sees and what they press.

## Symptoms

- `DeadLetterNeedsPerson`: `leadkart_messaging_dead_lettered_total{replayable="false"}` rose in the last 10 minutes.
  `replayable` is `replay_safe` AND the handler timed out: only those does the replay job deliver again. A
  replay-safe handler that failed for another reason (a bug, a refused write) is not replayable and pages too.
  One handler below (or, for a replay-safe handler, "Replay-safe handlers that failed without timing out") has a
  message it will never apply on its own.
- `DeadLetterReplaysExhausted`: `increase(leadkart_messaging_dead_letter_replays_exhausted_total[1h]) > 0`: a
  replayable dead letter whose 3 replays already ran out, so no replay will come (if instead nothing is replayed at
  all, the replay job is not running: see `worker-down.md`). The 30-day gauge
  `leadkart_messaging_dead_letters_unreplayed` is for the dashboard only and pages nobody.
- `SagaStalled`: `leadkart_saga_stalled{saga="…"} > 0` for 15 minutes.
- A customer reports that something "never happened" (a task, a reminder, a notification, an invoice, a stock hold).

## The dead-letter row cannot be written

The log says `dead-letter persist failed`. The persister keeps retrying and does not ack, so **no event of any
company is delivered until the insert succeeds**, and `DeadLetterNeedsPerson` pages with no row to show (the counter
rises on every attempt). Fix what refuses the insert into `common.dead_letter` (database down, grant, schema); the row
is then written and delivery resumes. Nothing has to be replayed by hand. An outage longer than the outbox's
acknowledgement deadline can leave more than one row for the same message.

## Check

Dead letters of the last day, newest first (run as the owner role, `psql "$OWNER_DSN"`):

```sql
SELECT d.dead_lettered_at, d.handler_name, d.topic, d.message_id, left(d.reason, 200) AS reason,
       d.metadata ->> 'tenant_id' AS tenant_id,
       EXISTS (SELECT 1 FROM common.dead_letter_replay r WHERE r.dead_letter_id = d.id) AS replayed
FROM   common.dead_letter d
WHERE  d.dead_lettered_at > now() - interval '1 day'
ORDER  BY d.dead_lettered_at DESC
LIMIT  50;
```

Then find the handler's section below (`### <handler_name>`) and follow it.

## Fix

Follow the handler's section. The order of work is always:

1. Fix the cause the `reason` names (a deploy that broke the handler, a database that refused, a bad payload from a
   producer bug). A handler that keeps failing will dead-letter the next message too.
2. Apply the section's remedy: an in-app action the company or LeadKart staff can take, a scan or sweep that repairs it
   by itself, or (where the section says so) an engineer's one-off action.
3. Never copy a dead letter back onto the outbox by hand. The only way to deliver one again is the replay job (it picks
   timed-out dead letters of replay-safe handlers) or, for a replay-safe handler that failed for another reason,
   `go run ./cmd/worker replay-dead-letter` (see "Replay-safe handlers that failed without timing out"); it refuses
   every other handler, whose dead letters wait for the section's own remedy.

## Verify

- The section's check query shows the state repaired (the task exists, the stock is held, the note is linked).
- No new dead letter for the handler since the fix: rerun the Check query.
- `leadkart_messaging_dead_letters_unreplayed{handler="…"}` stays where it is (a dead letter is kept, never removed);
  the alert that matters is the counter, which must stay flat from the fix on.

## Tell

- The company whose record was affected, through its administrator: what did not happen, when, and what was done.
  Wording: "On <date> a step that should have happened automatically after <action> did not run. We have <remedy>. Nothing
  else in your account was affected." Never name the handler or paste the payload.
- The owner, for every dead letter of an Identity, Orders or Inventory handler, and whenever a remedy needed an
  engineer.

## How to read a dead letter

The payload is the event's JSON exactly as the producer wrote it; the metadata holds the tenant, the event type and the
correlation id that joins the API and BFF log lines (the `X-Correlation-ID` response header; `correlation_id` in the logs).

```sql
SELECT d.id, d.handler_name, d.topic, d.dead_lettered_at, d.reason,
       convert_from(d.payload, 'UTF8')::jsonb AS event,
       d.metadata
FROM   common.dead_letter d
WHERE  d.handler_name = '<handler name>'
AND    d.dead_lettered_at > now() - interval '7 days'
ORDER  BY d.dead_lettered_at DESC;
```

The event's own ids (`order_id`, `lead_id`, `tenant_id`, `membership_id`, `consignment_note_id`, …) name the record to
open in the app. `metadata ->> 'event_type'` is the event's wire name (for example `orders.order_confirmed.v1`).

## Stuck sagas

A saga record is stalled when it is still waiting for its answer 5 minutes after its request was last sent
(`messaging.SagaStallAfter`). The gauge `leadkart.saga.stalled` counts them per saga; the record itself shows the person
a "waiting too long" state with one action. Pressing it sends the same request again under the same id, so the other
module answers from its ledger and nothing moves twice.

#### `purchase.goods_receipt`

- **The person sees:** a goods receipt "Waiting for stock" past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/purchase/goods-receipts/{receiptId}/retry`, `purchase.goods_receipts.manage`).
- **Check:** `SELECT id, tenant_id, number_seq, requested_at FROM purchase.goods_receipts WHERE status = 'pending' AND
  requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** Inventory is not answering: check the worker (`worker-down.md`) and the dead letters of the
  Inventory stock-request handlers.

#### `purchase.debit_note`

- **The person sees:** a goods-return debit note "Waiting for stock" past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/purchase/debit-notes/{noteId}/retry`).
- **Check:** `SELECT id, tenant_id, number_seq, requested_at FROM purchase.debit_notes WHERE status = 'pending' AND
  requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** as for a goods receipt.

#### `dispatch.consignment_note`

- **The person sees:** a consignment note "Dispatching" past 5 minutes, with **Send again**.
- **Action:** **Send again**: the same dispatch request with the same docket
  (`POST /v1/dispatch/consignment-notes/{consignmentNoteId}/dispatch`); a stalled attempt is re-sent under its id.
- **Check:** `SELECT id, tenant_id, order_id, dispatch_requested_at FROM dispatch.consignment_notes WHERE status =
  'dispatching' AND dispatch_requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** Orders or Inventory is not answering: check the worker and their dead letters.

#### `orders.token_pending`

- **The person sees:** a receipt for an order that the order has not answered past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/receipts/{receiptId}/retry`).
- **Check:** `SELECT id, tenant_id, number_seq, order_id FROM orders.receipts WHERE cancelled_at IS NULL AND earmark =
  'pending' AND COALESCE(token_requested_at, created_at) < now() - interval '5 minutes';`
- **If it stays stuck:** check the worker (`worker-down.md`) and the dead letters of the token handlers of Orders.

#### `orders.token_held`

- **The person sees:** a token held for an order that is invoiced, still not applied past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/receipts/{receiptId}/retry`).
- **Check:** `SELECT r.id, r.tenant_id, r.order_id FROM orders.receipts r JOIN orders.orders o ON o.tenant_id =
  r.tenant_id AND o.id = r.order_id WHERE r.cancelled_at IS NULL AND r.earmark = 'held' AND
  GREATEST(o.invoiced_at, COALESCE(r.token_requested_at, r.created_at)) < now() - interval '5 minutes' AND
  o.invoiced_at IS NOT NULL;`
- **If it stays stuck:** check the worker and the dead letters of Orders' invoice-receivable handler.

#### `orders.receipt_cancel`

- **The person sees:** a cancelled receipt whose order has not applied the choice past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/receipts/{receiptId}/cancellations/retry`).
- **Check:** `SELECT r.id, r.tenant_id, r.order_id FROM orders.receipts r JOIN orders.orders o ON o.tenant_id =
  r.tenant_id AND o.id = r.order_id AND o.token_receipt_id = r.id WHERE r.status = 'cancelled' AND
  COALESCE(r.cancel_requested_at, r.cancelled_at) < now() - interval '5 minutes' AND NOT EXISTS (SELECT 1 FROM
  orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id);`
- **If it stays stuck:** check the worker and the dead letters of Orders' receipt-cancelled handler.

#### `orders.cancel_settlement`

- **The person sees:** a cancelled order whose money is not settled past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/orders/{orderId}/cancellations/retry`).
- **Check:** `SELECT o.id, o.tenant_id, o.cancel_requested_at FROM orders.orders o WHERE o.cancel_requested_at < now() -
  interval '5 minutes' AND NOT EXISTS (SELECT 1 FROM orders.order_cancel_settlements s WHERE s.tenant_id = o.tenant_id
  AND s.order_id = o.id);`
- **If it stays stuck:** check the worker and the dead letters of Orders' cancel-compensation handler.

#### `orders.restock`

- **The person sees:** a credit note whose returned goods Inventory has not received past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/credit-notes/{creditNoteId}/restocks/retry`).
- **Check:** `SELECT credit_note_id, tenant_id, requested_at FROM orders.credit_note_restocks WHERE restocked_at IS NULL
  AND requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** Inventory is not answering: check the worker and the dead letters of its credit-note handler.

#### `orders.reversal`

- **The person sees:** a credit note being taken back whose returned goods Inventory has not taken out of stock past 5
  minutes, with **Try again** and **Stop waiting**.
- **Action:** **Try again** (`POST /v1/orders/credit-notes/{creditNoteId}/reversals/retry`); **Stop waiting**
  (`.../reversals/abandonments`) leaves the note as it was when Inventory has not decided.
- **Check:** `SELECT credit_note_id, tenant_id, reversal_requested_at FROM orders.credit_note_restocks WHERE
  reversal_refusal IS NULL AND reversal_requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** Inventory is not answering: check the worker and the dead letters of its stock-request handlers.

#### `orders.stock_release`

- **The person sees:** an order whose stock release Inventory has not answered past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/orders/{orderId}/stock-releases/retry`).
- **Check:** `SELECT id, tenant_id, stock_release_requested_at FROM orders.orders WHERE stock_release_requested_at <
  now() - interval '5 minutes';`
- **If it stays stuck:** Inventory is not answering: check the worker and the dead letters of its stock handlers.

#### `orders.stock_reservation`

- **The person sees:** a confirmed order still waiting for its stock reservation past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/orders/orders/{orderId}/stock-reservations`).
- **Check:** `SELECT id, tenant_id, stock_requested_at FROM orders.orders WHERE stock_state = 'awaiting' AND
  stock_requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** as for a stock release.

#### `platform.lead_purchase`

- **The person sees:** a lead purchase "Pending" past 5 minutes, with **Try again**.
- **Action:** **Try again** (`POST /v1/marketplace/purchases/{purchaseId}/retry`, `marketplace.leads.purchase`); it restarts the 5 minutes.
- **Check:** `SELECT id, tenant_id, lead_id, requested_at FROM platform.lead_purchases WHERE state = 'pending' AND
  requested_at < now() - interval '5 minutes';`
- **If it stays stuck:** check the worker and the dead letters of the purchase saga handlers of Platform.

## Replay-safe handlers that failed without timing out

A handler its module marked `messaging.ReplaySafe` is idempotent on its own key, so the replay job delivers its
dead letters again, but only the ones that timed out (`replayable="true"`). One that failed for another reason (the
reason does not start with `handler attempt timed out`) is never replayed by the job and waits for a person like any
other. For these handlers, and only these, the person puts it right in two steps: fix the cause the `reason` names,
then deliver the same message again with the worker's own command (a transaction that records the replay and puts the
event back on the outbox, which the running worker delivers; the inbox keeps a late success from running the handler
twice; it refuses any handler that is not replay-safe, and answers when no dead letter of the pair waits):

`go run ./cmd/worker replay-dead-letter -handler <handler name> -message-id <message_id of the dead letter>`

On the production host (no Go there; `dc` is in [README.md](README.md)):

`dc run --rm --no-deps worker replay-dead-letter -handler <handler name> -message-id <message_id of the dead letter>`

(run it with the worker's environment, `LEADKART_POSTGRES__DSN` and the rest; `message_id` and `handler_name` are
columns of the Check query below).

- **Check:** the replay-safe dead letters of the last day that will not be replayed:
  `SELECT d.dead_lettered_at, d.handler_name, d.message_id, left(d.reason, 200) AS reason FROM common.dead_letter d WHERE d.dead_lettered_at > now() - interval '1 day' AND NOT starts_with(d.reason, 'handler attempt timed out') AND NOT EXISTS (SELECT 1 FROM common.dead_letter_replay r WHERE r.dead_letter_id = d.id) ORDER BY d.dead_lettered_at DESC;`
  (keep the rows whose `handler_name` has no `### ` section below: those are the replay-safe ones).
- **Remedy:** fix the cause the `reason` names, then run the replay command above for each row. By handler, what the
  missed event leaves and how to see it repaired:
  - `crm.subscribers.IngestLeadPurchased` (a paid lead is not in the company's CRM; check
    `SELECT id FROM crm.crm_leads WHERE tenant_id = '<tenant>' AND source_purchase_id = '<purchase_id>';`): replay it;
    the purchase id is unique (`uq_crm_leads_source_purchase`), so a second delivery creates nothing twice. Until the
    lead appears LeadKart staff send its details to the company administrator by hand.
  - `orders.subscribers.ConsignmentDelivered` (the note shows delivered, the order does not; check
    `SELECT o.state, o.delivered_at, o.cancelled_at, n.status AS note_status FROM orders.orders o JOIN dispatch.consignment_notes n ON n.tenant_id = o.tenant_id AND n.order_id = o.id WHERE o.tenant_id = '<tenant>' AND o.id = '<order_id>';`):
    a delivery for an order that is not dispatched is a real conflict and dead-letters on purpose. If the order was
    cancelled after the goods left, the company records the return (credit note) and nothing is replayed. If it is
    still `dispatched`, replay it once the cause is fixed: a redelivery to an order already delivered or later is a
    no-op that writes nothing, so it moves only an order still dispatched. Tell the company's order manager.
  - `crm.subscribers.ReminderLeadOwner` (sets the lead's owner on that lead's pending reminders for the follow-ups
    worklist; check
    `SELECT r.id, r.lead_owner_membership_id, l.assignee_membership_id FROM crm.reminders r JOIN crm.crm_leads l ON l.tenant_id = r.tenant_id AND l.id = r.lead_id WHERE r.tenant_id = '<tenant>' AND r.lead_id = '<lead_id>' AND r.state = 'pending';`):
    a dead-lettered `lead_assigned` leaves that lead's reminders hidden from the owner (they read as the old owner's)
    until the handler runs again; nothing else repairs the column before the lead's next owner change. The handler is
    replay-safe (it writes the lead's current owner, so a late or repeated delivery writes the same value): replay it.
  - `orders.subscribers.CancelCompensation` (a cancelled order's invoice is still owed in the books; check
    `SELECT id FROM orders.credit_notes WHERE tenant_id = '<tenant>' AND invoice_id = '<invoice_id>';` and
    `SELECT 1 FROM orders.order_cancel_settlements WHERE tenant_id = '<tenant>' AND order_id = '<order_id>';`): replay
    it; the cancel settlement is one row per order, read before any step, so a replay of a settled order does nothing
    and one that never settled settles it as the person chose. Until it does, the order's money waits (its pending
    tokens, its invoice frozen as a credit source and target) and accounts must not chase the invoice. Tell the
    company's accounts and the owner.
  - `orders.subscribers.CustomerCloseRequested` (a lead stays converted with its conversion undo pending, and it cannot be
    asked again; check
    `SELECT conversion_undo_requested_at FROM crm.crm_leads WHERE tenant_id = '<tenant>' AND id = '<lead_id>';`): replay
    it; the close and its answer to CRM are one transaction, so a dead letter means neither happened.
  - `orders.subscribers.CustomerReopened` and `orders.subscribers.CustomerLicencesChanged` (a re-converted customer stays
    closed, or Orders checks old drug licences): replay them; a reopen only opens a customer closed before the
    conversion, and licences are stored only when newer.
  - a `notifications.subscribers.*` notice (`Mfa*` included): the notice was not sent. For a security notice (a
    second-factor lock, a factor replaced, new recovery codes, a reset, a recovery code used) LeadKart staff tell the
    person by email, and replay it once the cause is fixed; for any other notice nothing else is needed.
  - any other replay-safe handler: replay it once the cause is fixed, and check the record its module's ADR names.
- **Tell:** the owner for a paid lead, a cancel settlement or a security notice; the company administrator for a
  missing lead.

## Handlers that wait for a person

Each section: what the handler does, what a missed event leaves, the check, the remedy, who to tell. `<tenant>` and the
other placeholders come from the dead letter's event (see "How to read a dead letter").

### companysettings.subscribers.SeedSettings

- **Does:** on `identity.tenant_registered.v1`, stores the new company's commerce policy version 1 (the defaults and
  the statutory GST rates) and announces it to Orders, Inventory and Purchase.
- **Missed:** the company has no stored policy: reads answer the defaults at version 0, the replicas hold nothing and
  the GST rates list is empty.
- **Check:** `SELECT tenant_id, version FROM companysettings.commerce_policy WHERE tenant_id = '<tenant>';` (no row: not
  seeded).
- **Remedy:** the company administrator opens Company settings and saves the policy (any change stores the first
  version and announces it), then adds the GST rates the company uses under GST rates.
- **Tell:** the company administrator, before they raise their first order.

### crm.subscribers.AssignRoutedLead

- **Does:** on `crm.lead_routed.v1`, gives the lead to the member the company's distribution rules chose, if it is still nobody's.
- **Missed:** the lead stays in the company's pool although the rules named a member for it (its pick is recorded, so it is not routed again).
- **Check:** `SELECT p.lead_id, p.member FROM crm.distribution_picks p JOIN crm.crm_leads l ON l.id = p.lead_id AND l.tenant_id = p.tenant_id WHERE p.member IS NOT NULL AND l.assignee_membership_id IS NULL;` (a row: missed).
- **Remedy:** a manager assigns the lead on its page (or in bulk); do not replay the event, a lead returned to the pool since must not go back to an old pick.
- **Tell:** the managers of the company, if more than a few leads were missed.

### crm.subscribers.CreateCallbackReminder

- **Does:** on `crm.call_logged.v1` with a callback window, creates the pending callback reminder for the lead.
- **Missed:** the rep is not reminded to call back at the time the contact asked for.
- **Check:** `SELECT id FROM crm.reminders WHERE source_call_log_id = '<call_log_id>';` (no row: missed).
- **Remedy:** the rep (or their manager) adds the reminder on the lead in the app at the window the call recorded.
- **Tell:** the rep who logged the call.

### crm.subscribers.MemberHandover

- **Does:** on `identity.membership_left.v1` with a hand-over plan, moves the leaver's leads to the receivers and
  reports the result to Identity.
- **Missed:** the leaver's leads stay with the leaver; the leaver's page shows the leads hand-over as not reported.
- **Check:** `SELECT * FROM identity.member_handover_results WHERE handover_id = '<handover_id>';` (no `leads` row).
- **Remedy:** an administrator opens the leaver and presses **Retry hand-over**
  (`POST /v1/users/{userId}/handover-retries`): what already moved stays, the rest moves.
- **Tell:** the administrator who deactivated the member.

### crm.subscribers.MemberHandoverRetry

- **Does:** on `identity.member_handover_requested.v1` (an administrator's retry), runs the leads hand-over again.
- **Missed:** the retry did nothing; the hand-over still shows the leads as not reported.
- **Check:** `SELECT kind, assigned, remaining FROM identity.member_handover_results WHERE handover_id = '<handover_id>';`
  (no `leads` row: the retry did not report).
- **Remedy:** fix the cause, then **Retry hand-over** again.
- **Tell:** the administrator who retried.

### crm.subscribers.MembershipLeftCustody

- **Does:** on `identity.membership_left.v1`, hands the leaver's reminders to their manager in the custody projection
  at once.
- **Missed:** the leaver's reminders reach the manager only at the next hourly custody sweep.
- **Check:** `SELECT id, assigned_to_membership_id, responsible_membership_id FROM crm.reminders WHERE tenant_id = '<tenant>' AND responsible_membership_id = '<membership_id>' AND state = 'pending';`
  (rows: the leaver still holds custody; the next sweep, `reminder custody sweep` in the worker log, moves them).
- **Remedy:** none needed: the hourly sweep repairs it. If the sweep is also failing, treat it as `worker-down.md`.
- **Tell:** nobody, unless the sweep failed too.

### crm.subscribers.MembershipReactivatedCustody

- **Does:** on `identity.membership_reactivated.v1`, gives a returning member their reminders back in the custody
  projection at once.
- **Missed:** the member sees their reminders only after the next hourly custody sweep.
- **Check:** `SELECT id, responsible_membership_id FROM crm.reminders WHERE tenant_id = '<tenant>' AND assigned_to_membership_id = '<membership_id>' AND state = 'pending';`
  (a `responsible_membership_id` other than the member's: custody not yet returned).
- **Remedy:** none needed: the hourly sweep repairs it.
- **Tell:** nobody, unless the sweep failed too.

### dispatch.subscribers.CreateConsignmentNoteOnOrderPacked

- **Does:** on `orders.order_packed.v1`, creates the order's pending consignment note.
- **Missed:** a packed order has no consignment note, so it cannot be dispatched from Dispatch.
- **Check:** `SELECT id FROM dispatch.consignment_notes WHERE tenant_id = '<tenant>' AND order_id = '<order_id>';`
- **Remedy:** the dispatcher creates the consignment note for the order in the app
  (`POST /v1/dispatch/consignment-notes`); the order's existing note is found by its order, so none is made twice.
- **Tell:** the company's dispatcher.

### dispatch.subscribers.OrderCancelled

- **Does:** on `orders.order_cancelled.v1`, fails the order's consignment note so the warehouse pulls it from the
  carrier flow. A note already delivered is a real conflict and dead-letters on purpose.
- **Missed:** a cancelled order's note still shows as pending, dispatching or in transit.
- **Check:** `SELECT id, status FROM dispatch.consignment_notes WHERE tenant_id = '<tenant>' AND order_id = '<order_id>';`
- **Remedy:** the dispatcher marks the note failed with the reason "order cancelled"
  (`POST /v1/dispatch/consignment-notes/{id}/failed`). A delivered note on a cancelled order needs the company to
  record the return (a credit note on the order): goods were handed over.
- **Tell:** the company's dispatcher and accounts.

### identity.subscribers.HandoverLeadsResult

- **Does:** on `crm.leads_handed_over.v1`, stores the leads result of a leaver's hand-over and, when it is the last
  result, emits the hand-over completion (the digests' input).
- **Missed:** the leaver's page shows the leads as not reported though they moved; no digest is sent.
- **Check:** `SELECT kind, assigned, remaining FROM identity.member_handover_results WHERE handover_id = '<handover_id>';`
  (no `leads` row); the leads are already with their receivers.
- **Remedy:** an administrator presses **Retry hand-over**: CRM reports again (nothing moves twice) and the result is
  stored.
- **Tell:** the administrator who deactivated the member.

### identity.subscribers.HandoverTasksResult

- **Does:** on `tasks.work_items_handed_over.v1`, stores the tasks result of a leaver's hand-over (and the completion
  when last).
- **Missed:** as for the leads result, for tasks.
- **Check:** `SELECT * FROM identity.member_handover_results WHERE handover_id = '<handover_id>';` (no `tasks` row).
- **Remedy:** **Retry hand-over**.
- **Tell:** the administrator who deactivated the member.

### identity.subscribers.ReuseDetectedSIEM

- **Does:** on a refresh-token reuse, writes the security log line the SIEM search reads.
- **Missed:** one reuse is not in the security log; the family was still revoked (that is a separate, replay-safe
  handler).
- **Check:** the dead letter's payload names the person and the family:
  `SELECT convert_from(payload, 'UTF8') FROM common.dead_letter WHERE message_id = '<message_id>' AND handler_name = 'identity.subscribers.ReuseDetectedSIEM';`
  then `SELECT revoked_at, revoke_reason FROM identity.refresh_token_families WHERE id = '<family_id>';`.
- **Remedy:** record the event by hand in the incident notes (person, time, family); if it is one of several, follow
  `breach-cert-in.md`.
- **Tell:** the owner.

### inventory.subscribers.ReserveStock

- **Does:** on `orders.order_confirmed.v1`, holds FEFO stock for the order (or reports a shortfall).
- **Missed:** the confirmed order holds no stock: it can be packed, but its dispatch fails with `order_stock_not_held`,
  and the stock can be sold to someone else meanwhile. A late reserve is never replayed: on an order cancelled since,
  it would hold stock for good (ADR 0071).
- **Check:** `SELECT count(*) FROM inventory.stock_movements WHERE tenant_id = '<tenant>' AND source_reference = '<order_id>' AND type = 'reservation';`
  (0: no stock held; dispatch refuses the order with `order_stock_not_held`).
- **Remedy:** the company cancels the order with the reason "stock was not held" and raises it again; the new
  confirmation holds stock.
- **Tell:** the company's order manager.

### inventory.subscribers.ReserveStockOnRetry

- **Does:** on `orders.order_stock_reservation_retried.v1`, asks again for the FEFO stock of a confirmed order, under the
  new request the event names.
- **Missed:** the order stays awaiting stock: it cannot be packed or invoiced.
- **Check:** `SELECT outcome, reason, decided_at FROM inventory.stock_requests WHERE tenant_id = '<tenant>' AND source_id = '<order_id>' ORDER BY decided_at DESC;`
  (no row for the retry: the request was never decided).
- **Remedy:** once the order reads `stock.stalled: true`, the company asks again (`POST /api/v1/orders/orders/{orderId}/stock-reservations`);
  the wait restarts under a new request.
- **Tell:** the company's order manager.

### notifications.subscribers.BatchExpiredOnHand

- **Does:** on `inventory.batch_expired_on_hand.v1`, tells the stock managers a batch has expired with stock on hand.
- **Missed:** one inbox notice. The claim is about today, so a late one could be false.
- **Check:** `SELECT batch_number, expiry_date, quantity_on_hand FROM inventory.batches WHERE tenant_id = '<tenant>' AND id = '<batch_id>';`
- **Remedy:** none needed: Inventory's daily expiry scan raises it again while it is still true.
- **Tell:** nobody.

### notifications.subscribers.BatchExpiringSoon

- **Does:** on `inventory.batch_expiring_soon.v1`, tells the stock managers a batch expires soon.
- **Missed:** one inbox notice.
- **Check:** `SELECT batch_number, expiry_date, quantity_on_hand FROM inventory.batches WHERE tenant_id = '<tenant>' AND id = '<batch_id>';`
- **Remedy:** none needed: the daily scan raises it again while it is true.
- **Tell:** nobody.

### notifications.subscribers.DrugLicenceExpiring

- **Does:** on `identity.drug_licence_expiring.v1`, tells the company's administrators a drug licence is lapsing or has lapsed.
- **Missed:** one inbox notice; the claim is about today, so a late one could be false.
- **Check:** `SELECT id, number, valid_to FROM identity.company_drug_licences WHERE tenant_id = '<tenant>' AND id = '<licence_id>';`
- **Remedy:** none needed: the daily licence scan raises it again while it is true.
- **Tell:** nobody.

### notifications.subscribers.EmailChangeRequested

- **Does:** on `identity.email_change_requested.v1`, tells everyone who may decide a sign-in email change that it waits.
- **Missed:** the request waits unseen.
- **Check:** `SELECT id, state, approver, created_at FROM identity.email_change_requests WHERE id = '<request_id>';`
  (`pending`: it still waits for its deciders).
- **Remedy:** tell the deciders (the company's administrators above the requester, or LeadKart staff) that it waits;
  they decide it from the person's page.
- **Tell:** the deciders.

### notifications.subscribers.EmailChangeRerouted

- **Does:** on `identity.email_change_request_rerouted.v1`, tells LeadKart staff a company request is now theirs.
- **Missed:** staff do not see the request waiting.
- **Check:** `SELECT id, state, approver, created_at FROM identity.email_change_requests WHERE id = '<request_id>';`
  (`pending` with approver `platform`: it waits for LeadKart staff).
- **Remedy:** a staff member decides it from the person's page in Operator.
- **Tell:** LeadKart staff.

### notifications.subscribers.InvoiceDueSoon

- **Does:** on `orders.invoice_due_soon.v1`, tells accounts and the customer's lead owner an invoice is due soon.
- **Missed:** one notice; a claim about now (a late one for an invoice paid since would be false).
- **Check:** `SELECT number_display, due_on, grand_total_paise FROM orders.invoices WHERE tenant_id = '<tenant>' AND id = '<invoice_id>';`
- **Remedy:** none needed: the daily receivables scan raises it again while it is true.
- **Tell:** nobody.

### notifications.subscribers.InvoiceOverdue

- **Does:** on `orders.invoice_overdue.v1`, tells accounts and the lead owner an invoice is overdue.
- **Missed:** one notice.
- **Check:** `SELECT number_display, due_on, grand_total_paise FROM orders.invoices WHERE tenant_id = '<tenant>' AND id = '<invoice_id>';`
- **Remedy:** none needed: the daily scan raises it again while it is true.
- **Tell:** nobody.

### notifications.subscribers.ProductBelowReorderLevel

- **Does:** on `inventory.product_below_reorder_level.v1`, tells the stock managers a product is below its reorder
  level.
- **Missed:** one notice.
- **Check:** `SELECT p.reorder_level, coalesce(sum(b.quantity_on_hand), 0) AS on_hand FROM inventory.products p LEFT JOIN inventory.batches b ON b.tenant_id = p.tenant_id AND b.product_id = p.id WHERE p.tenant_id = '<tenant>' AND p.id = '<product_id>' GROUP BY p.reorder_level;`
- **Remedy:** none needed: the next stock movement or scan below the level raises it again.
- **Tell:** nobody.

### notifications.subscribers.MarketplaceAllowanceAlert

- **Does:** on `platform.lead_purchase_charged.v1`, tells the company's buyers and administrators the free lead allowance is running low or used up, or the day's cap is reached.
- **Missed:** one notice; the wallet page still shows the true figures.
- **Check:** `SELECT allowance_used, allowance_total FROM platform.lead_accounts WHERE tenant_id = '<tenant>';` (the allowance at or under a fifth left, and no `marketplace_allowance` notice for the company: missed).
- **Remedy:** none needed: the next charge says it again only at its own line; the wallet page is the source of truth.
- **Tell:** nobody.

### notifications.subscribers.PurchaseBillDue

- **Does:** on `purchase.bill_due.v1`, tells the supplier-payment readers a bill is coming due.
- **Missed:** one notice; "due" is a claim about the day.
- **Check:** `SELECT number_seq, invoice_no, due_on, outstanding_paise FROM purchase.bills WHERE tenant_id = '<tenant>' AND id = '<bill_id>';`
- **Remedy:** none needed: the daily purchase scan raises it again.
- **Tell:** nobody.

### notifications.subscribers.PurchaseJobWorkReturnDue

- **Does:** on `purchase.job_work_return_due.v1`, tells the job-work readers a challan's inputs are due back or overdue.
- **Missed:** one notice. The scan raises the due-soon and the overdue alert once each per challan, so it does not repeat.
- **Check:** `SELECT number_seq, status, challan_date, (challan_date + interval '1 year')::date AS return_due_on FROM purchase.jobwork_challans WHERE tenant_id = '<tenant>' AND id = '<challan_id>';`
- **Remedy:** none if the challan is closed, or if the missed notice was due-soon (the overdue one still comes). For a missed overdue notice on an open challan, pass the number and date to the company.
- **Tell:** the company's admin, only for a missed overdue notice.

### notifications.subscribers.PurchaseOrderOverdue

- **Does:** on `purchase.order_overdue.v1`, tells the purchase-order readers an order is past its expected date.
- **Missed:** one notice.
- **Check:** `SELECT number_seq, state, expected_on FROM purchase.purchase_orders WHERE tenant_id = '<tenant>' AND id = '<purchase_order_id>';`
- **Remedy:** none needed: the daily purchase scan raises it again.
- **Tell:** nobody.

### notifications.subscribers.ReminderDue

- **Does:** on `crm.reminder_due.v1`, tells the member a lead follow-up is due (the stand-in while the reminder is held for one), once per reminder and due time.
- **Missed:** one notice; the reminder still shows in Follow-ups as due.
- **Check:** `SELECT state, due_at, due_notified_at FROM crm.reminders WHERE tenant_id = '<tenant>' AND id = '<reminder_id>';`
- **Remedy:** none needed: the follow-up stays on the worklist.
- **Tell:** nobody.

### notifications.subscribers.WorkItemDueSoon

- **Does:** on `tasks.work_item_due_soon.v1`, reminds the assignee that their task is due soon.
- **Missed:** one reminder; the task and its due time are unchanged in Tasks.
- **Check:** `SELECT title, state, due_at, assigned_to_membership_id FROM tasks.work_items WHERE tenant_id = '<tenant>' AND id = '<work_item_id>';`
- **Remedy:** not replay-safe: a late replay would say "due soon" about a date already past. If the task is still open and
  not yet due, tell the assignee.
- **Tell:** nobody.

### notifications.subscribers.WorkItemOverdue

- **Does:** on `tasks.work_item_overdue.v1`, tells the assignee their task is overdue.
- **Missed:** one notice; the task itself still shows overdue in Tasks.
- **Check:** `SELECT title, state, due_at, assigned_to_membership_id FROM tasks.work_items WHERE tenant_id = '<tenant>' AND id = '<work_item_id>';`
- **Remedy:** none needed: the overdue scan raises it again while the task stays open.
- **Tell:** nobody.

### orders.subscribers.AutoInvoice

- **Does:** on `orders.order_packed.v1`, invoices the order (packed → invoiced) with the next gapless number.
- **Missed:** a packed order stays uninvoiced, so it cannot be dispatched (`order_not_invoiced`).
- **Check:** `SELECT id, number_display FROM orders.invoices WHERE tenant_id = '<tenant>' AND order_id = '<order_id>';`
- **Remedy:** the company invoices the order from the order page (**Invoice**,
  `POST /v1/orders/orders/{orderId}/invoice`); the manual path and this handler share the one invoice per order.
- **Tell:** the company's accounts.

### orders.subscribers.ConsignmentCreated

- **Does:** on `dispatch.consignment_note_created.v1`, links the order to its consignment note (no state change).
- **Missed:** the order page does not show its note; delivery still works (the delivered step links a missing note).
- **Check:** `SELECT consignment_note_id FROM orders.orders WHERE tenant_id = '<tenant>' AND id = '<order_id>';` (null: the
  link is not yet recorded).
- **Remedy:** none needed for the flow; the link appears when the delivery is recorded.
- **Tell:** nobody.

### orders.subscribers.HeldRowsReleased

- **Does:** on `imports.held_rows_released.v1`, lands the held import rows of Orders' kinds (customer accounts, opening
  receivables) that a retry released.
- **Missed:** those rows stay held in the Import inbox.
- **Check:** `SELECT id, kind, status, waiting_for_kind FROM imports.inbox_rows WHERE tenant_id = '<tenant>' AND import_id = '<import_id>' AND status = 'open';`
  (the import named in the event).
- **Remedy:** the company retries the held rows from the Import inbox (`POST /v1/orders/customer-accounts/bulk/retry`
  or `/v1/orders/opening-receivables/bulk/retry`).
- **Tell:** the person who ran the import.

### platform.subscribers.ChargeAccountOnPurchaseRequested

- **Does:** on `platform.lead_purchase_requested.v1`, charges the company's lead account (allowance or wallet) for the purchase and answers `charged` or `declined`.
- **Missed:** the purchase stays `pending` and the buyer's slot stays held; nothing is charged.
- **Check:** `SELECT id, state, requested_at FROM platform.lead_purchases WHERE tenant_id = '<tenant>' AND state = 'pending';`
- **Remedy:** not replay-safe: the answer is decided by the entitlement as it stands when the handler runs, so a late replay would judge an old request against a changed entitlement. Let the buyer press "Try again" (the same request id, which the ledger answers once), or ask a developer to send the request again.
- **Tell:** the buyer, if the purchase stays pending.

### platform.subscribers.RenameLeadAccount

- **Does:** on `identity.tenant_profile_updated.v1`, copies the company's new display name onto its lead account.
- **Missed:** the lead account (and the staff entitlement list) shows the old company name.
- **Check:** `SELECT tenant_id, company_name FROM platform.lead_accounts WHERE tenant_id = '<tenant>';`
- **Remedy:** not replay-safe: a late replay could write an older name over a newer one. Read the company's current name from Identity and fix the row by hand, or save the profile again so the event is sent afresh.
- **Tell:** nobody.

### tasks.subscribers.ChequeBounced

- **Does:** on `orders.cheque_bounced.v1`, creates the "send the Section 138 demand notice" task with its deadline.
- **Missed:** nobody is reminded of the legal notice deadline (30 days from the bank's memo).
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:');`
  (no `cheque_demand_notice` row: missed).
- **Remedy:** the person who recorded the bounce adds the task with the notice deadline the cheque shows. Do this the
  same day: the deadline is statutory.
- **Tell:** the company's accounts.

### tasks.subscribers.ChequeComplaintFiled

- **Does:** on `orders.cheque_complaint_filed.v1`, closes the complaint-window task.
- **Missed:** a task stays open for a step already done.
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:') AND state IN ('pending', 'in_progress', 'overdue');`
- **Remedy:** the assignee completes the task in Tasks.
- **Tell:** nobody.

### tasks.subscribers.ChequeNoticeSent

- **Does:** on `orders.cheque_notice_sent.v1`, closes the notice task and creates the payment-due and complaint-window
  task.
- **Missed:** the complaint window (statutory) is not tracked.
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:');`
- **Remedy:** the assignee completes the notice task and adds the complaint-window task with the dates the cheque shows.
- **Tell:** the company's accounts.

### tasks.subscribers.ChequeRepresented

- **Does:** on `orders.cheque_represented.v1`, closes the cheque's open follow-up tasks.
- **Missed:** tasks stay open for a cheque already presented again.
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:') AND state IN ('pending', 'in_progress', 'overdue');`
- **Remedy:** the assignee completes them in Tasks.
- **Tell:** nobody.

### tasks.subscribers.ChequeSettled

- **Does:** on `orders.cheque_settled.v1`, closes the cheque's open follow-up tasks.
- **Missed:** tasks stay open for a settled cheque.
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:') AND state IN ('pending', 'in_progress', 'overdue');`
- **Remedy:** the assignee completes them in Tasks.
- **Tell:** nobody.

### tasks.subscribers.ChequeSettlementUndone

- **Does:** on `orders.cheque_settlement_undone.v1`, opens again the follow-up the unpaid bounce calls for (notice task, or payment-due and complaint-window task).
- **Missed:** a statutory deadline of a cheque that is unpaid again is not tracked.
- **Check:** `SELECT id, source_entity_type, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND source_module = 'orders' AND starts_with(source_entity_id, '<cheque_id>:');`
- **Remedy:** the person who undid the settlement adds the task with the deadline the cheque shows. Do this the same day.
- **Tell:** the company's accounts.

### tasks.subscribers.LeadAssigned

- **Does:** on `crm.lead_assigned.v1`, moves the lead's open tasks to the new assignee.
- **Missed:** the lead's open tasks stay with the previous assignee.
- **Check:** `SELECT w.id, w.assigned_to_membership_id, o.assignee_membership_id AS lead_owner FROM tasks.work_items w LEFT JOIN tasks.lead_owner o ON o.tenant_id = w.tenant_id AND o.lead_id = w.lead_id WHERE w.tenant_id = '<tenant>' AND w.lead_id = '<lead_id>' AND w.state IN ('pending', 'in_progress', 'overdue');`
  (an assignee other than the lead's owner: not moved).
- **Remedy:** a manager reassigns the lead's open tasks to the lead's current owner in Tasks.
- **Tell:** both reps.

### tasks.subscribers.MemberHandover

- **Does:** on `identity.membership_left.v1` with a plan, moves the leaver's open tasks and reports the result.
- **Missed:** the leaver's open tasks stay with the leaver; the hand-over shows tasks as not reported.
- **Check:** `SELECT * FROM identity.member_handover_results WHERE handover_id = '<handover_id>';` (no `tasks` row).
- **Remedy:** **Retry hand-over** on the leaver.
- **Tell:** the administrator who deactivated the member.

### tasks.subscribers.MemberHandoverRetry

- **Does:** on `identity.member_handover_requested.v1`, runs the tasks hand-over again.
- **Missed:** the retry moved no tasks.
- **Check:** `SELECT kind, assigned, remaining FROM identity.member_handover_results WHERE handover_id = '<handover_id>';`
  (no `tasks` row: the retry did not report).
- **Remedy:** fix the cause, then **Retry hand-over** again.
- **Tell:** the administrator who retried.

### tasks.subscribers.SeriesOccurred

- **Does:** on `tasks.task_series_occurred.v1`, creates the task of one date of a recurring series.
- **Missed:** that date's task does not exist; the series itself carries on.
- **Check:** `SELECT id, state, due_at FROM tasks.work_items WHERE tenant_id = '<tenant>' AND series_id = '<series_id>' AND series_occurrence_date = '<date>';`
  (no row: missed).
- **Remedy:** not replay-safe: a late replay would create a task for a date already past. If the work is still needed,
  the assigner adds it by hand in Tasks.
- **Tell:** the person who set up the series.
