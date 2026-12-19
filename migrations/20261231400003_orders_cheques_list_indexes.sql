-- +goose Up
-- The cheque register's sorts and prefix filters (ADR 0089): every state by cheque date and by amount, the drawee
-- bank and the cheque number by prefix (COLLATE "C": a prefix is a range of the key).
CREATE INDEX idx_orders_cheques_tenant_date
    ON orders.cheques (tenant_id, cheque_date, id);
CREATE INDEX idx_orders_cheques_tenant_amount
    ON orders.cheques (tenant_id, amount_paise, id);
CREATE INDEX idx_orders_cheques_tenant_drawee_key
    ON orders.cheques (tenant_id, drawee_key COLLATE "C", id);
CREATE INDEX idx_orders_cheques_tenant_number
    ON orders.cheques (tenant_id, cheque_number COLLATE "C", id);

-- +goose Down
DROP INDEX IF EXISTS orders.idx_orders_cheques_tenant_number;
DROP INDEX IF EXISTS orders.idx_orders_cheques_tenant_drawee_key;
DROP INDEX IF EXISTS orders.idx_orders_cheques_tenant_amount;
DROP INDEX IF EXISTS orders.idx_orders_cheques_tenant_date;
