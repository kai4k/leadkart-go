-- Apply credit, customers (plan 2 Task 7 fix round, review C1): the order remembers its answer to each token receipt.
--
-- Why: a token is a receipt earmarked to its order (the token saga). The order answers the receipt in its own
-- transaction, accepted or refused with a reason, and the money side holds or releases the receipt on the answer. The
-- order's token ref was its only memory of the answer, and a refusal leaves no ref: a receipt refused because a cleared
-- cheque paid the token, redelivered after that cheque bounced (the order waits for its token again), was decided anew
-- and accepted while its release was on its way, leaving the order token_paid on money that went back to the customer.
--
-- orders.order_token_answers is the order's answer ledger: one row per receipt (the key (tenant_id, receipt_id)),
-- written in the order's transaction beside the decision; a redelivery reads it and sends the same answer again. An
-- answer is written once and never changed or deleted (ADR 0071): the application role holds SELECT and INSERT only, the
-- REVOKE below takes the schema's default UPDATE and DELETE away, and pg.TablePrivilegeExceptions pins it.
--
-- The foreign keys name the order and the receipt in this schema. The insert runs under the order's row lock (O); the
-- key on the receipt takes KEY SHARE on the receipt row, which no money writer's FOR NO KEY UPDATE blocks (lock rule R3).
--
-- IDEMPOTENT Up: the production checklist's grants repair re-runs it (it carries a REVOKE). Pre-launch: no backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS orders.order_token_answers (
    tenant_id   uuid        NOT NULL,
    receipt_id  uuid        NOT NULL,
    order_id    uuid        NOT NULL,
    outcome     text        NOT NULL CHECK (outcome IN ('accepted', 'refused')),
    reason      text        NOT NULL DEFAULT ''
        CHECK (reason IN ('', 'order_cancelled', 'token_already_recorded', 'order_not_awaiting_token')),
    answered_at timestamptz NOT NULL,
    -- the member who recorded the receipt: the actor the order answered for
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, receipt_id),
    -- a refusal names its reason, an acceptance none
    CONSTRAINT orders_order_token_answers_reason_check CHECK ((outcome = 'refused') = (reason <> '')),
    CONSTRAINT fk_orders_order_token_answers_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id),
    CONSTRAINT fk_orders_order_token_answers_receipt FOREIGN KEY (tenant_id, receipt_id) REFERENCES orders.receipts (tenant_id, id)
);

ALTER TABLE orders.order_token_answers ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.order_token_answers FORCE  ROW LEVEL SECURITY;

-- written once, never changed or deleted: no UPDATE or DELETE policy
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'orders' AND tablename = 'order_token_answers'
                   AND policyname = 'orders_order_token_answers_select') THEN
        CREATE POLICY orders_order_token_answers_select ON orders.order_token_answers
            FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'orders' AND tablename = 'order_token_answers'
                   AND policyname = 'orders_order_token_answers_insert') THEN
        CREATE POLICY orders_order_token_answers_insert ON orders.order_token_answers
            FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE orders.order_token_answers IS
    'The order''s answer to each token receipt (the token saga): accepted, or refused with a reason. Written once in the order''s transaction beside the decision; a redelivered receipt gets the stored answer. Never changed or deleted.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT ON orders.order_token_answers TO leadkart_app;
        REVOKE UPDATE, DELETE ON orders.order_token_answers FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an answer exists. is_platform lets the check
-- see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.order_token_answers) THEN
        RAISE EXCEPTION 'migration 20261217010007 down: token answers exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS orders.order_token_answers;

-- +goose StatementEnd
