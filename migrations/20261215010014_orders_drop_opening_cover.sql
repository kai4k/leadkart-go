-- Apply credit, customers (spec 2026-12-14-apply-credit-design, plan 2 Task 11): every reader of what a customer owes
-- reads the stored settlement (orders.receivables.outstanding_paise, net of the applications, migration
-- 20261215010001), so the read-side cover of opening bills by opening credits (preflight m16) retires. A customer
-- credit covers a bill only once it is applied; until then it is the customer's credit to apply
-- (orders.customer_credit_to_apply_paise).
--
--   * orders.opening_cover(uuid, uuid) is dropped: nothing reads it any more.
--   * idx_orders_receivables_openings is dropped: the cover was its only reader.
--
-- Nothing is stored by either, so nothing is lost; the Down puts both back as 20261210040001 left them.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP FUNCTION orders.opening_cover(uuid, uuid);
DROP INDEX orders.idx_orders_receivables_openings;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_receivables_openings
    ON orders.receivables (tenant_id, customer_lead_id, due_on, document_id) INCLUDE (outstanding_paise, billed_paise)
    WHERE document_kind = 'opening';

CREATE FUNCTION orders.opening_cover(p_tenant uuid, p_customer uuid)
RETURNS TABLE (document_id uuid, applied_paise bigint) LANGUAGE sql STABLE PARALLEL SAFE AS $fn$
    SELECT x.document_id, LEAST(x.outstanding_paise, x.credit - (x.running - x.outstanding_paise))::bigint
    FROM (
        SELECT o.document_id, o.outstanding_paise,
               (SUM(o.outstanding_paise) FILTER (WHERE o.outstanding_paise >= 1)
                   OVER (ORDER BY o.due_on, o.document_id))::bigint AS running,
               (COALESCE(-SUM(GREATEST(o.outstanding_paise, o.billed_paise))
                   FILTER (WHERE o.billed_paise < 0 AND o.outstanding_paise < 0) OVER (), 0))::bigint AS credit
        FROM   orders.receivables o
        WHERE  o.tenant_id = p_tenant AND o.customer_lead_id = p_customer AND o.document_kind = 'opening'
    ) x
    WHERE  x.outstanding_paise >= 1
    AND    x.credit - (x.running - x.outstanding_paise) > 0
$fn$;
-- +goose StatementEnd
