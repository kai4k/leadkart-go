-- AC3b B: a failed order step of a receipt cancel (orders.receipt_order_effects, kept forever) is a notice the person may
-- dismiss once they have seen it and acted on the order themselves. The dismissal is its own record, written once: who (the
-- member, or LeadKart's operator person inside the company's operator scope, exactly one), when, and why (10 to 500
-- characters). The failed row is never changed or deleted: the order read stops listing a dismissed one, the receipt's own
-- history still shows both.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE orders.receipt_effect_dismissals (
    tenant_id                uuid        NOT NULL,
    receipt_id               uuid        NOT NULL,
    dismissed_at             timestamptz NOT NULL,
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,
    reason                   text        NOT NULL,
    PRIMARY KEY (tenant_id, receipt_id),
    CONSTRAINT chk_orders_receipt_effect_dismissals_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT chk_orders_receipt_effect_dismissals_reason CHECK (char_length(reason) BETWEEN 10 AND 500),
    CONSTRAINT fk_orders_receipt_effect_dismissals_effect FOREIGN KEY (tenant_id, receipt_id)
        REFERENCES orders.receipt_order_effects (tenant_id, receipt_id)
);

COMMENT ON TABLE orders.receipt_effect_dismissals IS
    'A failed order step of a receipt cancel, dismissed by a person who saw it: written once (who, when, why), never changed or deleted. Tenant-scoped, FORCE RLS.';

ALTER TABLE orders.receipt_effect_dismissals ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.receipt_effect_dismissals FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_receipt_effect_dismissals_select ON orders.receipt_effect_dismissals
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receipt_effect_dismissals_insert ON orders.receipt_effect_dismissals
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS; a dismissal is a person's word and is never deleted
-- (ADR 0071): such a database is recreated.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipt_effect_dismissals) THEN
        RAISE EXCEPTION 'migration 20261223010005 down: dismissals exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

DROP TABLE orders.receipt_effect_dismissals;
-- +goose StatementEnd
