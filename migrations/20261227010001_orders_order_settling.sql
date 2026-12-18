-- AC3b item 6: one predicate for "this order's invoice is frozen". An invoice whose order is cancelled and has no cancel
-- settlement yet is neither a target nor a source of credit and no application in or out of it is reversed (409
-- order_settling, final money review I1, re-review N2/N3); the writers read it as creditapplication.Balance.OrderSettling,
-- and the invoice and credit reads now say `settling` from the same SQL, so the web never repeats the rule.
--
-- NULL when the order is not there (an opening has no order): the caller decides what that means (a COALESCE to false, or
-- a second probe for the invoice's own order). One probe of the order by its key, one of the settlement by its key
-- (tenant_id, order_id), only for a cancelled order. SECURITY INVOKER: the tables' row-level security applies.
--
-- No data moves; the Down drops the function.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION orders.order_settling(p_tenant uuid, p_order uuid)
RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE SECURITY INVOKER AS $fn$
    SELECT o.state = 'cancelled'
           AND NOT EXISTS (SELECT 1 FROM orders.order_cancel_settlements s WHERE s.tenant_id = o.tenant_id AND s.order_id = o.id)
    FROM   orders.orders o
    WHERE  o.tenant_id = p_tenant AND o.id = p_order
$fn$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP FUNCTION IF EXISTS orders.order_settling(uuid, uuid);
-- +goose StatementEnd
