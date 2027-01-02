-- PBI-87a: a deposit, clearance or settlement recorded by mistake is taken back; who took it back and why is
-- added here and never changed.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE orders.cheque_corrections (
    id                          uuid        NOT NULL,
    tenant_id                   uuid        NOT NULL,
    cheque_id                   uuid        NOT NULL,
    step                        text        NOT NULL,
    presentation                int         NOT NULL,
    undone_date                 date        NOT NULL,
    reason                      text        NOT NULL,
    created_by_membership_id    uuid        NOT NULL,
    recorded_at                 timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT fk_orders_cheque_corrections_cheque FOREIGN KEY (tenant_id, cheque_id)
        REFERENCES orders.cheques (tenant_id, id),
    CONSTRAINT ck_orders_cheque_corrections_step CHECK (step IN ('deposit', 'clearance', 'settlement')),
    CONSTRAINT ck_orders_cheque_corrections_presentation CHECK (presentation >= 1),
    CONSTRAINT ck_orders_cheque_corrections_reason CHECK (char_length(reason) BETWEEN 10 AND 1000)
);

CREATE INDEX idx_orders_cheque_corrections_cheque ON orders.cheque_corrections (tenant_id, cheque_id);

COMMENT ON TABLE orders.cheque_corrections IS
    'Append-only. Tenant-scoped, FORCE RLS: one row per cheque step taken back, with the date the step had, why, and who.';

ALTER TABLE orders.cheque_corrections ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.cheque_corrections FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_cheque_corrections_select ON orders.cheque_corrections
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheque_corrections_insert ON orders.cheque_corrections
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.cheque_corrections
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP TABLE orders.cheque_corrections;
-- +goose StatementEnd
