-- Apply credit, customers (plan 2 Task 3 fix round, review M2 ruling): the credit gate's exposure counts an invoiced
-- order whose receivable has not opened yet (orders.invoice_issued.v1 opens it a moment after the issue) as unbilled,
-- so the invoice is never out of the exposure while the event is on its way.
--
-- Why: CustomerExposure's awaiting-receivable arm reads one customer's orders in the open window (invoiced,
-- dispatching, dispatched) and probes each one's receivable by its key. With no index bounded to those states the
-- planner read idx_orders_orders_tenant_lead_created: the customer's whole order history with the state as a filter,
-- on every confirm, growing for ever. idx_orders_orders_tenant_pipeline is keyed by state first, so a customer's read of
-- it is one probe per state, and the planner did not take it on the gate's seed.
--
-- This index holds only the open window's orders (an order leaves it when it is delivered, completed or cancelled),
-- keyed by the company and the customer, partial on the arm's literal states, as idx_orders_orders_customer_unbilled is
-- for the confirmed and packed arm: the read is bounded by the customer's live invoices, never the history.
--
-- Proven by TestCustomerExposure_UsesItsIndexesUnderCustomAndGenericPlans beside a tail of 5,000 companies, under the
-- custom and the generic plan. Pre-launch: nothing is backfilled; the index is built in the migration's transaction.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_orders_customer_invoicing
    ON orders.orders (tenant_id, customer_lead_id)
    WHERE state IN ('invoiced', 'dispatching', 'dispatched');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS orders.idx_orders_orders_customer_invoicing;
-- +goose StatementEnd
