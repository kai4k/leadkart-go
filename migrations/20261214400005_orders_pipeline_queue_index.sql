-- The Home's order queues read the company's pipeline, a rep's the scope's orders in it (lane ST, fix round 1).
--
-- Why: HomeQueues reads, for each asked state of the pipeline (confirmed, packed, invoiced, dispatching,
-- dispatched), the orders in that state: for the whole company, or for a rep's scope (the customer leads
-- they may see). Beside a long tail of small companies the custom plan of a rep's queue read
-- idx_orders_orders_tenant_lead_created: the scope's whole order history, with the state as a filter,
-- once per asked state (400 orders read three times for an empty queue on the gate's seed). That index has
-- no state column, so the read grows with the scope's history for ever; extended statistics on
-- (tenant_id, customer_lead_id) did not move it.
--
-- This index holds only the pipeline's orders (an order leaves it when it is delivered, completed or
-- cancelled: a few in a hundred), keyed by the company, the state and the lead: the whole company's queue
-- reads one state of it, a rep's the scope's leads in that state, both bounded by the live work, never the
-- history. It is partial on the pipeline's literal states, and HomeQueues carries the same literal, so no
-- other statement can read it: two non-partial shapes were tried and refused, because the planner took them
-- for other reads ((tenant_id, state, customer_lead_id): a lead read skipped the state column, a walk of the
-- company; (tenant_id, customer_lead_id, state): the per-lead recent orders read a lead's whole history and
-- sorted it instead of walking idx_orders_orders_tenant_lead_created).
--
-- Proven by TestHomeFacts_Statements_NeverSeqScan beside a tail of 5,000 companies, under the custom and
-- the generic plan. Pre-launch: nothing is backfilled; the index is built in the migration's transaction.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_orders_tenant_pipeline
    ON orders.orders (tenant_id, state, customer_lead_id)
    WHERE state IN ('confirmed', 'packed', 'invoiced', 'dispatching', 'dispatched');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS orders.idx_orders_orders_tenant_pipeline;
-- +goose StatementEnd
